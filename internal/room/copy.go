package room

import (
	"archive/tar"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/containerd/errdefs"
	dockerContainer "github.com/docker/docker/api/types/container"
	dockerMount "github.com/docker/docker/api/types/mount"
	dockerNames "github.com/docker/docker/daemon/names"

	"github.com/m1k1o/neko-rooms/internal/config"
	"github.com/m1k1o/neko-rooms/internal/types"
	"github.com/m1k1o/neko-rooms/internal/utils"
)

const (
	chromiumImage    = "ghcr.io/m1k1o/neko/chromium"
	chromiumProfile  = "/home/neko/.config/chromium"
	chromiumPolicies = "/etc/chromium/policies"
	privateProfile   = "/profile"
)

func (manager *RoomManagerCtx) copySupported(image string) bool {
	repository, _, _ := strings.Cut(image, "@")
	repository, _, _ = strings.Cut(repository, ":")
	if image != config.TrustedImage && repository != chromiumImage {
		return false
	}
	if manager.config.TrustedPublicKey != "" {
		// Legacy Chromium can supply a profile, never the executable image.
		image = config.TrustedImage
	}
	return slices.Contains(manager.config.NekoImages, image)
}

func copyUnavailable(reason string) error {
	return fmt.Errorf("%w: %s", types.ErrRoomCopyUnavailable, reason)
}

func withinPath(root, name string) bool {
	return name == root || strings.HasPrefix(name, strings.TrimSuffix(root, "/")+"/")
}

func pathsOverlap(a, b string) bool {
	return withinPath(a, b) || withinPath(b, a)
}

func roomPolicyPath(name string, policy *types.BrowserPolicy) string {
	return fmt.Sprintf("/%s-%s-policy.json", name, policy.Type)
}

func (manager *RoomManagerCtx) Copy(ctx context.Context, id string, options types.RoomCopyOptions) (_ *types.RoomEntry, retErr error) {
	if len(id) < 12 {
		return nil, types.ErrRoomNotFound
	}
	if options.InheritBrowserData && !manager.config.StorageEnabled {
		return nil, copyUnavailable("browser data inheritance requires room storage")
	}
	name := options.Name
	if name == "" {
		name = "copy-" + strings.ToLower(rand.Text())
	}
	if !dockerNames.RestrictedNamePattern.MatchString(name) {
		return nil, copyUnavailable("invalid room name")
	}

	// Serialize name checks, file staging and cleanup with all other room creations.
	manager.createMu.Lock()
	defer manager.createMu.Unlock()

	source, err := manager.inspectContainer(ctx, id)
	if err != nil {
		return nil, err
	}
	migrate := manager.config.TrustedPublicKey != "" && source.Config.Labels[accessIDLabel] == "" &&
		envValue(source.Config.Env, "NEKO_MEMBER_PROVIDER") != "trusted"
	if !migrate {
		if err := manager.validateStart(ctx, source); err != nil {
			return nil, copyUnavailable(err.Error())
		}
	}
	if err := manager.checkCopyDestination(ctx, name, source.Config.Labels); err != nil {
		return nil, err
	}
	settings, err := manager.settingsFromContainer(source)
	if err != nil {
		return nil, err
	}
	if !manager.copySupported(settings.NekoImage) {
		return nil, copyUnavailable("copying requires a supported Chromium image")
	}

	image := source.Image
	if migrate {
		settings.NekoImage, settings.ApiVersion = config.TrustedImage, 3
		image, err = manager.prepareImage(ctx, settings, "")
		if err != nil {
			return nil, copyUnavailable(err.Error())
		}
	}
	storage := manager.config.StorageInternal
	policySnapshot, err := copyPolicyMounts(settings, storage)
	if err != nil {
		return nil, err
	}
	profileSource, profileSupported := manager.profileMount(source, settings.Name)
	if options.InheritBrowserData && !profileSupported {
		return nil, copyUnavailable("the Chromium profile must be in the container or mounted directly from private room storage")
	}
	settings.Name = name
	settings.AccessID, settings.Access = "", options.Access
	settings.Hostname = ""
	if manager.config.TrustedPublicKey == "" {
		settings.UserPass, settings.AdminPass = rand.Text(), rand.Text()
	}
	// Do not carry launch overrides, additional credentials, or arbitrary data mounts across rooms.
	settings.Envs = nil

	var targetRoot string
	if options.InheritBrowserData || (profileSupported && profileSource != "") {
		roomsRoot := filepath.Join(storage, privateStoragePath)
		if err := os.MkdirAll(roomsRoot, 0755); err != nil {
			return nil, err
		}
		targetRoot = filepath.Join(roomsRoot, settings.Name)
		if err := os.Mkdir(targetRoot, 0700); err != nil {
			return nil, err
		}
		settings.Mounts = append(settings.Mounts, types.RoomMount{
			Type: types.MountPrivate, HostPath: privateProfile, ContainerPath: chromiumProfile,
		})
	}

	var targetID, policyFile string
	defer func() {
		if retErr == nil {
			return
		}
		// Unmount before removing staged data. If cleanup fails, leave it attached to the target.
		if targetID != "" {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
			defer cancel()
			err := manager.client.ContainerRemove(cleanup, targetID, dockerContainer.RemoveOptions{RemoveVolumes: true, Force: true})
			if err != nil && !errdefs.IsNotFound(err) {
				retErr = errors.Join(retErr, fmt.Errorf("remove incomplete target: %w", err))
				return
			}
		}
		if targetRoot != "" {
			retErr = errors.Join(retErr, os.RemoveAll(targetRoot))
		}
		if policyFile != "" {
			if err := os.Remove(policyFile); err != nil && !os.IsNotExist(err) {
				retErr = errors.Join(retErr, err)
			}
		}
	}()

	if policySnapshot != nil {
		filename := filepath.Join(storage, templateStoragePath, roomPolicyPath(name, settings.BrowserPolicy))
		file, err := os.OpenFile(filename, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644)
		if err != nil {
			return nil, err
		}
		policyFile = filename
		_, err = file.Write(policySnapshot)
		if err := errors.Join(err, file.Close()); err != nil {
			return nil, err
		}
	}

	if options.InheritBrowserData {
		profile := filepath.Join(targetRoot, privateProfile)
		if err := manager.snapshotChromium(ctx, source.ID, profileSource, profile); err != nil {
			return nil, err
		}
		if err := utils.ChownR(profile, privateStorageUid, privateStorageGid); err != nil {
			return nil, err
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// Finish or clean up the new room even if the client disconnects during creation.
	finish, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	targetID, err = manager.create(finish, *settings, image, policySnapshot != nil)
	if err != nil {
		return nil, err
	}
	if err := manager.Start(finish, targetID); err != nil {
		return nil, err
	}
	return manager.GetEntry(finish, targetID)
}

func (manager *RoomManagerCtx) checkCopyDestination(ctx context.Context, name string, sourceLabels map[string]string) error {
	if _, err := manager.client.ContainerInspect(ctx, manager.config.InstanceName+"-"+name); err == nil {
		return copyUnavailable("room name already in use")
	} else if !errdefs.IsNotFound(err) {
		return err
	}
	if !manager.config.StorageEnabled {
		return nil
	}
	files := []string{filepath.Join(privateStoragePath, name)}
	if sourceLabels["m1k1o.neko_rooms.browser_policy"] == "true" {
		policy := &types.BrowserPolicy{Type: types.BrowserPolicyType(sourceLabels["m1k1o.neko_rooms.browser_policy.type"])}
		if policy.Type != types.ChromiumBrowserPolicy {
			return copyUnavailable("unsupported policy type")
		}
		files = append(files, filepath.Join(templateStoragePath, roomPolicyPath(name, policy)))
	}
	for _, file := range files {
		if err := manager.checkStoragePath(file); err != nil {
			return err
		}
		if _, err := os.Lstat(filepath.Join(manager.config.StorageInternal, file)); err == nil {
			return copyUnavailable("room storage already exists")
		} else if !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}

// Only policy mounts are shared; the generated per-room policy is copied byte for byte.
func copyPolicyMounts(settings *types.RoomSettings, storage string) ([]byte, error) {
	var snapshot []byte
	mounts := settings.Mounts[:0]
	for _, mount := range settings.Mounts {
		destination := path.Clean(mount.ContainerPath)
		if !pathsOverlap(chromiumPolicies, destination) {
			continue
		}
		if !withinPath(chromiumPolicies, destination) || (mount.Type != types.MountTemplate && mount.Type != types.MountProtected) {
			return nil, copyUnavailable("Chromium policies must use a read-only policy mount")
		}
		if settings.BrowserPolicy != nil && destination == path.Clean(settings.BrowserPolicy.Path) {
			if mount.Type != types.MountTemplate {
				return nil, copyUnavailable("the generated Chromium policy is not mounted from template storage")
			}
			var err error
			snapshot, err = os.ReadFile(filepath.Join(storage, templateStoragePath, mount.HostPath))
			if err != nil {
				return nil, fmt.Errorf("read source browser policy: %w", err)
			}
			continue
		}
		mounts = append(mounts, mount)
	}
	if settings.BrowserPolicy != nil && snapshot == nil {
		return nil, copyUnavailable("the generated Chromium policy mount is missing")
	}
	settings.Mounts = mounts
	return snapshot, nil
}

func (manager *RoomManagerCtx) profileMount(source *dockerContainer.InspectResponse, name string) (string, bool) {
	root := path.Join(manager.config.StorageExternal, privateStoragePath, name)
	var profileSource string
	for _, mount := range source.Mounts {
		destination := path.Clean(mount.Destination)
		if !pathsOverlap(chromiumProfile, destination) {
			continue
		}
		if !manager.config.StorageEnabled || destination != chromiumProfile || mount.Type != dockerMount.TypeBind ||
			!mount.RW || !withinPath(root, path.Clean(mount.Source)) || profileSource != "" {
			return "", false
		}
		profileSource = path.Clean(mount.Source)
	}
	return profileSource, true
}

func (manager *RoomManagerCtx) snapshotChromium(ctx context.Context, sourceID, profileSource, dest string) (retErr error) {
	// Do not allow a room lifecycle action to restart or remove the source during the snapshot.
	manager.lifecycleMu.Lock()
	defer manager.lifecycleMu.Unlock()
	source, err := manager.inspectContainer(ctx, sourceID)
	if err != nil {
		return err
	}
	if source.State.Paused || (source.State.Status != "running" && source.State.Status != "exited" && source.State.Status != "created") {
		return copyUnavailable("resume or stop the source room before inheriting browser data")
	}
	if profileSource != "" {
		if err := manager.checkBindSource(profileSource); err != nil {
			return err
		}
		containers, err := manager.listContainers(ctx, nil)
		if err != nil {
			return err
		}
		for _, container := range containers {
			if container.ID == sourceID {
				continue
			}
			for _, mount := range container.Mounts {
				if mount.RW && pathsOverlap(profileSource, path.Clean(mount.Source)) {
					return copyUnavailable("another room has writable access to the source profile")
				}
			}
		}
	}
	if source.State.Running {
		if manager.config.TrustedPublicKey != "" && source.Config.Labels[accessIDLabel] == "" {
			return copyUnavailable("stop the legacy room before copying its profile; OIDC cannot restart password rooms")
		}
		// Docker may complete a stop even if the client disconnects. Let it finish,
		// and restart the same source container regardless of the copy result.
		defer func() {
			restore, cancel := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
			defer cancel()
			if err := manager.client.ContainerStart(restore, sourceID, dockerContainer.StartOptions{}); err != nil {
				retErr = errors.Join(retErr, fmt.Errorf("restart source room: %w", err))
			}
		}()
		if err := manager.client.ContainerStop(context.WithoutCancel(ctx), sourceID, dockerContainer.StopOptions{
			Signal: "SIGTERM", Timeout: &manager.config.StopTimeoutSec,
		}); err != nil {
			return fmt.Errorf("stop source room: %w", err)
		}
		source, err = manager.inspectContainer(ctx, sourceID)
		if err != nil {
			return err
		}
	}
	if source.State.Running || source.State.ExitCode != 0 || source.State.OOMKilled {
		return copyUnavailable("the source did not shut down cleanly; start it and let Chromium shut down normally before retrying")
	}
	contents, stat, err := manager.client.CopyFromContainer(ctx, sourceID, chromiumProfile)
	if errdefs.IsNotFound(err) {
		return copyUnavailable("the source does not have a Chromium profile at the standard path")
	}
	if err != nil {
		return err
	}
	defer contents.Close()
	if !stat.Mode.IsDir() {
		return copyUnavailable("the source Chromium profile is not a directory")
	}
	if err := unpackChromiumProfile(contents, dest); err != nil {
		return fmt.Errorf("unpack browser profile: %w", err)
	}
	return nil
}

// The daemon reads the stopped container including its mounts. Copy only ordinary
// profile data, never follow links or restore locks tied to the source process.
func unpackChromiumProfile(contents io.Reader, dest string) error {
	reader := tar.NewReader(contents)
	root := path.Base(chromiumProfile)
	header, err := reader.Next()
	if err != nil {
		return err
	}
	if strings.TrimSuffix(header.Name, "/") != root || header.Typeflag != tar.TypeDir {
		return fmt.Errorf("invalid profile archive root")
	}
	if err := os.Mkdir(dest, 0700); err != nil {
		return err
	}
	for {
		header, err := reader.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		name := strings.TrimSuffix(header.Name, "/")
		relative, ok := strings.CutPrefix(name, root+"/")
		if !ok || !filepath.IsLocal(relative) || relative == "." || path.Clean(relative) != relative {
			return fmt.Errorf("invalid profile archive path")
		}
		switch relative {
		case "SingletonLock", "SingletonCookie", "SingletonSocket", "DevToolsActivePort":
			continue
		}
		target := filepath.Join(dest, relative)
		switch header.Typeflag {
		case tar.TypeDir:
			if err := os.Mkdir(target, 0700); err != nil {
				return err
			}
		case tar.TypeReg:
			file, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600|os.FileMode(header.Mode)&0100)
			if err != nil {
				return err
			}
			_, writeErr := io.Copy(file, reader)
			if err := errors.Join(writeErr, file.Close()); err != nil {
				return err
			}
		case tar.TypeSymlink:
			// Symlinks can point outside the profile or back to the source container.
		default:
			return fmt.Errorf("unsupported entry type in profile archive")
		}
	}
}
