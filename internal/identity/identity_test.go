package identity

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/go-chi/chi/v5"
	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"golang.org/x/oauth2"
)

const origin = "https://rooms.example"

type fixture struct {
	*Manager
	router  chi.Router
	issuer  string
	signer  jose.Signer
	revoked chan string
	refresh chan bool
}

func setup(t *testing.T) *fixture {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.EdDSA, Key: key}, nil)
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{router: chi.NewRouter(), signer: signer, revoked: make(chan string, 8), refresh: make(chan bool, 1)}
	mux := http.NewServeMux()
	server := httptest.NewTLSServer(mux)
	t.Cleanup(server.Close)
	f.issuer = server.URL
	mux.HandleFunc("GET /.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{
			"issuer": f.issuer, "authorization_endpoint": f.issuer + "/authorize", "token_endpoint": f.issuer + "/token",
			"jwks_uri": f.issuer + "/keys", "id_token_signing_alg_values_supported": []string{"EdDSA"},
			"end_session_endpoint": f.issuer + "/logout",
		})
	})
	mux.HandleFunc("GET /keys", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: pub}}})
	})
	mux.HandleFunc("POST /token", f.token)
	ctx := oidc.ClientContext(t.Context(), server.Client())
	f.Manager, err = New(ctx, f.issuer, "rooms", "secret", origin, func(id string) {
		// Revocation listeners may synchronously re-enter the identity manager.
		f.Valid(User{SessionID: id})
		f.revoked <- id
	})
	if err != nil {
		t.Fatal(err)
	}
	f.Mount(f.router)
	return f
}

func (f *fixture) token(w http.ResponseWriter, r *http.Request) {
	client, secret, _ := r.BasicAuth()
	if client != "rooms" || secret != "secret" {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	now := time.Now()
	claims := map[string]any{
		"iss": f.issuer, "aud": "rooms", "sub": "123", "iat": now.Unix(), "exp": now.Add(5 * time.Minute).Unix(),
		"preferred_username": "alice", "groups": []string{"/staff", "alice", "/staff", "/docs/readers"},
	}
	refreshToken := "original"
	switch r.PostFormValue("grant_type") {
	case "authorization_code":
		code, err := url.ParseQuery(r.PostFormValue("code"))
		if err != nil || r.PostFormValue("redirect_uri") != origin+"/auth/callback" ||
			oauth2.S256ChallengeFromVerifier(r.PostFormValue("code_verifier")) != code.Get("code_challenge") {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		claims["nonce"] = code.Get("nonce")
		claims["sid"] = code.Get("sid")
		if code.Has("username") {
			claims["preferred_username"] = code.Get("username")
		}
		if code.Has("expired") {
			claims["exp"] = now.Add(-time.Minute).Unix()
		}
	case "refresh_token":
		select {
		case ok := <-f.refresh:
			if !ok || r.PostFormValue("refresh_token") != "original" {
				http.Error(w, `{"error":"invalid_grant"}`, http.StatusBadRequest)
				return
			}
		case <-r.Context().Done():
			return
		}
		claims["groups"] = []string{"/visitors"}
		refreshToken = "rotated"
	default:
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	raw, err := jwt.Signed(f.signer).Claims(claims).Serialize()
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	json.NewEncoder(w).Encode(map[string]any{"access_token": "access", "refresh_token": refreshToken, "id_token": raw})
}

func cookie(t *testing.T, w *httptest.ResponseRecorder, name string) *http.Cookie {
	t.Helper()
	for _, c := range w.Result().Cookies() {
		if c.Name == name && c.Secure && c.HttpOnly && c.Domain == "" && c.Path == "/" && c.SameSite == http.SameSiteLaxMode {
			return c
		}
	}
	t.Fatalf("missing or insecure %s cookie", name)
	return nil
}

func (f *fixture) begin(t *testing.T, target string) (*http.Cookie, url.Values) {
	t.Helper()
	w := httptest.NewRecorder()
	if _, ok := f.Require(w, httptest.NewRequest("GET", target, nil), true); ok || w.Code != http.StatusFound {
		t.Fatal("expected login redirect")
	}
	u, err := url.Parse(w.Header().Get("Location"))
	if err != nil || u.Scheme+"://"+u.Host+u.Path != f.issuer+"/authorize" {
		t.Fatal("wrong authorization endpoint")
	}
	q := u.Query()
	if q.Get("response_type") != "code" || q.Get("redirect_uri") != origin+"/auth/callback" || q.Get("nonce") == "" ||
		q.Get("state") == "" || q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") == "" || q.Has("client_secret") {
		t.Fatal("insecure authorization request")
	}
	return cookie(t, w, loginCookie), q
}

func (f *fixture) finish(c *http.Cookie, q url.Values) *httptest.ResponseRecorder {
	params := url.Values{"state": {q.Get("state")}, "code": {q.Encode()}}
	r := httptest.NewRequest("GET", "/auth/callback?"+params.Encode(), nil)
	r.AddCookie(c)
	w := httptest.NewRecorder()
	f.router.ServeHTTP(w, r)
	return w
}

func (f *fixture) login(t *testing.T, sid string) (*http.Cookie, User) {
	t.Helper()
	const target = "/room/a/?x=1"
	c, q := f.begin(t, target)
	q.Set("sid", sid)
	w := f.finish(c, q)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != target || cookie(t, w, loginCookie).MaxAge >= 0 {
		t.Fatalf("callback did not return to room: %d %s", w.Code, w.Body)
	}
	browser := cookie(t, w, sessionCookie)
	r := httptest.NewRequest("GET", "/user/", nil)
	r.AddCookie(browser)
	u, ok := f.Require(httptest.NewRecorder(), r, false)
	if !ok || u.Username != "alice" || u.Subject != "123" || !slices.Equal(u.Groups, []string{"/docs/readers", "/staff"}) || !f.Valid(u) {
		t.Fatalf("unexpected identity: %+v", u)
	}
	return browser, u
}

func TestLoginLogout(t *testing.T) {
	f := setup(t)
	w := httptest.NewRecorder()
	if _, ok := f.Require(w, httptest.NewRequest("GET", "/room/a/api", nil), false); ok || w.Code != http.StatusUnauthorized || w.Header().Get("Location") != "" {
		t.Fatal("unauthenticated API request should get a 401 without a redirect")
	}
	browser, u := f.login(t, "session")
	for _, from := range []string{"https://elsewhere.example", "", origin} {
		r := httptest.NewRequest("POST", "/auth/logout", nil)
		r.Header.Set("Origin", from)
		r.AddCookie(browser)
		w := httptest.NewRecorder()
		f.router.ServeHTTP(w, r)
		if from != origin {
			if w.Code != http.StatusForbidden || !f.Valid(u) {
				t.Fatal("cross-origin logout succeeded")
			}
		} else if w.Code != http.StatusSeeOther || !strings.HasPrefix(w.Header().Get("Location"), f.issuer+"/logout?") ||
			cookie(t, w, sessionCookie).MaxAge >= 0 || f.Valid(u) {
			t.Fatal("logout did not clear the local and provider session")
		}
	}
	f.expectRevoked(t, u)
}

func TestCallbackRejectsInvalidLogin(t *testing.T) {
	f := setup(t)
	for _, tc := range []struct{ param, value string }{
		{"state", "forged"}, {"nonce", "wrong"}, {"code_challenge", "wrong"}, {"expired", "1"},
		{"username", ""}, {"username", "/staff"}, {"username", "a\nb"},
	} {
		c, q := f.begin(t, "/user/")
		q.Set(tc.param, tc.value)
		w := f.finish(c, q)
		if w.Code != http.StatusBadRequest && w.Code != http.StatusUnauthorized {
			t.Errorf("accepted invalid %s=%q", tc.param, tc.value)
		}
	}
	for _, target := range []string{"//evil.example", "/room/%2e%2e//evil.example", "/room/%5cevil.example", "/admin/"} {
		c, q := f.begin(t, target)
		if got := f.finish(c, q).Header().Get("Location"); got != "/user/" {
			t.Fatalf("unsafe return location %q for %q", got, target)
		}
	}
}

func (f *fixture) expectRevoked(t *testing.T, u User) {
	t.Helper()
	select {
	case id := <-f.revoked:
		if id != u.SessionID {
			t.Fatal("revoked a different browser")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("session was not revoked")
	}
}

func TestOpenWebSocketRefresh(t *testing.T) {
	f := setup(t)
	f.refreshEvery = 10 * time.Millisecond
	browser, before := f.login(t, "session")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	r := httptest.NewRequestWithContext(ctx, "GET", "/room/a/ws", nil)
	r.Header.Set("Upgrade", "websocket")
	r.AddCookie(browser)
	if _, ok := f.Require(httptest.NewRecorder(), r, false); !ok {
		t.Fatal("websocket not authorized")
	}
	f.mu.Lock()
	f.sessions[before.SessionID].lastSeen = time.Now().Add(-2 * idleTimeout)
	f.mu.Unlock()
	f.refresh <- true
	f.expectRevoked(t, before)
	after := before
	after.Groups = []string{"/visitors"}
	if f.Valid(before) || !f.Valid(after) {
		t.Fatal("refresh did not replace stale permissions")
	}
	f.refresh <- false
	f.expectRevoked(t, after)
	if f.Valid(after) {
		t.Fatal("failed refresh left socket authorized")
	}
}

func TestBackchannelLogout(t *testing.T) {
	f := setup(t)
	_, a := f.login(t, "sid-a")
	_, b := f.login(t, "sid-b")
	claims := map[string]any{
		"iss": f.issuer, "aud": "rooms", "sub": "123", "sid": "sid-a", "iat": time.Now().Unix(),
		"jti": "event-1", "events": map[string]any{logoutClaim: map[string]any{}},
	}
	post := func(want int) {
		t.Helper()
		token, err := jwt.Signed(f.signer).Claims(claims).Serialize()
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest("POST", "/auth/backchannel-logout", strings.NewReader("logout_token="+token))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		f.router.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("backchannel status %d, want %d", w.Code, want)
		}
	}
	claims["nonce"] = ""
	post(http.StatusBadRequest)
	delete(claims, "nonce")
	claims["aud"] = "other"
	post(http.StatusBadRequest)
	claims["aud"] = "rooms"
	claims["exp"] = time.Now().Add(-time.Minute).Unix()
	post(http.StatusBadRequest)
	delete(claims, "exp")
	if !f.Valid(a) || !f.Valid(b) {
		t.Fatal("invalid logout revoked a browser")
	}
	post(http.StatusOK)
	f.expectRevoked(t, a)
	if f.Valid(a) || !f.Valid(b) {
		t.Fatal("sid logout revoked the wrong sessions")
	}
	post(http.StatusBadRequest)
	delete(claims, "sid")
	claims["jti"] = "event-2"
	post(http.StatusOK)
	f.expectRevoked(t, b)
	if f.Valid(b) {
		t.Fatal("subject logout left browser authorized")
	}
}
