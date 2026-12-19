package room

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	dockerContainer "github.com/docker/docker/api/types/container"

	"github.com/m1k1o/neko-rooms/internal/config"
	"github.com/m1k1o/neko-rooms/internal/types"
)

const (
	trustedImageLabel = "net.m1k1o.neko.trusted"
	accessIDLabel     = "m1k1o.neko_rooms.access_id"
	audienceLabel     = "m1k1o.neko_rooms.audience"
)

// Docker resolves bind sources on the host. A link in a writable profile must
// never redirect a later bind, policy read or copy into the manager's .auth data.
func (manager *RoomManagerCtx) checkStoragePath(relative string) error {
	if !filepath.IsLocal(relative) || relative == "." || withinPath(".auth", relative) {
		return fmt.Errorf("reserved room storage path")
	}
	current := manager.config.StorageInternal
	for component := range strings.SplitSeq(relative, "/") {
		current = filepath.Join(current, component)
		info, err := os.Lstat(current)
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("room storage paths cannot contain symbolic links")
		}
	}
	return nil
}

func (manager *RoomManagerCtx) checkBindSource(source string) error {
	relative, err := filepath.Rel(manager.config.StorageExternal, source)
	if err != nil || !filepath.IsLocal(relative) {
		if manager.config.TrustedPublicKey == "" && !withinPath(source, manager.config.StorageExternal) {
			return nil
		}
		return fmt.Errorf("cannot verify external mount outside room storage")
	}
	return manager.checkStoragePath(relative)
}

func envValue(env []string, key string) string {
	prefix := key + "="
	for _, entry := range env {
		if value, ok := strings.CutPrefix(entry, prefix); ok {
			return value
		}
	}
	return ""
}

func (manager *RoomManagerCtx) initAccess(settings types.RoomSettings, id string) error {
	if settings.AccessID == "" || settings.Access != nil {
		var access types.RoomAccess
		if settings.Access != nil {
			access = *settings.Access
		}
		if manager.config.InitAccess == nil {
			return fmt.Errorf("trusted room access store unavailable")
		}
		if err := manager.config.InitAccess(id, access); err != nil {
			return err
		}
	}
	return nil
}

// Check the image itself, not container labels, which can be overridden at creation.
// Use the inspected ID so a concurrent tag update cannot swap the verified image.
func (manager *RoomManagerCtx) trustedImageID(ctx context.Context, reference string) (string, error) {
	image, err := manager.client.ImageInspect(ctx, reference)
	if err != nil {
		return "", err
	}
	if image.ID == "" || image.Config == nil || image.Config.Labels[trustedImageLabel] != "1" ||
		(reference != config.TrustedImage && reference != image.ID) {
		return "", fmt.Errorf("rebuild %s with trusted authentication before creating or recreating rooms", config.TrustedImage)
	}
	if version := image.Config.Labels["net.m1k1o.neko.api-version"]; version != "" && version != "3" {
		return "", fmt.Errorf("trusted rooms require API v3")
	}
	return image.ID, nil
}

func (manager *RoomManagerCtx) validateStart(ctx context.Context, container *dockerContainer.InspectResponse) error {
	labels := container.Config.Labels
	env := container.Config.Env
	if manager.config.TrustedPublicKey == "" {
		if labels[accessIDLabel] != "" || envValue(env, "NEKO_MEMBER_PROVIDER") == "trusted" {
			return fmt.Errorf("enable OIDC to start a trusted room")
		}
		return nil
	}
	if labels["m1k1o.neko_rooms.neko_image"] != config.TrustedImage || labels["m1k1o.neko_rooms.api_version"] != "3" ||
		labels[accessIDLabel] == "" || labels[audienceLabel] == "" ||
		envValue(env, "NEKO_MEMBER_PROVIDER") != "trusted" || envValue(env, "NEKO_LEGACY") != "false" ||
		envValue(env, "NEKO_SESSION_COOKIE_ENABLED") != "false" || envValue(env, "NEKO_SESSION_API_TOKEN") == "" ||
		envValue(env, "NEKO_MEMBER_TRUSTED_PUBLIC_KEY") != manager.config.TrustedPublicKey ||
		envValue(env, "NEKO_MEMBER_TRUSTED_AUDIENCE") != labels[audienceLabel] {
		return fmt.Errorf("room is incompatible with OIDC; recreate it using %s and assign access", config.TrustedImage)
	}
	for _, mount := range container.Mounts {
		if mount.Type == "bind" {
			if err := manager.checkBindSource(mount.Source); err != nil {
				return err
			}
		}
	}
	_, err := manager.trustedImageID(ctx, container.Image)
	return err
}
