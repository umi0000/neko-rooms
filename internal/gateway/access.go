// Package gateway authenticates the room data plane separately from the Basic-auth management API.
package gateway

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"unicode"

	"github.com/m1k1o/neko-rooms/internal/identity"
	"github.com/m1k1o/neko-rooms/internal/types"
)

type policy struct {
	Issuer      string                      `json:"issuer"`
	AllowCreate bool                        `json:"allow_create"`
	Rooms       map[string]types.RoomAccess `json:"rooms"`
}

type store struct {
	policyMu sync.RWMutex
	path     string
	key      ed25519.PrivateKey
	policy   policy
}

// The whole directory is initialized atomically. Never silently replace a missing
// key or policy: either would change the trust relationship with existing rooms.
func openStore(root, issuer string) (*store, error) {
	dir := filepath.Join(root, ".auth")
	if _, err := os.Lstat(dir); errors.Is(err, os.ErrNotExist) {
		stage, err := os.MkdirTemp(root, ".auth-init-")
		if err != nil {
			return nil, err
		}
		defer os.RemoveAll(stage)
		_, key, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			return nil, err
		}
		if err = os.WriteFile(filepath.Join(stage, "signing.key"), key.Seed(), 0600); err != nil {
			return nil, err
		}
		if err = save(filepath.Join(stage, "policy.json"), policy{Issuer: issuer, Rooms: map[string]types.RoomAccess{}}); err != nil {
			return nil, err
		}
		if err = os.Rename(stage, dir); err != nil {
			return nil, err
		}
	}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return nil, errors.New("unsafe .auth directory: require a private directory (0700)")
	}
	seed, err := os.ReadFile(filepath.Join(dir, "signing.key"))
	if err != nil || len(seed) != ed25519.SeedSize {
		return nil, errors.New("missing or invalid .auth/signing.key")
	}
	s := &store{path: filepath.Join(dir, "policy.json"), key: ed25519.NewKeyFromSeed(seed)}
	data, err := os.ReadFile(s.path)
	if err != nil {
		return nil, err
	}
	if err = json.Unmarshal(data, &s.policy); err != nil {
		return nil, err
	}
	if s.policy.Issuer != issuer || s.policy.Rooms == nil {
		return nil, errors.New("invalid room policy or OIDC issuer changed")
	}
	return s, nil
}

func save(path string, p policy) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".policy-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(p)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

func (s *store) allowed() bool {
	s.policyMu.RLock()
	defer s.policyMu.RUnlock()
	return s.policy.AllowCreate
}

func (s *store) setAllowed(v bool) error {
	s.policyMu.Lock()
	defer s.policyMu.Unlock()
	next := s.policy
	next.AllowCreate = v
	if err := save(s.path, next); err != nil {
		return err
	}
	s.policy = next
	return nil
}

func (s *store) lookup(id string) (types.RoomAccess, bool) {
	s.policyMu.RLock()
	defer s.policyMu.RUnlock()
	a, ok := s.policy.Rooms[id]
	return a, ok
}

func (s *store) drop(id string) error {
	s.policyMu.Lock()
	defer s.policyMu.Unlock()
	old, ok := s.policy.Rooms[id]
	if !ok {
		return nil
	}
	delete(s.policy.Rooms, id)
	if err := save(s.path, s.policy); err != nil {
		s.policy.Rooms[id] = old
		return err
	}
	return nil
}

func Validate(a *types.RoomAccess) error {
	if a == nil {
		return nil
	}
	for _, entries := range [][]string{a.Users, a.Admins} {
		for _, v := range entries {
			if v == "" || v == "/" || strings.TrimSpace(v) != v || strings.IndexFunc(v, unicode.IsControl) >= 0 {
				return fmt.Errorf("invalid access entry: use a username or full /group/path")
			}
		}
	}
	return nil
}

func (s *store) put(id string, a types.RoomAccess) error {
	if id == "" {
		return errors.New("room must be recreated for OIDC")
	}
	if err := Validate(&a); err != nil {
		return err
	}
	if a.Users == nil {
		a.Users = []string{}
	}
	if a.Admins == nil {
		a.Admins = []string{}
	}
	s.policyMu.Lock()
	defer s.policyMu.Unlock()
	old, exists := s.policy.Rooms[id]
	s.policy.Rooms[id] = a
	if err := save(s.path, s.policy); err != nil {
		if exists {
			s.policy.Rooms[id] = old
		} else {
			delete(s.policy.Rooms, id)
		}
		return err
	}
	return nil
}

// Match complete group paths, never prefixes. A display name is not an identity.
func role(a types.RoomAccess, u identity.User) string {
	matches := func(entries []string) bool {
		for _, v := range entries {
			if strings.HasPrefix(v, "/") {
				if slices.Contains(u.Groups, v) {
					return true
				}
			} else if u.Username == v {
				return true
			}
		}
		return false
	}
	if matches(a.Admins) {
		return "admin"
	}
	if matches(a.Users) {
		return "user"
	}
	return ""
}
