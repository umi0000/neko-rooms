// Package identity authenticates portal and room requests with OpenID Connect.
package identity

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/go-chi/chi/v5"
	"golang.org/x/oauth2"
)

const (
	loginCookie   = "__Host-neko-login"
	sessionCookie = "__Host-neko-session"
	loginLifetime = 5 * time.Minute
	requestLimit  = 10 * time.Second
)

type User struct {
	SessionID string
	Subject   string
	Username  string
	Groups    []string
}

type Manager struct {
	ctx            context.Context
	client         *http.Client
	oauth          oauth2.Config
	verifier       *oidc.IDTokenVerifier
	logoutVerifier *oidc.IDTokenVerifier
	origin         string
	logoutURL      string
	loginKey       [32]byte
	refreshEvery   time.Duration
	onRevoke       func(string)

	mu       sync.Mutex
	sessions map[string]*session
	logouts  map[string]logoutEvent
}

func httpsURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil && u.Fragment == ""
}

// New discovers the issuer once. The supplied context owns all browser sessions.
func New(ctx context.Context, issuer, clientID, clientSecret, externalURL string, onRevoke func(sessionID string)) (*Manager, error) {
	if !httpsURL(issuer) || strings.ContainsAny(issuer, "?#") || !httpsURL(externalURL) ||
		strings.ContainsAny(strings.TrimPrefix(externalURL, "https://"), "/?#") || clientID == "" || clientSecret == "" {
		return nil, errors.New("OIDC requires an HTTPS issuer, HTTPS public origin, client ID and client secret")
	}
	client := &http.Client{
		Timeout: requestLimit,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	if c, ok := ctx.Value(oauth2.HTTPClient).(*http.Client); ok {
		client.Transport = c.Transport
	}
	ctx = oidc.ClientContext(ctx, client)
	provider, err := oidc.NewProvider(ctx, issuer)
	if err != nil {
		return nil, errors.New("OIDC discovery failed")
	}
	var metadata struct {
		JWKS   string `json:"jwks_uri"`
		Logout string `json:"end_session_endpoint"`
	}
	endpoint := provider.Endpoint()
	if provider.Claims(&metadata) != nil || !httpsURL(endpoint.AuthURL) || !httpsURL(endpoint.TokenURL) ||
		!httpsURL(metadata.JWKS) || (metadata.Logout != "" && !httpsURL(metadata.Logout)) {
		return nil, errors.New("missing or insecure OIDC endpoints")
	}
	endpoint.AuthStyle = oauth2.AuthStyleInHeader
	logoutURL := "/user/"
	if metadata.Logout != "" {
		// Keycloak accepts client_id without placing an ID token in browser history.
		u, _ := url.Parse(metadata.Logout)
		q := u.Query()
		q.Set("client_id", clientID)
		q.Set("post_logout_redirect_uri", externalURL+"/user/")
		u.RawQuery = q.Encode()
		logoutURL = u.String()
	}
	m := &Manager{
		ctx:    ctx,
		client: client,
		oauth: oauth2.Config{
			ClientID:     clientID,
			ClientSecret: clientSecret,
			Endpoint:     endpoint,
			RedirectURL:  externalURL + "/auth/callback",
			Scopes:       []string{oidc.ScopeOpenID, "profile"},
		},
		verifier: provider.Verifier(&oidc.Config{ClientID: clientID}),
		// Back-channel logout permits tokens without exp. Validate their
		// lifetime separately, including a mandatory recent iat.
		logoutVerifier: provider.Verifier(&oidc.Config{ClientID: clientID, SkipExpiryCheck: true}),
		origin:         externalURL,
		logoutURL:      logoutURL,
		refreshEvery:   time.Minute,
		onRevoke:       onRevoke,
		sessions:       make(map[string]*session),
		logouts:        make(map[string]logoutEvent),
	}
	rand.Read(m.loginKey[:])
	return m, nil
}

// ActiveUsers returns unique users with a currently active neko-rooms login session.
func (m *Manager) ActiveUsers() []User {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now()
	seen := make(map[string]bool)
	out := make([]User, 0, len(m.sessions))
	for _, s := range m.sessions {
		if !s.active(now) || seen[s.Username] {
			continue
		}
		seen[s.Username] = true
		u := s.User
		u.Groups = slices.Clone(u.Groups)
		out = append(out, u)
	}
	slices.SortFunc(out, func(a, b User) int { return strings.Compare(a.Username, b.Username) })
	return out
}

func (m *Manager) Mount(r chi.Router) {
	r.Get("/auth/callback", m.callback)
	r.Post("/auth/logout", m.logout)
	r.Post("/auth/backchannel-logout", m.backchannelLogout)
}

func setCookie(w http.ResponseWriter, name, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{
		Name: name, Value: value, Path: "/", MaxAge: maxAge,
		HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode,
	})
}

func returnPath(u *url.URL) string {
	if (!strings.HasPrefix(u.Path, "/room/") && !strings.HasPrefix(u.Path, "/user/")) ||
		strings.Contains(u.Path, `\`) || strings.IndexFunc(u.Path, unicode.IsControl) >= 0 ||
		strings.Contains(u.Path+"/", "/../") || strings.Contains(u.Path+"/", "/./") {
		return "/user/"
	}
	// Re-escape the decoded path; never redirect to a supplied scheme or host.
	local := (&url.URL{Path: u.Path, RawQuery: u.RawQuery}).RequestURI()
	if len(local) > 2048 || strings.IndexFunc(local, unicode.IsControl) >= 0 {
		return "/user/"
	}
	return local
}

type login struct {
	Nonce    string
	Verifier string
	ReturnTo string
	Expires  int64
}

// Bind state to an HttpOnly browser cookie without retaining unauthenticated
// requests in memory or sending the PKCE verifier or destination to the issuer.
func (m *Manager) state(cookie string) string {
	mac := hmac.New(sha256.New, m.loginKey[:])
	mac.Write([]byte(cookie))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// Require redirects unauthenticated navigations only. A failed call always
// writes the response; API and WebSocket callers receive a plain 401.
func (m *Manager) Require(w http.ResponseWriter, r *http.Request, navigation bool) (User, bool) {
	if user, ok := m.current(r); ok {
		return user, true
	}
	w.Header().Set("Cache-Control", "no-store")
	if !navigation || r.Method != http.MethodGet {
		http.Error(w, "authentication required", http.StatusUnauthorized)
		return User{}, false
	}
	l := login{
		Nonce: rand.Text(), Verifier: oauth2.GenerateVerifier(),
		ReturnTo: returnPath(r.URL), Expires: time.Now().Add(loginLifetime).Unix(),
	}
	data, _ := json.Marshal(l)
	cookie := base64.RawURLEncoding.EncodeToString(data)
	setCookie(w, loginCookie, cookie, int(loginLifetime.Seconds()))
	w.Header().Set("Referrer-Policy", "no-referrer")
	http.Redirect(w, r, m.oauth.AuthCodeURL(m.state(cookie), oidc.Nonce(l.Nonce), oauth2.S256ChallengeOption(l.Verifier)), http.StatusFound)
	return User{}, false
}

func (m *Manager) callback(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	q := r.URL.Query()
	c, err := r.Cookie(loginCookie)
	if err != nil || !hmac.Equal([]byte(q.Get("state")), []byte(m.state(c.Value))) {
		http.Error(w, "invalid login state", http.StatusBadRequest)
		return
	}
	setCookie(w, loginCookie, "", -1)
	data, err := base64.RawURLEncoding.DecodeString(c.Value)
	var l login
	if err != nil || json.Unmarshal(data, &l) != nil || time.Now().Unix() >= l.Expires || q.Get("code") == "" || q.Has("error") {
		http.Error(w, "invalid or expired login", http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(oidc.ClientContext(r.Context(), m.client), requestLimit)
	defer cancel()
	token, err := m.oauth.Exchange(ctx, q.Get("code"), oauth2.VerifierOption(l.Verifier))
	if err != nil {
		http.Error(w, "login failed", http.StatusUnauthorized)
		return
	}
	id, ok := m.verify(ctx, token, l.Nonce, false)
	if !ok || !m.start(r, id, l.Nonce, token.RefreshToken) {
		http.Error(w, "invalid identity", http.StatusUnauthorized)
		return
	}
	setCookie(w, sessionCookie, id.SessionID, 0)
	http.Redirect(w, r, l.ReturnTo, http.StatusSeeOther)
}
