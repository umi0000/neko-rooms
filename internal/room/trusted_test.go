package room

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/m1k1o/neko-rooms/internal/config"
	"github.com/m1k1o/neko-rooms/internal/types"
)

func TestTrustedCreationAndRecreation(t *testing.T) {
	ctx := context.Background()
	manager, engine := newCopyTestEngine(t, "exited", false)
	manager.config.TrustedPublicKey = "public-key"
	manager.config.StatsToken = func(audience string) string { return "secret-" + audience }
	manager.config.NekoImages = []string{config.TrustedImage, copyImageTag}
	engine.trustedImage = true
	var ids []string
	var grants []types.RoomAccess
	manager.config.InitAccess = func(id string, access types.RoomAccess) error {
		ids = append(ids, id)
		grants = append(grants, access)
		return nil
	}
	settings := types.RoomSettings{
		Name: "test-room", NekoImage: config.TrustedImage, MaxConnections: 2,
		UserPass: "password", AdminPass: "password",
		Envs: map[string]string{"NEKO_MEMBER_PROVIDER": "multiuser", "NEKO_LEGACY": "true", "NEKO_SESSION_API_TOKEN": "override",
			"NEKO_PASSWORD_ADMIN": "password", "NEKO_MEMBER_PROVIDER=trusted": "override", "LD_PRELOAD": "override", "TZ": "Etc/UTC"},
	}
	id, err := manager.Create(ctx, settings)
	if err != nil {
		t.Fatal(err)
	}
	env := engine.target.Env
	audience := engine.target.Labels[audienceLabel]
	token := envValue(env, "NEKO_SESSION_API_TOKEN")
	digest := sha256.Sum256([]byte(manager.config.StatsToken(audience)))
	if token != base64.RawURLEncoding.EncodeToString(digest[:]) {
		t.Fatal("container should only receive a per-room statistics verifier")
	}
	if engine.target.Image != copyImageID || audience == "" || token == "" || audience == token ||
		len(ids) != 1 || ids[0] == "" || engine.target.Labels[accessIDLabel] != ids[0] || !reflect.DeepEqual(grants[0], types.RoomAccess{}) {
		t.Fatal("missing independent identity, empty ACL or immutable image")
	}
	for _, required := range []string{"NEKO_MEMBER_PROVIDER=trusted", "NEKO_MEMBER_TRUSTED_PUBLIC_KEY=public-key", "NEKO_MEMBER_TRUSTED_AUDIENCE=" + audience,
		"NEKO_LEGACY=false", "NEKO_SESSION_COOKIE_ENABLED=false", "TZ=Etc/UTC"} {
		if !slices.Contains(env, required) {
			t.Fatalf("missing %s", required)
		}
	}
	for _, value := range env {
		if strings.Contains(value, "password") || strings.Contains(value, "override") || value == "NEKO_LEGACY=true" || value == "NEKO_MEMBER_PROVIDER=multiuser" {
			t.Fatalf("unsafe environment: %s", value)
		}
	}
	original, err := manager.GetSettings(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(original)
	if err != nil || original.AccessID != ids[0] || strings.Contains(string(encoded), ids[0]) || strings.Contains(string(encoded), token) {
		t.Fatalf("failed to preserve internal ACL or hide credentials: %s, %v", encoded, err)
	}
	if _, err := manager.Create(ctx, *original); err != nil {
		t.Fatal(err)
	}
	if len(ids) != 1 || engine.target.Labels[accessIDLabel] != ids[0] || engine.target.Labels[audienceLabel] == audience || envValue(engine.target.Env, "NEKO_SESSION_API_TOKEN") == token {
		t.Fatal("recreate should preserve only ACL identity")
	}
	original.Access = &types.RoomAccess{Admins: []string{"/admins"}}
	if _, err := manager.Create(ctx, *original); err != nil {
		t.Fatal(err)
	}
	if len(ids) != 2 || ids[1] != ids[0] || !reflect.DeepEqual(grants[1], *original.Access) {
		t.Fatal("explicit ACL replacement ignored")
	}
	manager.config.TrustedPublicKey = ""
	if err := manager.ValidateRecreate(ctx, *original); err == nil {
		t.Fatal("downgrade to password authentication allowed")
	}
}

func TestTrustedCopyAndImageChecks(t *testing.T) {
	ctx := context.Background()
	manager, engine := newCopyTestEngine(t, "exited", false)
	manager.config.TrustedPublicKey = "public-key"
	manager.config.StatsToken = func(audience string) string { return "secret-" + audience }
	manager.config.NekoImages = []string{config.TrustedImage, copyImageTag}
	if err := manager.Start(ctx, copySourceID); err == nil {
		t.Fatal("legacy start allowed")
	}
	if err := manager.ValidateRecreate(ctx, types.RoomSettings{NekoImage: config.TrustedImage}); err == nil {
		t.Fatal("unpatched tag accepted")
	}
	engine.source.Config.Labels["m1k1o.neko_rooms.neko_image"] = config.TrustedImage
	engine.source.Config.Labels[trustedImageLabel] = "1"
	engine.source.Config.Labels[accessIDLabel] = "source-acl"
	engine.source.Config.Labels[audienceLabel] = "source-audience"
	engine.source.Config.Env = []string{"NEKO_MEMBER_PROVIDER=trusted", "NEKO_MEMBER_TRUSTED_PUBLIC_KEY=public-key", "NEKO_MEMBER_TRUSTED_AUDIENCE=source-audience",
		"NEKO_SESSION_API_TOKEN=source-token", "NEKO_SESSION_COOKIE_ENABLED=false", "NEKO_LEGACY=false"}
	engine.source.Mounts = engine.source.Mounts[:1]
	options := types.RoomCopyOptions{Name: "renamed", Access: &types.RoomAccess{Users: []string{"alex"}}}
	if _, err := manager.Copy(ctx, copySourceID, options); !errors.Is(err, types.ErrRoomCopyUnavailable) {
		t.Fatalf("container label accepted instead of verifying pinned image: %v", err)
	}
	engine.trustedImage = true
	var copiedID string
	var copiedAccess types.RoomAccess
	manager.config.InitAccess = func(id string, access types.RoomAccess) error {
		copiedID, copiedAccess = id, access
		return nil
	}
	entry, err := manager.Copy(ctx, copySourceID, options)
	if err != nil {
		t.Fatal(err)
	}
	if entry.Name != options.Name || copiedID == "" || entry.AccessID != copiedID || copiedID == "source-acl" || !reflect.DeepEqual(copiedAccess, *options.Access) ||
		entry.ContainerLabels[audienceLabel] == "source-audience" || envValue(engine.target.Env, "NEKO_SESSION_API_TOKEN") == "source-token" {
		t.Fatal("copy reused source identity or ignored copy options")
	}
	export, err := manager.ExportAsDockerCompose(ctx)
	if err != nil || strings.Contains(string(export), "source-token") {
		t.Fatalf("unsafe export: %v", err)
	}
}

func TestLegacyCopyUsesVerifiedReplacement(t *testing.T) {
	manager, engine := newCopyTestEngine(t, "running", false)
	engine.source.Image = "sha256:legacy-source-image"
	manager.config.TrustedPublicKey = "public-key"
	manager.config.StatsToken = func(audience string) string { return "secret-" + audience }
	manager.config.InitAccess = func(string, types.RoomAccess) error { return nil }
	manager.config.NekoImages = []string{config.TrustedImage}
	engine.trustedImage = true
	ctx := context.Background()
	if _, err := manager.Copy(ctx, copySourceID, types.RoomCopyOptions{InheritBrowserData: true}); !errors.Is(err, types.ErrRoomCopyUnavailable) || len(engine.events) != 0 {
		t.Fatalf("running legacy room must not be stopped or restarted: %v", err)
	}
	entry, err := manager.Copy(ctx, copySourceID, types.RoomCopyOptions{Name: "upgraded"})
	if err != nil {
		t.Fatal(err)
	}
	if entry.NekoImage != config.TrustedImage || engine.target.Image != copyImageID || entry.AccessID == "" ||
		envValue(engine.target.Env, "NEKO_MEMBER_PROVIDER") != "trusted" ||
		envValue(engine.target.Env, "NEKO_MEMBER_MULTIUSER_USER_PASSWORD") != "" {
		t.Fatal("legacy settings were not migrated to an independent trusted room")
	}
}

func TestCopyNameConflicts(t *testing.T) {
	manager, engine := newCopyTestEngine(t, "running", true)
	policy := filepath.Join(manager.config.StorageInternal, "templates", "taken-chromium-policy.json")
	if err := os.WriteFile(policy, []byte("existing"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"../escape", "source", "taken"} {
		_, err := manager.Copy(context.Background(), copySourceID, types.RoomCopyOptions{Name: name, InheritBrowserData: true})
		if !errors.Is(err, types.ErrRoomCopyUnavailable) {
			t.Fatalf("copy to %q: %v", name, err)
		}
	}
	assertFile(t, policy, "existing")
	assertFile(t, engine.policySource, copyPolicy)
	if len(engine.events) != 0 {
		t.Fatalf("source disrupted: %v", engine.events)
	}
}

func TestStorageSecretsIsolated(t *testing.T) {
	manager, _ := newCopyTestEngine(t, "exited", false)
	manager.config.TrustedPublicKey = "public-key"
	storage := manager.config.StorageInternal
	if err := os.Symlink("../.auth", filepath.Join(storage, "templates", "link")); err != nil {
		t.Fatal(err)
	}
	for _, source := range []string{storage, filepath.Dir(storage), filepath.Join(storage, ".auth", "key"), filepath.Join(storage, "templates", "link", "key")} {
		if err := manager.checkBindSource(source); err == nil {
			t.Fatalf("allowed sensitive mount %q", source)
		}
	}
}
