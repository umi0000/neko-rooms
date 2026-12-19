package gateway

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/m1k1o/neko-rooms/internal/config"
	"github.com/m1k1o/neko-rooms/internal/identity"
	"github.com/m1k1o/neko-rooms/internal/types"
)

type testIdentity struct{ identity.User }

func (testIdentity) Mount(chi.Router) {}
func (t testIdentity) Require(http.ResponseWriter, *http.Request, bool) (identity.User, bool) {
	return t.User, true
}
func (t testIdentity) Valid(u identity.User) bool { return u.SessionID == t.SessionID }

type testRooms struct {
	types.RoomManager
	created []types.RoomSettings
}

func (m *testRooms) Create(ctx context.Context, s types.RoomSettings) (string, error) {
	m.created = append(m.created, s)
	return "new", nil
}
func (*testRooms) Start(context.Context, string) error { return nil }
func (*testRooms) GetEntry(context.Context, string) (*types.RoomEntry, error) {
	return &types.RoomEntry{AccessID: "a", Name: "abc", ContainerLabels: map[string]string{"m1k1o.neko_rooms.audience": "abc"}}, nil
}
func (*testRooms) List(context.Context, map[string]string) ([]types.RoomEntry, error) {
	return []types.RoomEntry{{AccessID: "a", Name: "abc", Labels: map[string]string{"internal": "hidden"}}, {AccessID: "b", Name: "private"}}, nil
}

func fixture(t *testing.T) *Gateway {
	t.Helper()
	s, err := openStore(t.TempDir(), "https://id.test")
	if err != nil {
		t.Fatal(err)
	}
	return &Gateway{store: s, origin: "https://rooms.test", rooms: &testRooms{}, id: testIdentity{identity.User{SessionID: "browser", Subject: "subject", Username: "alice", Groups: []string{"/team/a"}}}, sessions: sessions{bindings: make(map[sessionKey]*binding), operators: make(map[string]operatorGrant)}}
}

func TestPolicyPersistenceAndIsolation(t *testing.T) {
	root := t.TempDir()
	s, err := openStore(root, "issuer")
	if err != nil {
		t.Fatal(err)
	}
	if s.allowed() {
		t.Fatal("portal creation must be opt-in")
	}
	if err = s.setAllowed(true); err != nil {
		t.Fatal(err)
	}
	if err = s.put("abc", types.RoomAccess{Admins: []string{"/team"}, Users: []string{"alice"}}); err != nil {
		t.Fatal(err)
	}
	next, err := openStore(root, "issuer")
	if err != nil {
		t.Fatal(err)
	}
	if !next.key.Equal(s.key) || !next.allowed() {
		t.Fatal("key or settings changed across restart")
	}
	a, ok := next.lookup("abc")
	if !ok {
		t.Fatal("lost ACL")
	}
	for _, tc := range []struct{ username, group, want string }{{"alice", "/team/a", "user"}, {"bob", "/team/a", ""}, {"bob", "/team", "admin"}, {"alice", "/team", "admin"}, {"Alice", "/other", ""}} {
		if got := role(a, identity.User{Username: tc.username, Groups: []string{tc.group}}); got != tc.want {
			t.Errorf("%+v got %q", tc, got)
		}
	}
	if _, err = openStore(root, "other-issuer"); err == nil {
		t.Fatal("different realm reused ACLs")
	}
}

func TestPortalCannotCopyOrGrantItselfAccess(t *testing.T) {
	g := fixture(t)
	router := chi.NewRouter()
	g.Mount(router, "")
	router.Put("/api/access", g.Options)
	router.Put("/api/rooms/{roomId}/access", g.Edit)
	handle := g.Protect(router)
	call := func(method, p, body string, admin bool) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, g.origin+p, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Origin", g.origin)
		if admin {
			r = r.WithContext(types.WithAdminAuth(r.Context()))
		}
		w := httptest.NewRecorder()
		handle.ServeHTTP(w, r)
		return w
	}
	create := func(body string) int { return call("POST", "/user/api/rooms", body, false).Code }
	if create(`{"name":"abc"}`) != 403 {
		t.Fatal("creation enabled by default")
	}
	if call("PUT", "/api/access", `{"allow_create":true}`, false).Code != 403 {
		t.Fatal("portal user enabled creation")
	}
	if call("PUT", "/api/access", `{"allow_create":true}`, true).Code != 200 {
		t.Fatal("cannot enable creation")
	}
	for _, field := range []string{`"inherit_browser_data":true`, `"access":{"admins":["alice"]}`, `"mounts":[]`, `"envs":{}`, `"source":"abc"`} {
		if create(`{"name":"abc",`+field+`}`) != 400 {
			t.Fatalf("portal accepted %s", field)
		}
	}
	if create(`{"name":"myroom"}`) != 201 {
		t.Fatal("creation refused")
	}
	created := g.rooms.(*testRooms).created
	if len(created) != 1 || created[0].NekoImage != config.TrustedImage || len(created[0].Mounts) != 0 || role(*created[0].Access, identity.User{Username: "alice"}) != "user" {
		t.Fatalf("unsafe settings: %+v", created)
	}
	const acl = `{"admins":["/team/a"]}`
	if call("PUT", "/api/rooms/id/access", acl, false).Code != 403 {
		t.Fatal("ordinary user edited ACL")
	}
	if call("PUT", "/api/rooms/id/access", acl, true).Code != 200 {
		t.Fatal("admin ACL failed")
	}
	list := call("GET", "/user/api", "", false).Body.String()
	if !strings.Contains(list, "abc") || strings.Contains(list, "private") || strings.Contains(list, "hidden") || strings.Contains(list, "admins") {
		t.Fatal(list)
	}
	if call("PUT", "/api/access", `{"allow_create":false}`, true).Code != 200 || create(`{"name":"another"}`) != 403 {
		t.Fatal("disabling creation failed")
	}
}

func TestTrustedRoomExchangeAndRevoke(t *testing.T) {
	g := fixture(t)
	var exchanges atomic.Int32
	logout := make(chan struct{}, 1)
	roomServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/logout" && r.Header.Get("Authorization") == "Bearer internal" {
			logout <- struct{}{}
			return
		}
		if r.URL.Path != "/api/trusted" || r.Method != "POST" {
			t.Errorf("unexpected request %s", r.URL.Path)
			w.WriteHeader(400)
			return
		}
		exchanges.Add(1)
		parts := strings.Split(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), ".")
		if len(parts) != 3 {
			t.Error("missing assertion")
			w.WriteHeader(401)
			return
		}
		sig, _ := base64.RawURLEncoding.DecodeString(parts[2])
		if !ed25519.Verify(g.key.Public().(ed25519.PublicKey), []byte(parts[0]+"."+parts[1]), sig) {
			t.Error("invalid signature")
		}
		payload, _ := base64.RawURLEncoding.DecodeString(parts[1])
		var claims map[string]any
		if json.Unmarshal(payload, &claims) != nil || claims["role"] != "admin" || claims["username"] != "alice" || claims["aud"] != "only-this-room" {
			t.Errorf("bad claims: %s", payload)
		}
		io.WriteString(w, `{"token":"internal"}`)
	}))
	defer roomServer.Close()
	target := Room{Host: strings.TrimPrefix(roomServer.URL, "http://"), AccessID: "a", Audience: "only-this-room"}
	call := func(suffix string) int {
		r := httptest.NewRequest("GET", g.origin+"/room/abc/"+suffix+"?token=forged&pwd=secret", nil)
		r.Header.Set("Cookie", "session=browser")
		r.Header.Set("Authorization", "Bearer forged")
		w := httptest.NewRecorder()
		g.ServeRoom(w, r, target, "/room/abc", true, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			g.Rewrite(r)
			if r.URL.RawQuery != "" || r.Header.Get("Cookie") != "" || r.Header.Get("Authorization") != "Bearer internal" {
				t.Errorf("unexpected credentials forwarded")
			}
			w.WriteHeader(204)
		}))
		return w.Code
	}
	if call("api/whoami") != 403 {
		t.Fatal("default access allowed")
	}
	if err := g.setAccess("a", types.RoomAccess{Admins: []string{"/team/a"}}); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"api/trusted", "api/trusted/renew", "api/login", "api/profile", "api/batch"} {
		if call(p) != 403 {
			t.Errorf("exposed %s", p)
		}
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if call("api/whoami") != 204 {
				t.Error("whoami failed")
			}
		}()
	}
	wg.Wait()
	if call("api/ws") != 204 || exchanges.Load() != 1 {
		t.Fatal("did not reuse native session")
	}
	if err := g.setAccess("a", types.RoomAccess{}); err != nil {
		t.Fatal(err)
	}
	if call("api/ws") != 403 {
		t.Fatal("revoked session still allowed")
	}
	select {
	case <-logout:
	case <-time.After(time.Second):
		t.Fatal("native session not revoked")
	}
}
