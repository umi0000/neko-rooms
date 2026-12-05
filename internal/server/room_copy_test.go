package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/m1k1o/neko-rooms/internal/api"
	"github.com/m1k1o/neko-rooms/internal/config"
	"github.com/m1k1o/neko-rooms/internal/types"
)

type copyRoomRecorder struct {
	types.RoomManager
	options []types.RoomCopyOptions
}

func (r *copyRoomRecorder) Config() types.RoomsConfig {
	return types.RoomsConfig{StorageEnabled: true}
}

func (r *copyRoomRecorder) Copy(_ context.Context, source string, options types.RoomCopyOptions) (*types.RoomEntry, error) {
	if source != "aaaaaaaaaaaa" {
		return nil, types.ErrRoomNotFound
	}
	r.options = append(r.options, options)
	return &types.RoomEntry{ID: "bbbbbbbbbbbb"}, nil
}

func TestRoomCopyAuthorization(t *testing.T) {
	const endpoint = "/admin/api/rooms/aaaaaaaaaaaa/copy"
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Header.Get("Authorization") {
		case "Bearer authorized":
			if r.Header.Get("X-Forwarded-Method") != http.MethodPost || r.Header.Get("X-Forwarded-Uri") != endpoint {
				http.Error(w, "incorrect proxy auth request", http.StatusBadRequest)
				return
			}
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusForbidden)
		}
	}))
	defer proxy.Close()

	for _, tc := range []struct {
		name, auth, credential, body, contentType, origin string
		status                                            int
		inherit                                           bool
	}{
		{name: "open server permits settings copy", body: `{}`, status: 201},
		{name: "open server rejects browser copy", body: `{"inherit_browser_data":true}`, status: 403},
		{name: "basic auth required", auth: "basic", body: `{"inherit_browser_data":true}`, status: 401},
		{name: "valid basic auth", auth: "basic", credential: "basic", body: `{"inherit_browser_data":true}`, origin: "http://rooms.test", status: 201, inherit: true},
		{name: "proxy denies room password", auth: "proxy", credential: "room-password", body: `{"inherit_browser_data":true}`, status: 403},
		{name: "proxy grants admin", auth: "proxy", credential: "authorized", body: `{"inherit_browser_data":true}`, status: 201, inherit: true},
		{name: "cross-origin browser request", auth: "basic", credential: "basic", body: `{"inherit_browser_data":true}`, origin: "https://elsewhere.test", status: 403},
		{name: "form post rejected", auth: "basic", credential: "basic", body: `{"inherit_browser_data":true}`, contentType: "text/plain", status: 415},
		{name: "unknown option rejected", body: `{"inherit_browser_sessions":true}`, status: 400},
		{name: "malformed options rejected", body: `{} {}`, status: 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			admin := config.Admin{PathPrefix: "/admin"}
			switch tc.auth {
			case "basic":
				admin.Username, admin.Password = "admin", "management-password"
			case "proxy":
				admin.ProxyAuth = proxy.URL
			}
			rooms := &copyRoomRecorder{}
			srv := New(api.New(rooms, nil), &config.Room{}, &config.Server{Admin: admin, CORS: true}, http.NotFoundHandler())
			request := httptest.NewRequest(http.MethodPost, "http://rooms.test"+endpoint, strings.NewReader(tc.body))
			if tc.credential == "basic" {
				request.SetBasicAuth("admin", "management-password")
			} else if tc.credential != "" {
				request.Header.Set("Authorization", "Bearer "+tc.credential)
				request.Header.Set("X-Forwarded-Method", "GET")
				request.Header.Set("X-Forwarded-Uri", "/public")
			}
			contentType := tc.contentType
			if contentType == "" {
				contentType = "application/json"
			}
			request.Header.Set("Content-Type", contentType)
			if tc.origin != "" {
				request.Header.Set("Origin", tc.origin)
			}
			response := httptest.NewRecorder()
			srv.router.ServeHTTP(response, request)
			if response.Code != tc.status {
				t.Fatalf("status %d: %s; want %d", response.Code, response.Body, tc.status)
			}
			if tc.status == http.StatusCreated {
				if len(rooms.options) != 1 || rooms.options[0].InheritBrowserData != tc.inherit {
					t.Fatalf("incorrect inheritance request: %+v", rooms.options)
				}
			} else if len(rooms.options) != 0 {
				t.Fatal("rejected request reached copy implementation")
			}
		})
	}
}

func TestBrowserDataCopyAvailability(t *testing.T) {
	for _, authenticated := range []bool{false, true} {
		admin := config.Admin{PathPrefix: "/"}
		request := httptest.NewRequest(http.MethodGet, "/api/config/rooms", nil)
		if authenticated {
			admin.Username, admin.Password = "admin", "management-password"
			request.SetBasicAuth(admin.Username, admin.Password)
		}
		rooms := &copyRoomRecorder{}
		srv := New(api.New(rooms, nil), &config.Room{}, &config.Server{Admin: admin}, http.NotFoundHandler())
		response := httptest.NewRecorder()
		srv.router.ServeHTTP(response, request)
		var roomsConfig types.RoomsConfig
		if err := json.Unmarshal(response.Body.Bytes(), &roomsConfig); err != nil || roomsConfig.BrowserDataCopyEnabled != authenticated {
			t.Fatalf("expected browser data availability %v, got %s", authenticated, response.Body)
		}
	}
}
