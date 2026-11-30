package auth

import (
	"context"
	"strings"
	"testing"
	"time"
)

type countingLookup struct {
	calls int
	keys  map[string]string
}

func (l *countingLookup) ProjectForHash(_ context.Context, h string) (string, error) {
	l.calls++
	if pid, ok := l.keys[h]; ok {
		return pid, nil
	}
	return "", ErrUnknownKey
}

func TestHashKeyMatchesDevSeeds(t *testing.T) {
	// From docs/contracts/postgres.sql and postgres_round2.sql.
	cases := map[string]string{
		"tw_dev_localkey":  "1cb9ec7c756e05df0214a49a974a0931046e9e7e317ec0160541b08c07bf1dea",
		"tw_demo_otherkey": "2deff781a694fbee2819f7fe34ec9ac25f5e25514cbeee11ed4ed973acaae1f9",
	}
	for plain, want := range cases {
		if got := HashKey(plain); got != want {
			t.Fatalf("%s: got %s, want %s", plain, got, want)
		}
	}
}

func TestDevUserBcryptSeed(t *testing.T) {
	// Seed password_hash for dev@tracewell.local in docs/contracts/postgres_round2.sql.
	const seedHash = "$2a$12$foK1N.6gae1SAK/VpUMbH.1vbxL1Wv6g2JMT5YMsq8Sg/JdBovZES"
	if !CheckPassword(seedHash, "tracewell") {
		t.Fatal("expected 'tracewell' to match seed bcrypt hash")
	}
	if CheckPassword(seedHash, "wrong") {
		t.Fatal("expected wrong password to fail")
	}
	if CheckPassword("", "tracewell") {
		t.Fatal("expected empty hash to fail safely")
	}
}

func TestCacheHitsExpiresAndEvicts(t *testing.T) {
	h := HashKey("k")
	l := &countingLookup{keys: map[string]string{h: "proj_a"}}
	c := NewCache(l, time.Minute)
	now := time.Unix(0, 0)
	c.now = func() time.Time { return now }

	for range 3 {
		pid, err := c.ProjectID(context.Background(), "k")
		if err != nil || pid != "proj_a" {
			t.Fatalf("got %q, %v", pid, err)
		}
	}
	if l.calls != 1 {
		t.Fatalf("want 1 lookup within ttl, got %d", l.calls)
	}

	now = now.Add(61 * time.Second)
	if _, err := c.ProjectID(context.Background(), "k"); err != nil {
		t.Fatal(err)
	}
	if l.calls != 2 {
		t.Fatalf("want a fresh lookup after ttl, got %d calls", l.calls)
	}

	delete(l.keys, h)
	c.EvictHash(h)
	if _, err := c.ProjectID(context.Background(), "k"); err != ErrUnknownKey {
		t.Fatalf("evicted key should fail immediately, got %v", err)
	}
}

func TestCacheUnknownKey(t *testing.T) {
	c := NewCache(&countingLookup{keys: map[string]string{}}, time.Minute)
	if _, err := c.ProjectID(context.Background(), "nope"); err != ErrUnknownKey {
		t.Fatalf("got %v", err)
	}
}

func TestTokenAndIDGenerators(t *testing.T) {
	tok, err := NewSessionToken()
	if err != nil || !strings.HasPrefix(tok, "tws_") || len(tok) < 40 {
		t.Fatalf("bad session token %q, %v", tok, err)
	}
	pid, err := NewProjectID()
	if err != nil || !strings.HasPrefix(pid, "proj_") || len(pid) != len("proj_")+8 {
		t.Fatalf("bad project id %q, %v", pid, err)
	}
	key, prefix, hash, err := NewAPIKey()
	if err != nil || !strings.HasPrefix(key, "tw_") || len(prefix) != 10 || hash != HashKey(key) {
		t.Fatalf("bad api key %q prefix=%q hash=%q err=%v", key, prefix, hash, err)
	}
}
