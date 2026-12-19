package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/m1k1o/neko-rooms/internal/config"
	"github.com/m1k1o/neko-rooms/internal/gateway"
	"github.com/m1k1o/neko-rooms/internal/room"
	"github.com/m1k1o/neko-rooms/internal/types"
)

func (manager *ApiManagerCtx) roomsList(w http.ResponseWriter, r *http.Request) {
	labelsMap := map[string]string{}
	for key, value := range r.URL.Query() {
		key = strings.ToLower(key)

		if !room.CheckLabelKey(key) {
			http.Error(w, "invalid label name, allowed characters: [a-z0-9.-]", 400)
			return
		}

		labelsMap[key] = value[0]
	}

	response, err := manager.rooms.List(r.Context(), labelsMap)
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	if manager.Gateway != nil {
		for i := range response {
			manager.Gateway.Describe(&response[i])
		}
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(response)
}

func (manager *ApiManagerCtx) roomCreate(w http.ResponseWriter, r *http.Request) {
	var start = true // default value
	if s := r.URL.Query().Get("start"); s != "" {
		var err error
		start, err = strconv.ParseBool(s)
		if err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
	}

	// Default values
	request := types.RoomSettings{
		MaxConnections: 10,
		Resources: types.RoomResources{
			ShmSize: 2 * 1e9,
		},
	}

	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		http.Error(w, err.Error(), 400)
		return
	}

	if err := gateway.Validate(request.Access); err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	ID, err := manager.rooms.Create(r.Context(), request)
	if err != nil {
		manager.logger.Error().Err(err).Msg("create: failed to create room")
		http.Error(w, err.Error(), 500)
		return
	}

	if start {
		if err := manager.rooms.Start(r.Context(), ID); err != nil {
			manager.logger.Error().Err(err).Msg("create: failed to start room")
			http.Error(w, err.Error(), 500)
			return
		}
	}

	response, err := manager.rooms.GetEntry(r.Context(), ID)
	if err != nil {
		manager.logger.Error().Err(err).Msg("create: failed to get room entry")
		http.Error(w, err.Error(), 500)
		return
	}
	if manager.Gateway != nil {
		manager.Gateway.Describe(response)
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(response)
}

func (manager *ApiManagerCtx) roomCopy(w http.ResponseWriter, r *http.Request) {
	contentType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || contentType != "application/json" {
		http.Error(w, "expected application/json", http.StatusUnsupportedMediaType)
		return
	}

	// Admin authentication may use browser credentials, even with CORS enabled.
	if origin := r.Header.Get("Origin"); origin != "" {
		u, err := url.Parse(origin)
		if err != nil || !strings.EqualFold(u.Host, r.Host) ||
			(u.Scheme != "https" && u.Scheme != "http") || r.Header.Get("Sec-Fetch-Site") == "cross-site" {
			http.Error(w, "room copies require a same-origin request", http.StatusForbidden)
			return
		}
	}

	var options *types.RoomCopyOptions
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&options); err != nil || options == nil || decoder.Decode(new(any)) != io.EOF {
		http.Error(w, "invalid room copy options", http.StatusBadRequest)
		return
	}
	if err := gateway.Validate(options.Access); err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	if options.InheritBrowserData && !types.HasAdminAuth(r.Context()) {
		http.Error(w, "inheriting browser data requires authenticated admin access", http.StatusForbidden)
		return
	}

	response, err := manager.rooms.Copy(r.Context(), chi.URLParam(r, "roomId"), *options)
	switch {
	case errors.Is(err, types.ErrRoomNotFound):
		http.Error(w, err.Error(), http.StatusNotFound)
	case errors.Is(err, types.ErrRoomCopyUnavailable):
		http.Error(w, err.Error(), http.StatusConflict)
	case err != nil:
		manager.logger.Error().Err(err).Msg("copy: failed to copy room")
		http.Error(w, "failed to copy room; check the server logs", http.StatusInternalServerError)
	default:
		if manager.Gateway != nil {
			manager.Gateway.Describe(response)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(response)
	}
}

func (manager *ApiManagerCtx) roomRecreate(w http.ResponseWriter, r *http.Request) {
	roomId := chi.URLParam(r, "roomId")

	var start bool
	if s := r.URL.Query().Get("start"); s != "" {
		var err error
		start, err = strconv.ParseBool(s)
		if err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
	} else {
		entry, err := manager.rooms.GetEntry(r.Context(), roomId)
		if err != nil {
			if errors.Is(err, types.ErrRoomNotFound) {
				http.Error(w, err.Error(), 404)
			} else {
				manager.logger.Error().Err(err).Msg("recreate: failed to get room entry")
				http.Error(w, err.Error(), 500)
			}
			return
		}

		start = entry.Running
	}

	settings, err := manager.rooms.GetSettings(r.Context(), roomId)
	if err != nil {
		if errors.Is(err, types.ErrRoomNotFound) {
			http.Error(w, err.Error(), 404)
		} else {
			manager.logger.Error().Err(err).Msg("recreate: failed to get room settings")
			http.Error(w, err.Error(), 500)
		}
		return
	}

	previous := *settings
	// optional settings payload
	if err := json.NewDecoder(r.Body).Decode(&settings); err != nil && !errors.Is(err, io.EOF) {
		http.Error(w, err.Error(), 400)
		return
	}

	if settings == nil {
		http.Error(w, "invalid room settings", 400)
		return
	}
	settings.AccessID = previous.AccessID
	if manager.Gateway != nil {
		if previous.AccessID == "" && settings.NekoImage == config.TrustedImage {
			settings.ApiVersion = 3
		}
		if err := gateway.Validate(settings.Access); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
	}
	if err := manager.rooms.ValidateRecreate(r.Context(), *settings); err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}

	if err := manager.rooms.Remove(r.Context(), roomId); err != nil {
		manager.logger.Error().Err(err).Msg("recreate: failed to remove room")
		http.Error(w, err.Error(), 500)
		return
	}

	ID, err := manager.rooms.Create(r.Context(), *settings)
	if err != nil {
		manager.logger.Error().Err(err).Msg("recreate: failed to create room")
		http.Error(w, err.Error(), 500)
		return
	}

	if start {
		if err := manager.rooms.Start(r.Context(), ID); err != nil {
			manager.logger.Error().Err(err).Msg("recreate: failed to start room")
			http.Error(w, err.Error(), 500)
			return
		}
	}

	response, err := manager.rooms.GetEntry(r.Context(), ID)
	if err != nil {
		manager.logger.Error().Err(err).Msg("recreate: failed to get room entry")
		http.Error(w, err.Error(), 500)
		return
	}
	if manager.Gateway != nil {
		manager.Gateway.Describe(response)
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(response)
}

func (manager *ApiManagerCtx) roomGetEntry(w http.ResponseWriter, r *http.Request) {
	roomId := chi.URLParam(r, "roomId")

	response, err := manager.rooms.GetEntry(r.Context(), roomId)
	if err != nil {
		if errors.Is(err, types.ErrRoomNotFound) {
			http.Error(w, err.Error(), 404)
		} else {
			http.Error(w, err.Error(), 500)
		}
		return
	}
	if manager.Gateway != nil {
		manager.Gateway.Describe(response)
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(response)
}

func (manager *ApiManagerCtx) roomGetEntryByName(w http.ResponseWriter, r *http.Request) {
	// roomId is actually room name here
	roomName := chi.URLParam(r, "roomId")

	response, err := manager.rooms.GetEntryByName(r.Context(), roomName)
	if err != nil {
		if errors.Is(err, types.ErrRoomNotFound) {
			http.Error(w, err.Error(), 404)
		} else {
			http.Error(w, err.Error(), 500)
		}
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(response)
}

func (manager *ApiManagerCtx) roomGetSettings(w http.ResponseWriter, r *http.Request) {
	roomId := chi.URLParam(r, "roomId")

	response, err := manager.rooms.GetSettings(r.Context(), roomId)
	if err != nil {
		if errors.Is(err, types.ErrRoomNotFound) {
			http.Error(w, err.Error(), 404)
		} else {
			http.Error(w, err.Error(), 500)
		}
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(response)
}

func (manager *ApiManagerCtx) roomGetStats(w http.ResponseWriter, r *http.Request) {
	roomId := chi.URLParam(r, "roomId")

	response, err := manager.rooms.GetStats(r.Context(), roomId)
	if err != nil {
		if errors.Is(err, types.ErrRoomNotFound) {
			http.Error(w, err.Error(), 404)
		} else {
			http.Error(w, err.Error(), 500)
		}
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(response)
}

func (manager *ApiManagerCtx) roomGenericAction(action func(ctx context.Context, id string) error) func(http.ResponseWriter, *http.Request) {
	return func(w http.ResponseWriter, r *http.Request) {
		roomId := chi.URLParam(r, "roomId")

		var deleted *types.RoomEntry
		if manager.Gateway != nil && r.Method == http.MethodDelete {
			var err error
			deleted, err = manager.rooms.GetEntry(r.Context(), roomId)
			if err != nil {
				http.NotFound(w, r)
				return
			}
		}
		err := action(r.Context(), roomId)
		if err != nil {
			if errors.Is(err, types.ErrRoomNotFound) {
				http.Error(w, err.Error(), 404)
			} else {
				http.Error(w, err.Error(), 500)
			}
			return
		}

		if deleted != nil {
			manager.Gateway.Removed(deleted)
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func (manager *ApiManagerCtx) dockerCompose(w http.ResponseWriter, r *http.Request) {
	response, err := manager.rooms.ExportAsDockerCompose(r.Context())
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}

	w.Header().Set("Content-Type", "text/yaml")
	w.Write(response)
}
