package identity

import (
	"context"
	"crypto/rand"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode"

	"golang.org/x/oauth2"
)

const idleTimeout = 15 * time.Minute

type identity struct {
	User
	sid     string // Keycloak session ID, not the local browser cookie
	issued  time.Time
	expires time.Time
}

type session struct {
	identity
	cancel   context.CancelFunc
	lastSeen time.Time
	sockets  int
}

func (m *Manager) verify(ctx context.Context, token *oauth2.Token, nonce string, refresh bool) (identity, bool) {
	raw, _ := token.Extra("id_token").(string)
	id, err := m.verifier.Verify(ctx, raw)
	if err != nil || id.Subject == "" || id.IssuedAt.IsZero() || id.IssuedAt.After(time.Now().Add(time.Minute)) ||
		((!refresh || id.Nonce != "") && id.Nonce != nonce) {
		return identity{}, false
	}
	if id.AccessTokenHash != "" && id.VerifyAccessToken(token.AccessToken) != nil {
		return identity{}, false
	}
	var claims struct {
		Username string   `json:"preferred_username"`
		Groups   []string `json:"groups"`
		SID      string   `json:"sid"`
		Party    string   `json:"azp"`
	}
	if id.Claims(&claims) != nil || ((claims.Party != "" || len(id.Audience) > 1) && claims.Party != m.oauth.ClientID) ||
		strings.TrimSpace(claims.Username) == "" || strings.HasPrefix(claims.Username, "/") || strings.IndexFunc(claims.Username, unicode.IsControl) >= 0 {
		return identity{}, false
	}
	// Non-path group names must never match a username ACL entry.
	groups := slices.DeleteFunc(claims.Groups, func(group string) bool {
		return len(group) <= 1 || group[0] != '/' || strings.IndexFunc(group, unicode.IsControl) >= 0
	})
	slices.Sort(groups)
	user := User{Subject: id.Subject, Username: claims.Username, Groups: slices.Compact(groups)}
	if !refresh {
		user.SessionID = rand.Text()
	}
	expires := id.Expiry
	if !token.Expiry.IsZero() && token.Expiry.Before(expires) {
		expires = token.Expiry
	}
	return identity{User: user, sid: claims.SID, issued: id.IssuedAt, expires: expires}, true
}

func (m *Manager) start(r *http.Request, id identity, nonce, refreshToken string) bool {
	m.mu.Lock()
	if m.ctx.Err() != nil || !time.Now().Before(id.expires) || m.loggedOut(id) {
		m.mu.Unlock()
		return false
	}
	ctx, cancel := context.WithCancel(m.ctx)
	s := &session{identity: id, cancel: cancel, lastSeen: time.Now()}
	m.sessions[id.SessionID] = s
	m.mu.Unlock()
	go m.watch(ctx, s, nonce, refreshToken)
	if old, err := r.Cookie(sessionCookie); err == nil {
		m.remove(old.Value)
	}
	return true
}

func (m *Manager) current(r *http.Request) (User, bool) {
	cookie, err := r.Cookie(sessionCookie)
	if err != nil {
		return User{}, false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.sessions[cookie.Value]
	now := time.Now()
	if s == nil || m.ctx.Err() != nil || !s.active(now) {
		return User{}, false
	}
	s.lastSeen = now
	if strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		// ReverseProxy keeps the request alive until the upgraded connection
		// closes. It may be the browser's only request for hours.
		s.sockets++
		context.AfterFunc(r.Context(), func() {
			m.mu.Lock()
			s.sockets--
			s.lastSeen = time.Now()
			m.mu.Unlock()
		})
	}
	u := s.User
	u.Groups = slices.Clone(u.Groups)
	return u, true
}

func (s *session) active(now time.Time) bool {
	return now.Before(s.expires) && (s.sockets > 0 || now.Sub(s.lastSeen) < idleTimeout)
}

func (u User) same(v User) bool {
	return u.SessionID == v.SessionID && u.Subject == v.Subject && u.Username == v.Username && slices.Equal(u.Groups, v.Groups)
}

// Valid checks a previously authorized snapshot without contacting the issuer.
func (m *Manager) Valid(u User) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.sessions[u.SessionID]
	return s != nil && m.ctx.Err() == nil && s.active(time.Now()) && s.User.same(u)
}

func (m *Manager) notify(id string) {
	if m.onRevoke != nil {
		m.onRevoke(id)
	}
}

func (m *Manager) remove(id string) {
	m.mu.Lock()
	s := m.sessions[id]
	delete(m.sessions, id)
	m.mu.Unlock()
	if s != nil {
		s.cancel()
		m.notify(id)
	}
}

// One worker owns each refresh token, including when Keycloak rotates it.
// A failed refresh never extends the lifetime of existing room connections.
func (m *Manager) watch(ctx context.Context, s *session, nonce, refreshToken string) {
	defer m.remove(s.SessionID)
	for {
		delay := min(m.refreshEvery, time.Until(s.expires)*4/5)
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
		m.mu.Lock()
		active := s.active(time.Now())
		m.mu.Unlock()
		if !active {
			return
		}
		// Supply only the refresh token: a still-valid access token would
		// cause oauth2 to reuse stale authorization instead of refreshing.
		deadline := time.Now().Add(requestLimit)
		if s.expires.Before(deadline) {
			deadline = s.expires
		}
		request, cancel := context.WithDeadline(ctx, deadline)
		token, err := m.oauth.TokenSource(request, &oauth2.Token{RefreshToken: refreshToken}).Token()
		if err != nil {
			cancel()
			return
		}
		next, ok := m.verify(request, token, nonce, true)
		cancel()
		if !ok || next.Subject != s.Subject || (s.sid != "" && next.sid != "" && next.sid != s.sid) {
			return
		}
		if next.sid == "" {
			next.sid = s.sid
		}
		next.SessionID = s.SessionID
		refreshToken = token.RefreshToken
		m.mu.Lock()
		now := time.Now()
		if m.sessions[next.SessionID] != s || !s.active(now) || !now.Before(next.expires) {
			m.mu.Unlock()
			return
		}
		changed := !s.User.same(next.User)
		s.identity = next
		m.mu.Unlock()
		if changed {
			m.notify(next.SessionID)
		}
	}
}
