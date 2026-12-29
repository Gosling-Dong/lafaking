package tenant

import (
	"errors"
	"testing"
	"time"
)

func TestSpaceScopedBotAccess(t *testing.T) {
	s := NewInMemoryStore()
	spA := s.CreateSpace("A")
	spB := s.CreateSpace("B")
	s.CreateBot(spA.ID, "bot-a", "BotA", "sys", "auto")
	// cross-space read must be forbidden
	if _, err := s.GetBot(spB.ID, "bot-a"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("want ErrForbidden, got %v", err)
	}
	// correct space works
	if _, err := s.GetBot(spA.ID, "bot-a"); err != nil {
		t.Fatalf("same space: %v", err)
	}
	// listing is scoped
	if bots := s.ListBots(spB.ID); len(bots) != 0 {
		t.Fatalf("space B must see 0 bots, got %d", len(bots))
	}
}

func TestDeviceTokenLifecycle(t *testing.T) {
	s := NewInMemoryStore()
	spA := s.CreateSpace("A")
	spB := s.CreateSpace("B")
	s.CreateBot(spA.ID, "bot-a", "BotA", "sys", "ask")

	tok, err := s.IssueDeviceToken(spA.ID, "dev-1", "bot-a")
	if err != nil || tok == "" {
		t.Fatalf("issue: %v", err)
	}
	auth, err := s.LookupDeviceToken(tok)
	if err != nil || auth.DeviceID != "dev-1" || auth.SpaceID != spA.ID || auth.BotID != "bot-a" {
		t.Fatalf("lookup: %v %+v", err, auth)
	}

	// cross-space revoke forbidden
	if _, err := s.RevokeDevice(spB.ID, "dev-1"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("cross-space revoke: %v", err)
	}
	// correct-space revoke kills the token
	ok, err := s.RevokeDevice(spA.ID, "dev-1")
	if err != nil || !ok {
		t.Fatalf("revoke: %v", err)
	}
	if _, err := s.LookupDeviceToken(tok); !errors.Is(err, ErrBadToken) {
		t.Fatalf("revoked token must fail lookup, got %v", err)
	}
}

func TestDeviceIDCollisionAcrossSpaces(t *testing.T) {
	s := NewInMemoryStore()
	spA := s.CreateSpace("A")
	spB := s.CreateSpace("B")
	s.CreateBot(spA.ID, "bot-a", "BotA", "sys", "auto")
	s.CreateBot(spB.ID, "bot-b", "BotB", "sys", "auto")
	s.IssueDeviceToken(spA.ID, "dev-x", "bot-a")
	// same device id claimed by space B -> forbidden
	if _, err := s.IssueDeviceToken(spB.ID, "dev-x", "bot-b"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("device id squatting across spaces must be forbidden, got %v", err)
	}
}

func TestTokenHashedAtRest(t *testing.T) {
	s := NewInMemoryStore()
	sp := s.CreateSpace("S")
	s.CreateBot(sp.ID, "b", "B", "sys", "auto")
	tok, _ := s.IssueDeviceToken(sp.ID, "dev-h", "b")
	if s.devices["dev-h"].TokenHash == tok {
		t.Fatal("token must not be stored in plaintext")
	}
	if len(s.devices["dev-h"].TokenHash) != 64 {
		t.Fatal("token hash must be sha256 hex")
	}
}

func TestUserSpaceBinding(t *testing.T) {
	s := NewInMemoryStore()
	sp := s.CreateSpace("S")
	s.CreateUser(sp.ID, "u1", "顶梁柱")
	u, err := s.UserByToken("u1")
	if err != nil || u.SpaceID != sp.ID {
		t.Fatalf("user: %v", err)
	}
	if _, err := s.UserByToken("nope"); !errors.Is(err, ErrBadToken) {
		t.Fatalf("unknown user: %v", err)
	}
}

func TestUnknownBotForbidden(t *testing.T) {
	s := NewInMemoryStore()
	sp := s.CreateSpace("S")
	if _, err := s.GetBot(sp.ID, "ghost"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("unknown bot in own space must be forbidden (no info leak), got %v", err)
	}
}

func TestLastSeenUpdated(t *testing.T) {
	s := NewInMemoryStore()
	sp := s.CreateSpace("S")
	s.CreateBot(sp.ID, "b", "B", "sys", "auto")
	tok, _ := s.IssueDeviceToken(sp.ID, "d", "b")
	before := time.Now()
	s.LookupDeviceToken(tok)
	if s.devices["d"].LastSeen.Before(before) {
		t.Fatal("lastSeen must update on lookup")
	}
}
