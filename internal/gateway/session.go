package gateway

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/m1k1o/neko-rooms/internal/identity"
)

type Room struct {
	AccessID, Audience, Host string
}

func RoomFromLabels(labels map[string]string, host string) Room {
	return Room{AccessID: labels["m1k1o.neko_rooms.access_id"], Audience: labels["m1k1o.neko_rooms.audience"], Host: host}
}

type principal struct {
	identity.User
	operator bool
}

type sessionKey struct{ session, audience string }

type binding struct {
	room   Room
	owner  principal
	role   string
	ready  chan struct{}
	token  string // immutable once ready closes
	active int
	last   time.Time
}

type sessions struct {
	mu        sync.Mutex
	bindings  map[sessionKey]*binding
	operators map[string]operatorGrant
}

type operatorGrant struct {
	audience string
	expires  time.Time
}

func (g *Gateway) permitted(p principal, room Room) string {
	if room.Audience == "" || room.AccessID == "" {
		return ""
	}
	if p.operator {
		g.mu.Lock()
		grant := g.operators[p.SessionID]
		g.mu.Unlock()
		if grant.audience == room.Audience && time.Now().Before(grant.expires) {
			return "admin"
		}
	} else if g.id.Valid(p.User) {
		a, _ := g.lookup(room.AccessID)
		return role(a, p.User)
	}
	return ""
}

func (g *Gateway) ticket(b *binding) string {
	enc := base64.RawURLEncoding.EncodeToString
	now := time.Now().Unix()
	payload, _ := json.Marshal(map[string]any{
		"iss": "neko-rooms", "aud": b.room.Audience, "sub": b.owner.Subject,
		"username": b.owner.Username, "role": b.role, "jti": rand.Text(), "iat": now, "exp": now + 30,
	})
	data := enc([]byte(`{"alg":"EdDSA","typ":"JWT"}`)) + "." + enc(payload)
	return data + "." + enc(ed25519.Sign(g.key, []byte(data)))
}

// Never follow redirects or use HTTP_PROXY for internal signed assertions or tokens.
var backend = http.Client{
	Transport: &http.Transport{IdleConnTimeout: time.Minute}, Timeout: 5 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

func (room Room) post(ctx context.Context, endpoint, bearer string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+room.Host+"/api/"+endpoint, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+bearer)
	res, err := backend.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusForbidden {
		return errDenied
	}
	if res.StatusCode/100 != 2 {
		return errors.New("room rejected session")
	}
	body := io.LimitReader(res.Body, 64<<10)
	if out != nil {
		return json.NewDecoder(body).Decode(out)
	}
	_, err = io.Copy(io.Discard, body)
	return err
}

var errDenied = errors.New("room access denied")

// Reserve a slot before doing I/O. Concurrent requests share one exchange. A
// revocation removes the slot even if the room hasn't answered yet.
func (g *Gateway) acquire(ctx context.Context, room Room, p principal, level string) (*binding, error) {
	key := sessionKey{p.SessionID, room.Audience}
	g.mu.Lock()
	b := g.bindings[key]
	if b == nil {
		b = &binding{room: room, owner: p, role: level, ready: make(chan struct{}), last: time.Now()}
		g.bindings[key] = b
		g.mu.Unlock()
		var result struct {
			Token string `json:"token"`
		}
		err := room.post(ctx, "trusted", g.ticket(b), &result)
		g.mu.Lock()
		b.token = result.Token
		if err != nil || b.token == "" {
			if g.bindings[key] == b {
				delete(g.bindings, key)
			}
			close(b.ready)
			g.mu.Unlock()
			if err == nil {
				err = errors.New("missing session token")
			}
			return nil, err
		}
		close(b.ready)
		g.mu.Unlock()
	} else {
		g.mu.Unlock()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-b.ready:
		}
	}
	// Access or group membership may have changed during the round trip.
	if b.role != level || g.permitted(p, room) != level {
		g.remove(key, b)
		return nil, errDenied
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.bindings[key] != b {
		return nil, errDenied
	}
	b.last = time.Now()
	b.active++
	return b, nil
}

func (g *Gateway) release(b *binding) {
	g.mu.Lock()
	defer g.mu.Unlock()
	b.active--
	b.last = time.Now()
}

func (g *Gateway) remove(key sessionKey, expected *binding) {
	g.revoke(func(k sessionKey, b *binding) bool { return k == key && b == expected })
}

func (g *Gateway) revoke(match func(sessionKey, *binding) bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for k, b := range g.bindings {
		if !match(k, b) {
			continue
		}
		delete(g.bindings, k)
		go func() {
			<-b.ready
			if b.token != "" {
				_ = b.room.post(context.Background(), "logout", b.token, nil)
			}
		}()
	}
}

func (g *Gateway) revokeUser(id string) {
	g.revoke(func(k sessionKey, _ *binding) bool { return k.session == id })
}

func (g *Gateway) Forget(audience string) {
	g.revoke(func(k sessionKey, _ *binding) bool { return k.audience == audience })
}

// Native sessions have a short lease. Even a gateway crash or a failed logout
// cannot leave an indefinitely authorized WebRTC stream.
func (g *Gateway) maintain(ctx context.Context) {
	ticker := time.NewTicker(45 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			g.revoke(func(sessionKey, *binding) bool { return true })
			return
		case now := <-ticker.C:
			g.mu.Lock()
			for id, op := range g.operators {
				if !now.Before(op.expires) {
					delete(g.operators, id)
				}
			}
			pending := make(map[sessionKey]*binding, len(g.bindings))
			for k, b := range g.bindings {
				pending[k] = b
			}
			g.mu.Unlock()
			for k, b := range pending {
				g.mu.Lock()
				idle := b.active == 0 && now.Sub(b.last) > time.Minute
				g.mu.Unlock()
				if idle || g.permitted(b.owner, b.room) != b.role {
					g.remove(k, b)
					continue
				}
				go func() {
					<-b.ready
					if b.token != "" && b.room.post(ctx, "trusted/renew", b.token, nil) != nil {
						g.remove(k, b)
					}
				}()
			}
		}
	}
}
