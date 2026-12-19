package gateway

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"path"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/m1k1o/neko-rooms/internal/config"
	"github.com/m1k1o/neko-rooms/internal/types"
	"github.com/rs/zerolog/log"
)

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func readJSON(w http.ResponseWriter, r *http.Request, dst any) bool {
	media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "application/json" {
		http.Error(w, "expected application/json", 415)
		return false
	}
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	d.DisallowUnknownFields()
	if d.Decode(dst) != nil || d.Decode(new(any)) != io.EOF {
		http.Error(w, "invalid request", 400)
		return false
	}
	return true
}

func (g *Gateway) Mount(r chi.Router, static string) {
	g.id.Mount(r)
	r.Get("/user", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/user/", http.StatusFound) })
	r.Route("/user/", func(r chi.Router) {
		r.Get("/api", g.portal)
		r.Post("/api/rooms", g.create)
		assets := http.StripPrefix("/user", http.FileServer(http.Dir(static)))
		r.Get("/*", func(w http.ResponseWriter, r *http.Request) {
			if static == "" || strings.HasPrefix(r.URL.Path, "/user/api/") {
				http.NotFound(w, r)
				return
			}
			if _, ok := g.id.Require(w, r, r.URL.Path == "/user/"); !ok {
				return
			}
			assets.ServeHTTP(w, r)
		})
	})
}

func (g *Gateway) portal(w http.ResponseWriter, r *http.Request) {
	u, ok := g.id.Require(w, r, false)
	if !ok {
		return
	}
	rooms, err := g.rooms.List(r.Context(), nil)
	if err != nil {
		http.Error(w, "cannot list rooms", 500)
		return
	}
	visible := make([]types.RoomEntry, 0, len(rooms))
	for _, entry := range rooms {
		a, ok := g.lookup(entry.AccessID)
		if !ok || role(a, u) == "" {
			continue
		}
		entry.Labels = nil
		entry.Access = nil
		entry.CopySupported = false
		visible = append(visible, entry)
	}
	writeJSON(w, 200, map[string]any{"username": u.Username, "rooms": visible, "allow_create": g.allowed()})
}

func (g *Gateway) create(w http.ResponseWriter, r *http.Request) {
	u, ok := g.id.Require(w, r, false)
	if !ok {
		return
	}
	if !g.allowed() {
		http.Error(w, "room creation disabled", 403)
		return
	}
	// Do not deserialize RoomSettings here. Mounts, Docker options, credentials,
	// source rooms and access lists must never be supplied by a portal user.
	var input struct {
		Name string `json:"name"`
	}
	if !readJSON(w, r, &input) {
		return
	}
	if input.Name == "" || len(input.Name) > 63 || strings.ContainsAny(input.Name, "/\\") || path.Clean(input.Name) != input.Name || input.Name[0] == '.' {
		http.Error(w, "invalid room name", 400)
		return
	}
	ctx := r.Context()
	id, err := g.rooms.Create(ctx, types.RoomSettings{Name: input.Name, NekoImage: config.TrustedImage, ApiVersion: 3, MaxConnections: 10, Screen: "1280x720@30", VideoCodec: "VP8", AudioCodec: "OPUS", Resources: types.RoomResources{ShmSize: 2e9}, Access: &types.RoomAccess{Users: []string{u.Username}}})
	if err != nil {
		log.Warn().Err(err).Msg("portal create failed")
		http.Error(w, "cannot create room; check its name or available capacity", 409)
		return
	}
	if err = g.rooms.Start(ctx, id); err != nil {
		log.Warn().Err(err).Msg("portal start failed")
		http.Error(w, "room created but failed to start; contact the administrator", 500)
		return
	}
	entry, err := g.rooms.GetEntry(ctx, id)
	if err != nil {
		http.Error(w, "cannot read new room", 500)
		return
	}
	entry.CopySupported = false
	entry.Access = nil
	entry.Labels = nil
	writeJSON(w, 201, entry)
}

type options struct {
	AllowCreate *bool `json:"allow_create"`
}

func (g *Gateway) Options(w http.ResponseWriter, r *http.Request) {
	if !types.HasAdminAuth(r.Context()) {
		http.Error(w, "admin required", 403)
		return
	}
	if r.Method == http.MethodPut {
		var v options
		if !readJSON(w, r, &v) {
			return
		}
		if v.AllowCreate == nil {
			http.Error(w, "allow_create required", 400)
			return
		}
		if err := g.setAllowed(*v.AllowCreate); err != nil {
			http.Error(w, "cannot save creation policy", 500)
			return
		}
	}
	writeJSON(w, 200, map[string]bool{"allow_create": g.allowed()})
}

func (g *Gateway) managedRoom(w http.ResponseWriter, r *http.Request) *types.RoomEntry {
	if !types.HasAdminAuth(r.Context()) {
		http.Error(w, "admin required", 403)
		return nil
	}
	entry, err := g.rooms.GetEntry(r.Context(), chi.URLParam(r, "roomId"))
	if errors.Is(err, types.ErrRoomNotFound) {
		http.NotFound(w, r)
		return nil
	}
	if err != nil {
		http.Error(w, "cannot inspect room", 500)
		return nil
	}
	if entry.AccessID == "" || RoomFromLabels(entry.ContainerLabels, "").Audience == "" {
		http.Error(w, "recreate this room with the trusted Chromium image first", 409)
		return nil
	}
	return entry
}

func (g *Gateway) Removed(entry *types.RoomEntry) {
	if entry.AccessID == "" {
		return
	}
	g.Forget(RoomFromLabels(entry.ContainerLabels, "").Audience)
	if err := g.drop(entry.AccessID); err != nil {
		log.Error().Err(err).Msg("cannot prune deleted room access list")
	}
}

func (g *Gateway) Edit(w http.ResponseWriter, r *http.Request) {
	entry := g.managedRoom(w, r)
	if entry == nil {
		return
	}
	var a *types.RoomAccess
	if !readJSON(w, r, &a) {
		return
	}
	if a == nil || Validate(a) != nil {
		http.Error(w, "invalid access list", 400)
		return
	}
	if err := g.setAccess(entry.AccessID, *a); err != nil {
		http.Error(w, "cannot save access list", 500)
		return
	}
	updated, _ := g.lookup(entry.AccessID)
	writeJSON(w, 200, updated)
}

// Basic credentials are for management only. A deliberate admin action issues
// an opaque room-specific grant; never interpret a browser's cached Basic header
// on a shared room URL as an administrator login.
func (g *Gateway) Enter(w http.ResponseWriter, r *http.Request) {
	entry := g.managedRoom(w, r)
	if entry == nil {
		return
	}
	room := RoomFromLabels(entry.ContainerLabels, "")
	destination := "/room/" + entry.Name + "/"
	id := rand.Text()
	expires := time.Now().Add(8 * time.Hour)
	g.mu.Lock()
	g.operators[id] = operatorGrant{audience: room.Audience, expires: expires}
	g.mu.Unlock()
	http.SetCookie(w, &http.Cookie{Name: operatorCookie, Value: id, Path: destination, Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode, Expires: expires})
	http.Redirect(w, r, destination, http.StatusSeeOther)
}
