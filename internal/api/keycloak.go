package api

import (
	"encoding/json"
	"net/http"

	"github.com/m1k1o/neko-rooms/internal/types"
)

func (manager *ApiManagerCtx) keycloakUsers(w http.ResponseWriter, r *http.Request) {
	if !types.HasAdminAuth(r.Context()) {
		http.Error(w, "admin required", http.StatusForbidden)
		return
	}
	if manager.Gateway != nil {
		users := manager.Gateway.ActiveUsers()
		out := make([]map[string]string, 0, len(users))
		for _, u := range users {
			out = append(out, map[string]string{"username": u.Username, "display_name": u.Username})
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(out)
		return
	}
	if manager.keycloak == nil {
		http.Error(w, "Keycloak user listing unavailable; configure a confidential client with realm-management query-users/view-users roles", http.StatusServiceUnavailable)
		return
	}
	users, err := manager.keycloak.Users(r.Context())
	if err != nil {
		http.Error(w, "Keycloak user listing unavailable; configure a confidential client with realm-management query-users/view-users roles", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(users)
}
