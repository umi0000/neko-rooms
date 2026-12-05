package api

import (
	"encoding/json"
	"net/http"

	"github.com/m1k1o/neko-rooms/internal/types"
)

func (manager *ApiManagerCtx) configRooms(w http.ResponseWriter, r *http.Request) {
	response := manager.rooms.Config()
	response.BrowserDataCopyEnabled = response.StorageEnabled && types.HasAdminAuth(r.Context())

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(response)
}
