package gateway

import (
	"context"
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"net/http"
	"net/url"
	"path"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/m1k1o/neko-rooms/internal/config"
	"github.com/m1k1o/neko-rooms/internal/identity"
	"github.com/m1k1o/neko-rooms/internal/keycloak"
	"github.com/m1k1o/neko-rooms/internal/types"
	"github.com/spf13/viper"
)

type provider interface {
	Mount(chi.Router)
	Require(http.ResponseWriter, *http.Request, bool) (identity.User, bool)
	Valid(identity.User) bool
}

type Gateway struct {
	*store
	sessions
	id       provider
	keycloak *keycloak.Client
	origin   string
	admin    string
	rooms    types.RoomManager
}

func New(ctx context.Context, c *config.Room, server *config.Server, rooms types.RoomManager) (*Gateway, error) {
	issuer, client, secret := viper.GetString("oidc.issuer"), viper.GetString("oidc.client_id"), viper.GetString("oidc.client_secret")
	if issuer == "" && client == "" && secret == "" {
		return nil, nil
	}
	u := c.GetInstanceUrl()
	if issuer == "" || client == "" || secret == "" {
		return nil, errors.New("OIDC requires issuer, client ID and client secret")
	}
	if !c.StorageEnabled || c.StorageInternal == "" || c.Traefik.Enabled || server.CORS || server.Admin.Username == "" || server.Admin.Password == "" || server.Admin.ProxyAuth != "" {
		return nil, errors.New("OIDC requires storage, the built-in room proxy, Basic admin credentials and CORS disabled")
	}
	if u.Scheme != "https" || u.Host == "" || strings.Contains(u.Host, "*") || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") || c.PathPrefix != "/room" {
		return nil, errors.New("OIDC requires an HTTPS instance origin and /room/ prefix")
	}
	for _, reserved := range []string{"/room", "/user", "/auth"} {
		if server.Admin.PathPrefix == reserved || strings.HasPrefix(server.Admin.PathPrefix, reserved+"/") {
			return nil, errors.New("admin path conflicts with a reserved OIDC route")
		}
	}
	s, err := openStore(c.StorageInternal, issuer)
	if err != nil {
		return nil, err
	}
	g := &Gateway{store: s, origin: "https://" + u.Host, admin: server.Admin.Username, rooms: rooms,
		sessions: sessions{bindings: make(map[sessionKey]*binding), operators: make(map[string]operatorGrant)}}
	id, err := identity.New(ctx, issuer, client, secret, g.origin, g.revokeUser)
	if err != nil {
		return nil, err
	}
	kc, err := keycloak.New(issuer, client, secret)
	if err != nil {
		return nil, err
	}
	g.keycloak = kc
	if err != nil {
		return nil, err
	}
	g.id = id
	c.TrustedPublicKey = base64.RawURLEncoding.EncodeToString(s.key.Public().(ed25519.PublicKey))
	c.InitAccess = g.setAccess
	c.StatsToken = func(audience string) string {
		mac := hmac.New(sha256.New, s.key)
		mac.Write([]byte("neko-rooms-stats:" + audience))
		return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	}
	c.NekoImages = []string{config.TrustedImage}
	go g.maintain(ctx)
	return g, nil
}

func (g *Gateway) KeycloakUsers() *keycloak.Client { return g.keycloak }
func (g *Gateway) ActiveUsers() []identity.User {
	if manager, ok := g.id.(*identity.Manager); ok {
		return manager.ActiveUsers()
	}
	return nil
}

func (g *Gateway) setAccess(id string, a types.RoomAccess) error {
	if err := g.put(id, a); err != nil {
		return err
	}
	g.revoke(func(_ sessionKey, b *binding) bool {
		return b.room.AccessID == id && !b.owner.operator && role(a, b.owner.User) != b.role
	})
	return nil
}

func (g *Gateway) Describe(entry *types.RoomEntry) {
	if a, ok := g.lookup(entry.AccessID); ok {
		entry.Access = &a
	}
}

const operatorCookie = "__Secure-neko-operator"

// Operate on the exact entry matched by the proxy, not a second name lookup
// which might already refer to a replacement container.
func (g *Gateway) ServeRoom(w http.ResponseWriter, r *http.Request, room Room, prefix string, ready bool, next http.Handler) {
	if !strings.HasPrefix(r.URL.Path, prefix) || r.URL.RawPath != "" || path.Clean(r.URL.Path) != strings.TrimSuffix(r.URL.Path, "/") {
		http.Error(w, "invalid room path", 400)
		return
	}
	suffix := strings.TrimPrefix(r.URL.Path, prefix)
	navigation := r.Method == http.MethodGet && (suffix == "" || suffix == "/") && !r.URL.Query().Has("wait")
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		http.Error(w, "invalid query", 400)
		return
	}
	if q.Has("pwd") || q.Has("usr") || q.Has("token") {
		for _, k := range []string{"pwd", "usr", "token"} {
			q.Del(k)
		}
		r.URL.RawQuery = q.Encode()
		if navigation {
			http.Redirect(w, r, r.URL.RequestURI(), http.StatusSeeOther)
			return
		}
	}
	var p principal
	if c, err := r.Cookie(operatorCookie); err == nil {
		p = principal{operator: true, User: identity.User{Username: g.admin, Subject: "operator", SessionID: c.Value}}
		if g.permitted(p, room) == "" {
			p = principal{}
		}
	}
	if !p.operator {
		u, ok := g.id.Require(w, r, navigation)
		if !ok {
			return
		}
		p.User = u
	}
	level := g.permitted(p, room)
	if level == "" {
		http.Error(w, "room access denied", 403)
		return
	}
	if !ready || suffix == "" {
		next.ServeHTTP(w, r)
		return
	}
	if strings.HasPrefix(suffix, "/api/") {
		switch strings.Split(strings.TrimPrefix(suffix, "/api/"), "/")[0] {
		case "trusted", "login", "profile", "members", "members_bulk", "batch":
			http.Error(w, "managed by neko-rooms", 403)
			return
		case "oauth":
			if suffix != "/api/oauth/config" || r.Method != "GET" {
				http.Error(w, "managed by neko-rooms", 403)
				return
			}
		case "logout":
			if r.Method != "POST" {
				w.WriteHeader(405)
				return
			}
			g.revoke(func(k sessionKey, _ *binding) bool { return k.session == p.SessionID && k.audience == room.Audience })
			if p.operator {
				g.mu.Lock()
				delete(g.operators, p.SessionID)
				g.mu.Unlock()
			}
			writeJSON(w, 200, true)
			return
		default:
			b, err := g.acquire(r.Context(), room, p, level)
			if errors.Is(err, errDenied) {
				http.Error(w, "room access denied", 403)
				return
			}
			if err != nil {
				http.Error(w, "unable to establish room session", 502)
				return
			}
			defer g.release(b)
			r = r.WithContext(context.WithValue(r.Context(), bindingKey{}, b))
		}
	}
	next.ServeHTTP(w, r)
}

type bindingKey struct{}

// Called by ReverseProxy.Rewrite after it removes hop-by-hop headers. Never
// forward the browser's platform cookies, Basic credentials or identity headers.
func (g *Gateway) Rewrite(r *http.Request) {
	for name := range r.Header {
		if strings.HasPrefix(name, "X-Forwarded-") || strings.HasPrefix(name, "X-Auth-") {
			r.Header.Del(name)
		}
	}
	r.Header.Del("Cookie")
	r.Header.Del("Authorization")
	r.Header.Del("Referer")
	r.Header.Set("X-Forwarded-Proto", "https")
	r.Header.Set("X-Forwarded-Host", strings.TrimPrefix(g.origin, "https://"))
	if b, ok := r.Context().Value(bindingKey{}).(*binding); ok {
		r.Header.Set("Authorization", "Bearer "+b.token)
	}
}

func (g *Gateway) Response(res *http.Response) error {
	res.Header.Del("Set-Cookie")
	if res.StatusCode == 401 {
		if b, ok := res.Request.Context().Value(bindingKey{}).(*binding); ok {
			g.remove(sessionKey{b.owner.SessionID, b.room.Audience}, b)
		}
	}
	return nil
}

// Prevent cross-site mutations, including WebSocket upgrades. Non-browser
// Basic API clients may omit Origin; the public portal never may.
func (g *Gateway) Protect(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.EqualFold("https://"+r.Host, g.origin) {
			http.Error(w, "unexpected host", 400)
			return
		}
		w.Header().Set("Referrer-Policy", "same-origin")
		w.Header().Set("X-Frame-Options", "SAMEORIGIN")
		w.Header().Set("Cache-Control", "private, no-store")
		if r.URL.Path != "/auth/backchannel-logout" && (r.Method != "GET" && r.Method != "HEAD" || r.Header.Get("Upgrade") != "") {
			origin := r.Header.Get("Origin")
			_, _, basic := r.BasicAuth()
			if origin != g.origin && !(origin == "" && basic && r.Header.Get("Sec-Fetch-Site") == "" && r.Header.Get("Upgrade") == "") {
				http.Error(w, "same-origin request required", 403)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}
