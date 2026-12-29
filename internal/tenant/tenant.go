// Package tenant is the multi-tenant foundation: spaces, bots, devices with
// scoped revocable tokens, and membership checks. Cross-space access is always
// 403 Forbidden. The in-memory store backs unit tests and keyless dev runs;
// a Postgres RLS-backed store implements the same interface in internal/storepg.
package tenant

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"
)

var (
	ErrForbidden   = errors.New("cross-space access forbidden")
	ErrNotFound    = errors.New("not found")
	ErrBadToken    = errors.New("invalid device token")
	ErrDupDeviceID = errors.New("device id already exists in space")
)

type Space struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type Bot struct {
	SpaceID      string `json:"spaceId"`
	ID           string `json:"id"`
	Name         string `json:"name"`
	SystemPrompt string `json:"systemPrompt"`
	// ApprovalMode: ask | auto | never (Ask/Auto/Never from Mosen security model)
	ApprovalMode string    `json:"approvalMode"`
	CreatedAt    time.Time `json:"createdAt"`
}

type Device struct {
	SpaceID   string    `json:"spaceId"`
	DeviceID  string    `json:"deviceId"`
	BotID     string    `json:"botId"`
	TokenHash string    `json:"-"`
	CreatedAt time.Time `json:"createdAt"`
	Revoked   bool      `json:"revoked"`
	LastSeen  time.Time `json:"lastSeen,omitempty"`
}

// DeviceAuth is what a device token resolves to (mirrors gateway.DeviceAuth;
// server.go adapts between the two without an import cycle).
type DeviceAuth struct {
	DeviceID string `json:"deviceId"`
	SpaceID  string `json:"spaceId"`
	BotID    string `json:"botId"`
}

type User struct {
	SpaceID string `json:"spaceId"`
	ID      string `json:"id"`
	Name    string `json:"name"`
}

// InMemoryStore is the dev/test store. All accessors are space-scoped and
// return ErrForbidden on cross-space access (acceptance A2).
type InMemoryStore struct {
	mu      sync.RWMutex
	spaces  map[string]*Space
	users   map[string]*User // user token -> user (dev plaintext; pg store hashes)
	bots    map[string]*Bot
	devices map[string]*Device // deviceID -> device
	byToken map[string]string  // tokenHash -> deviceID
	seq     int
	now     func() time.Time
}

func NewInMemoryStore() *InMemoryStore {
	return &InMemoryStore{
		spaces: map[string]*Space{}, users: map[string]*User{},
		bots: map[string]*Bot{}, devices: map[string]*Device{},
		byToken: map[string]string{}, now: time.Now,
	}
}

func HashToken(token string) string {
	h := sha256.Sum256([]byte(token))
	return hex.EncodeToString(h[:])
}

func (s *InMemoryStore) CreateSpace(name string) *Space {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seq++
	sp := &Space{ID: fmt.Sprintf("sp-%d", s.seq), Name: name}
	s.spaces[sp.ID] = sp
	return sp
}

func (s *InMemoryStore) CreateBot(spaceID, id, name, systemPrompt, approvalMode string) (*Bot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.spaces[spaceID]; !ok {
		return nil, ErrNotFound
	}
	if _, ok := s.bots[id]; ok {
		return nil, ErrDupDeviceID
	}
	b := &Bot{SpaceID: spaceID, ID: id, Name: name, SystemPrompt: systemPrompt, ApprovalMode: approvalMode, CreatedAt: s.now()}
	s.bots[id] = b
	return b, nil
}

func (s *InMemoryStore) GetBot(spaceID, botID string) (*Bot, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	b, ok := s.bots[botID]
	if !ok || b.SpaceID != spaceID {
		return nil, ErrForbidden
	}
	return b, nil
}

func (s *InMemoryStore) ListBots(spaceID string) []*Bot {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]*Bot, 0, len(s.bots))
	for _, b := range s.bots {
		if b.SpaceID == spaceID {
			out = append(out, b)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// IssueDeviceToken creates a scoped device token (space+bot bound) and returns
// the plaintext once. Tokens are stored hashed only.
func (s *InMemoryStore) IssueDeviceToken(spaceID, deviceID, botID string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.spaces[spaceID]; !ok {
		return "", ErrNotFound
	}
	if d, ok := s.devices[deviceID]; ok && d.SpaceID != spaceID {
		return "", ErrForbidden
	}
	if _, ok := s.bots[botID]; !ok {
		return "", ErrNotFound
	}
	token := "msn_dev_" + hashSuffix(spaceID, deviceID, s.now().UnixNano())
	d := &Device{SpaceID: spaceID, DeviceID: deviceID, BotID: botID, TokenHash: HashToken(token), CreatedAt: s.now()}
	s.devices[deviceID] = d
	s.byToken[d.TokenHash] = deviceID
	return token, nil
}

// LookupDeviceToken implements gateway.TokenStore.
func (s *InMemoryStore) LookupDeviceToken(token string) (DeviceAuth, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	d, ok := s.devices[s.byToken[HashToken(token)]]
	if !ok || d.Revoked {
		return DeviceAuth{}, ErrBadToken
	}
	b, ok := s.bots[d.BotID]
	if !ok || b.SpaceID != d.SpaceID {
		return DeviceAuth{}, ErrBadToken
	}
	d.LastSeen = s.now()
	return DeviceAuth{DeviceID: d.DeviceID, SpaceID: d.SpaceID, BotID: d.BotID}, nil
}

// RevokeDevice marks the token dead and returns whether it existed.
func (s *InMemoryStore) RevokeDevice(spaceID, deviceID string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.devices[deviceID]
	if !ok {
		return false, ErrNotFound
	}
	if d.SpaceID != spaceID {
		return false, ErrForbidden
	}
	d.Revoked = true
	delete(s.byToken, d.TokenHash)
	return true, nil
}

func (s *InMemoryStore) GetDevice(spaceID, deviceID string) (*Device, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	d, ok := s.devices[deviceID]
	if !ok || d.SpaceID != spaceID {
		return nil, ErrForbidden
	}
	return d, nil
}

// ListDevices returns all devices of a space (revoked included, for audit).
func (s *InMemoryStore) ListDevices(spaceID string) []*Device {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]*Device, 0, len(s.devices))
	for _, d := range s.devices {
		if d.SpaceID == spaceID {
			out = append(out, d)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].DeviceID < out[j].DeviceID })
	return out
}

// ListDevicesByBot returns non-revoked devices paired to a bot in a space.
func (s *InMemoryStore) ListDevicesByBot(spaceID, botID string) []*Device {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]*Device, 0, 2)
	for _, d := range s.devices {
		if d.SpaceID == spaceID && d.BotID == botID && !d.Revoked {
			out = append(out, d)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].DeviceID < out[j].DeviceID })
	return out
}

// Users (dev auth: bearer token -> user binding to a space).
func (s *InMemoryStore) CreateUser(spaceID, id, name string) *User {
	s.mu.Lock()
	defer s.mu.Unlock()
	u := &User{SpaceID: spaceID, ID: id, Name: name}
	s.users[id] = u
	return u
}

func (s *InMemoryStore) UserByToken(token string) (*User, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	u, ok := s.users[token]
	if !ok {
		return nil, ErrBadToken
	}
	return u, nil
}

// constant-time compare helper for future hashed user tokens
func ctEqual(a, b string) bool {
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

func hashSuffix(parts ...any) string {
	h := sha256.Sum256([]byte(fmt.Sprint(parts...)))
	return hex.EncodeToString(h[:])[:24]
}
