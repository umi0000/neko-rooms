package room

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/mount"
	"github.com/docker/docker/client"

	"github.com/m1k1o/neko-rooms/internal/config"
	"github.com/m1k1o/neko-rooms/internal/types"
)

const (
	copySourceID  = "aaaaaaaaaaaa11111111"
	copyTargetID  = "bbbbbbbbbbbb22222222"
	copyImageID   = "sha256:actual-source-image-id"
	copyImageTag  = chromiumImage + ":latest"
	copyPolicy    = `{"DefaultCookiesSetting":1,"CustomPolicy":"keep exact settings"}`
	copyCookie    = "synthetic browser cookie database"
	copySourceURL = "http://rooms.test/source/"
)

func TestCopyChromiumRoom(t *testing.T) {
	for _, tc := range []struct {
		name                 string
		inherit, privateBind bool
		state                container.ContainerState
		wantEvents           []string
	}{
		{"settings only", false, false, "running", []string{"create target", "start target"}},
		{"running private profile", true, true, "running", []string{"stop source", "archive", "start source", "create target", "start target"}},
		{"stopped container layer", true, false, "exited", []string{"archive", "create target", "start target"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.inherit && os.Geteuid() != 0 && (os.Geteuid() != privateStorageUid || os.Getegid() != privateStorageGid) {
				t.Skip("profile ownership test needs root or the image user and group")
			}
			manager, engine := newCopyTestEngine(t, tc.state, tc.privateBind)
			entry, err := manager.Copy(context.Background(), copySourceID[:12], types.RoomCopyOptions{InheritBrowserData: tc.inherit})
			if err != nil {
				t.Fatal(err)
			}
			engine.mu.Lock()
			defer engine.mu.Unlock()
			if !reflect.DeepEqual(engine.events, tc.wantEvents) || engine.source.State.Status != tc.state {
				t.Fatalf("got events %v and source state %s", engine.events, engine.source.State.Status)
			}
			if entry.Name == "source" || entry.URL == copySourceURL || !entry.Running || entry.ID == copySourceID[:12] {
				t.Fatalf("not an independent running room: %+v", entry)
			}
			if engine.target.Image != copyImageID || !slices.Contains(engine.target.Env, "NEKO_DESKTOP_SCREEN=1920x1080@30") ||
				!slices.Contains(engine.target.Env, "NEKO_CAPTURE_VIDEO_CODEC=h264") || !slices.Contains(engine.target.Env, "NEKO_CAPTURE_AUDIO_CODEC=pcmu") {
				t.Fatalf("image, screen or codecs not preserved: %+v", engine.target)
			}
			var settings types.RoomSettings
			if err := settings.FromEnv(3, engine.target.Env); err != nil {
				t.Fatal(err)
			}
			if settings.AdminPass == "" || settings.UserPass == "" || settings.AdminPass == settings.UserPass ||
				settings.AdminPass == "old-admin" || settings.UserPass == "old-user" {
				t.Fatal("target credentials were not replaced")
			}
			if _, ok := settings.Envs["CUSTOM_SECRET"]; ok {
				t.Fatal("custom environment was inherited")
			}
			if !slices.Contains(engine.target.Env, "NEKO_WEBRTC_EPR=59002-59003") {
				t.Fatal("target did not get an independent port range")
			}
			for _, m := range engine.target.HostConfig.Mounts {
				switch m.Target {
				case chromiumProfile:
					if !tc.inherit || m.ReadOnly || m.Source == engine.profileSource {
						t.Fatalf("unsafe target profile mount: %+v", m)
					}
					database := filepath.Join(m.Source, "Default", "Cookies")
					assertFile(t, database, copyCookie)
					if err := os.WriteFile(database, []byte("new room only"), 0600); err != nil {
						t.Fatal(err)
					}
					if tc.privateBind {
						assertFile(t, filepath.Join(engine.profileSource, "Default", "Cookies"), copyCookie)
					}
				case chromiumPolicies + "/managed/policies.json":
					if !m.ReadOnly || m.Source == engine.policySource {
						t.Fatalf("policy not independently copied: %+v", m)
					}
					assertFile(t, m.Source, copyPolicy)
				default:
					t.Fatalf("unrelated mount inherited: %+v", m)
				}
			}
			wantMounts := 1
			if tc.inherit {
				wantMounts++
			}
			if len(engine.target.HostConfig.Mounts) != wantMounts {
				t.Fatalf("expected %d mounts, got %+v", wantMounts, engine.target.HostConfig.Mounts)
			}
		})
	}
}

func TestCopyChromiumRoomRejectedOrFailed(t *testing.T) {
	for _, tc := range []struct {
		name       string
		configure  func(*RoomManagerCtx, *copyTestEngine)
		wantEvents []string
		conflict   bool
	}{
		{"storage disabled", func(m *RoomManagerCtx, _ *copyTestEngine) { m.config.StorageEnabled = false }, nil, true},
		{"paused", func(_ *RoomManagerCtx, e *copyTestEngine) { e.source.State.Paused = true }, nil, true},
		{"external mount", func(_ *RoomManagerCtx, e *copyTestEngine) { e.source.Mounts[1].Source = "/shared/chromium" }, nil, true},
		{"shared writer", func(_ *RoomManagerCtx, e *copyTestEngine) { e.sharedWriter = true }, nil, true},
		{"forced stop", func(_ *RoomManagerCtx, e *copyTestEngine) { e.exitCode = 137 }, []string{"stop source", "start source"}, true},
		{"broken archive", func(_ *RoomManagerCtx, e *copyTestEngine) { e.archive = []byte("not a tar archive") }, []string{"stop source", "archive", "start source"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			manager, engine := newCopyTestEngine(t, "running", true)
			tc.configure(manager, engine)
			_, err := manager.Copy(context.Background(), copySourceID[:12], types.RoomCopyOptions{InheritBrowserData: true})
			if err == nil || errors.Is(err, types.ErrRoomCopyUnavailable) != tc.conflict {
				t.Fatalf("unexpected result: %v", err)
			}
			engine.mu.Lock()
			defer engine.mu.Unlock()
			if !reflect.DeepEqual(engine.events, tc.wantEvents) || !engine.source.State.Running {
				t.Fatalf("got events %v and source state %s", engine.events, engine.source.State.Status)
			}
			entries, err := os.ReadDir(filepath.Join(manager.config.StorageInternal, privateStoragePath))
			if err != nil || len(entries) != 1 || entries[0].Name() != "source" {
				t.Fatalf("staged profile left behind: %v, %v", entries, err)
			}
		})
	}
}

func TestUnpackChromiumProfile(t *testing.T) {
	archive := testProfileArchive(t, &tar.Header{Name: "chromium/../../escape", Typeflag: tar.TypeReg})
	folder := t.TempDir()
	if err := unpackChromiumProfile(bytes.NewReader(archive), filepath.Join(folder, "profile")); err == nil {
		t.Fatal("accepted an archive path outside the profile")
	}
	if _, err := os.Stat(filepath.Join(folder, "escape")); !os.IsNotExist(err) {
		t.Fatal("archive wrote outside the destination")
	}
	dest := filepath.Join(folder, "valid")
	if err := unpackChromiumProfile(bytes.NewReader(testProfileArchive(t, nil)), dest); err != nil {
		t.Fatal(err)
	}
	assertFile(t, filepath.Join(dest, "Default", "Cookies"), copyCookie)
	for _, name := range []string{"SingletonLock", "external-link"} {
		if _, err := os.Lstat(filepath.Join(dest, name)); !os.IsNotExist(err) {
			t.Fatalf("copied a transient or external link: %s", name)
		}
	}
}

func assertFile(t *testing.T, name, want string) {
	t.Helper()
	if data, err := os.ReadFile(name); err != nil || string(data) != want {
		t.Fatalf("%s: got %q, %v; want %q", name, data, err, want)
	}
}

func testProfileArchive(t *testing.T, tail *tar.Header) []byte {
	t.Helper()
	var buffer bytes.Buffer
	archive := tar.NewWriter(&buffer)
	for _, header := range []*tar.Header{
		{Name: "chromium/", Typeflag: tar.TypeDir},
		{Name: "chromium/Default/", Typeflag: tar.TypeDir},
		{Name: "chromium/Default/Cookies", Typeflag: tar.TypeReg, Size: int64(len(copyCookie))},
		{Name: "chromium/SingletonLock", Typeflag: tar.TypeSymlink, Linkname: "source-host-123"},
		{Name: "chromium/external-link", Typeflag: tar.TypeSymlink, Linkname: "/outside"},
		tail,
	} {
		if header == nil {
			continue
		}
		if err := archive.WriteHeader(header); err != nil {
			t.Fatal(err)
		}
		if header.Size > 0 {
			if _, err := archive.Write([]byte(copyCookie)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}

type copyTestEngine struct {
	mu     sync.Mutex
	source container.InspectResponse
	target struct {
		container.Config
		HostConfig *container.HostConfig
	}
	archive       []byte
	events        []string
	policySource  string
	profileSource string
	exitCode      int
	sharedWriter  bool
	trustedImage  bool
}

func newCopyTestEngine(t *testing.T, state container.ContainerState, privateBind bool) (*RoomManagerCtx, *copyTestEngine) {
	t.Helper()
	storage := t.TempDir()
	engine := &copyTestEngine{
		archive:       testProfileArchive(t, nil),
		policySource:  filepath.Join(storage, "templates", "source-chromium-policy.json"),
		profileSource: filepath.Join(storage, "rooms", "source", "profile"),
	}
	for file, content := range map[string]string{
		engine.policySource: copyPolicy,
		filepath.Join(engine.profileSource, "Default", "Cookies"): copyCookie,
	} {
		if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	daemon := httptest.NewServer(http.HandlerFunc(engine.serveHTTP))
	t.Cleanup(daemon.Close)
	docker, err := client.NewClientWithOpts(client.WithHost(daemon.URL), client.WithVersion("1.51"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { docker.Close() })
	manager := &RoomManagerCtx{client: docker, events: &events{}, config: &config.Room{
		NekoImages: []string{copyImageTag}, InstanceName: "rooms", InstanceNetwork: "rooms",
		InstanceUrl: &url.URL{Scheme: "http", Host: "rooms.test"}, EprMin: 59000, EprMax: 59050,
		StorageEnabled: true, StorageInternal: storage, StorageExternal: storage,
	}}
	policyDestination := chromiumPolicies + "/managed/policies.json"
	engine.source = container.InspectResponse{
		ContainerJSONBase: &container.ContainerJSONBase{
			ID: copySourceID, Image: copyImageID, HostConfig: &container.HostConfig{},
			State: &container.State{Status: state, Running: state == "running"},
		},
		Config: &container.Config{
			Hostname: "source-host",
			Labels: manager.serializeLabels(RoomLabels{
				Name: "source", NekoImage: copyImageTag, ApiVersion: 3, Epr: EprPorts{59000, 59001},
				BrowserPolicy: &BrowserPolicyLabels{Type: "chromium", Path: policyDestination},
			}),
			Env: []string{
				"NEKO_MEMBER_MULTIUSER_USER_PASSWORD=old-user", "NEKO_MEMBER_MULTIUSER_ADMIN_PASSWORD=old-admin",
				"NEKO_DESKTOP_SCREEN=1920x1080@30", "NEKO_CAPTURE_VIDEO_CODEC=h264", "NEKO_CAPTURE_AUDIO_CODEC=pcmu",
				"CUSTOM_SECRET=not-for-other-rooms",
			},
		},
		Mounts: []container.MountPoint{{Type: mount.TypeBind, Source: engine.policySource, Destination: policyDestination}},
	}
	if privateBind {
		engine.source.Mounts = append(engine.source.Mounts, container.MountPoint{Type: mount.TypeBind, Source: engine.profileSource, Destination: chromiumProfile, RW: true})
	}
	engine.source.Mounts = append(engine.source.Mounts, container.MountPoint{Type: mount.TypeBind, Source: "/shared/data", Destination: "/downloads", RW: true})
	return manager, engine
}

func (e *copyTestEngine) serveHTTP(w http.ResponseWriter, r *http.Request) {
	e.mu.Lock()
	defer e.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	operation := strings.TrimPrefix(r.URL.Path, "/v1.51")
	if strings.HasPrefix(operation, "/containers/rooms-") {
		if operation == "/containers/rooms-source/json" {
			json.NewEncoder(w).Encode(e.source)
		} else {
			w.WriteHeader(http.StatusNotFound)
			json.NewEncoder(w).Encode(map[string]string{"message": "not found"})
		}
		return
	}
	switch operation {
	case "/containers/" + copySourceID + "/json", "/containers/" + copySourceID[:12] + "/json":
		json.NewEncoder(w).Encode(e.source)
	case "/containers/" + copyTargetID[:12] + "/json":
		json.NewEncoder(w).Encode(container.InspectResponse{
			ContainerJSONBase: &container.ContainerJSONBase{ID: copyTargetID, Image: copyImageID, State: &container.State{}, HostConfig: e.target.HostConfig},
			Config:            &e.target.Config,
		})
	case "/containers/json":
		if strings.Contains(r.URL.Query().Get("filters"), copyTargetID[:12]) {
			json.NewEncoder(w).Encode([]container.Summary{{ID: copyTargetID, Image: copyImageID, ImageID: copyImageID, State: "running", Labels: e.target.Labels}})
			return
		}
		entries := []container.Summary{{ID: copySourceID, Image: copyImageTag, Labels: e.source.Config.Labels, Mounts: e.source.Mounts}}
		if e.sharedWriter {
			entries = append(entries, container.Summary{ID: "other-room", Mounts: []container.MountPoint{{Source: e.profileSource, RW: true}}})
		}
		json.NewEncoder(w).Encode(entries)
	case "/images/" + copyImageID + "/json", "/images/" + config.TrustedImage + "/json":
		labels := map[string]string{}
		if e.trustedImage {
			labels[trustedImageLabel] = "1"
		}
		json.NewEncoder(w).Encode(map[string]any{"Id": copyImageID, "Config": map[string]any{"Labels": labels}})
	case "/images/" + copyImageTag + "/json":
		json.NewEncoder(w).Encode(map[string]string{"Id": "sha256:newer-tag-image-id"})
	case "/containers/" + copySourceID + "/stop":
		e.events = append(e.events, "stop source")
		e.source.State = &container.State{Status: "exited", ExitCode: e.exitCode}
		w.WriteHeader(http.StatusNoContent)
	case "/containers/" + copySourceID + "/start":
		e.events = append(e.events, "start source")
		e.source.State = &container.State{Status: "running", Running: true}
		w.WriteHeader(http.StatusNoContent)
	case "/containers/" + copySourceID + "/archive":
		e.events = append(e.events, "archive")
		if e.source.State.Running || r.URL.Query().Get("path") != chromiumProfile {
			http.Error(w, "unsafe archive request", http.StatusBadRequest)
			return
		}
		stat, _ := json.Marshal(container.PathStat{Mode: os.ModeDir | 0700})
		w.Header().Set("X-Docker-Container-Path-Stat", base64.StdEncoding.EncodeToString(stat))
		w.Header().Set("Content-Type", "application/x-tar")
		w.Write(e.archive)
	case "/containers/create":
		if err := json.NewDecoder(r.Body).Decode(&e.target); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		e.events = append(e.events, "create target")
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(container.CreateResponse{ID: copyTargetID})
	case "/containers/" + copyTargetID[:12] + "/start":
		e.events = append(e.events, "start target")
		w.WriteHeader(http.StatusNoContent)
	default:
		http.Error(w, "unexpected Docker operation: "+operation, http.StatusInternalServerError)
	}
}
