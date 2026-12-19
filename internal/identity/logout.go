package identity

import (
	"encoding/json"
	"net/http"
	"time"
)

func (m *Manager) logout(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Header.Get("Origin") != m.origin {
		http.Error(w, "invalid origin", http.StatusForbidden)
		return
	}
	if c, err := r.Cookie(sessionCookie); err == nil {
		m.remove(c.Value)
	}
	setCookie(w, sessionCookie, "", -1)
	setCookie(w, loginCookie, "", -1)
	http.Redirect(w, r, m.logoutURL, http.StatusSeeOther)
}

const (
	logoutClaim = "http://schemas.openid.net/event/backchannel-logout"
	logoutAge   = 5 * time.Minute
)

type logoutEvent struct {
	sid     string
	subject string
	issued  time.Time
}

func (e logoutEvent) matches(id identity) bool {
	return (e.sid == "" || e.sid == id.sid) && (e.subject == "" || e.subject == id.Subject)
}

// A back-channel request can race a login that is still exchanging its code.
// Called with m.mu held, before committing the new session.
func (m *Manager) loggedOut(id identity) bool {
	for _, event := range m.logouts {
		if !id.issued.After(event.issued) && event.matches(id) {
			return true
		}
	}
	return false
}

func (m *Manager) backchannelLogout(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if r.ParseForm() != nil || len(r.PostForm["logout_token"]) != 1 {
		http.Error(w, "invalid logout request", http.StatusBadRequest)
		return
	}
	token, err := m.logoutVerifier.Verify(r.Context(), r.PostForm.Get("logout_token"))
	var claims struct {
		SID       string                     `json:"sid"`
		ID        string                     `json:"jti"`
		Nonce     json.RawMessage            `json:"nonce"`
		Events    map[string]json.RawMessage `json:"events"`
		NotBefore int64                      `json:"nbf"`
	}
	now := time.Now()
	var event map[string]json.RawMessage
	if err != nil || token.Claims(&claims) != nil || claims.ID == "" || claims.Nonce != nil ||
		(claims.SID == "" && token.Subject == "") || json.Unmarshal(claims.Events[logoutClaim], &event) != nil || event == nil ||
		token.IssuedAt.After(now.Add(time.Minute)) || !now.Before(token.IssuedAt.Add(logoutAge)) ||
		claims.NotBefore > now.Unix() || (!token.Expiry.IsZero() && !now.Before(token.Expiry)) {
		http.Error(w, "invalid logout token", http.StatusBadRequest)
		return
	}
	m.mu.Lock()
	for key, prior := range m.logouts {
		if !now.Before(prior.issued.Add(logoutAge)) {
			delete(m.logouts, key)
		}
	}
	if _, replay := m.logouts[claims.ID]; replay {
		m.mu.Unlock()
		http.Error(w, "replayed logout token", http.StatusBadRequest)
		return
	}
	e := logoutEvent{sid: claims.SID, subject: token.Subject, issued: token.IssuedAt}
	m.logouts[claims.ID] = e
	var removed []string
	for id, s := range m.sessions {
		if e.matches(s.identity) {
			delete(m.sessions, id)
			s.cancel()
			removed = append(removed, id)
		}
	}
	m.mu.Unlock()
	for _, id := range removed {
		m.notify(id)
	}
	w.WriteHeader(http.StatusOK)
}
