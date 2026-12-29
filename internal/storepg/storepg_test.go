package storepg

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func pgPool(t *testing.T) *pgxpool.Pool {
	dsn := os.Getenv("TEST_PG_DSN")
	if dsn == "" {
		t.Skip("TEST_PG_DSN not set; run via CI e2e or scripts/acceptance.sh with docker")
	}
	ctx := context.Background()
	pool, err := Open(ctx, dsn)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

// TestCrossTenantRLS = acceptance A2: cross-space reads are invisible through RLS.
func TestCrossTenantRLS(t *testing.T) {
	ctx := context.Background()
	pool := pgPool(t)

	spA, err := SeedTestSpace(ctx, pool, "rls-space-A")
	must(t, err)
	spB, err := SeedTestSpace(ctx, pool, "rls-space-B")
	must(t, err)
	must(t, SeedTestBot(ctx, pool, spA, "bot-a"))
	must(t, SeedTestBot(ctx, pool, spB, "bot-b"))

	// space A must see only its bot
	botsA, err := WithSpace(ctx, pool, spA, func(ctx context.Context, tx pgx.Tx) ([]string, error) {
		return ListBotSlugs(ctx, tx)
	})
	must(t, err)
	if len(botsA) != 1 || botsA[0] != "bot-a" {
		t.Fatalf("space A sees %v, want [bot-a]", botsA)
	}

	// space B must see only its bot
	botsB, _ := WithSpace(ctx, pool, spB, func(ctx context.Context, tx pgx.Tx) ([]string, error) {
		return ListBotSlugs(ctx, tx)
	})
	if len(botsB) != 1 || botsB[0] != "bot-b" {
		t.Fatalf("space B sees %v, want [bot-b]", botsB)
	}

	// cross-space read must not leak: raw SQL read of bot-a in space B context
	var leaked string
	_, err = WithSpace(ctx, pool, spB, func(ctx context.Context, tx pgx.Tx) (string, error) {
		rows, rerr := tx.Query(ctx, `SELECT slug FROM bots WHERE slug = 'bot-a'`)
		if rerr != nil {
			return "", rerr
		}
		defer rows.Close()
		if rows.Next() {
			_ = rows.Scan(&leaked)
			return leaked, nil
		}
		return "", ErrEmptyResult
	})
	if err != nil && !errors.Is(err, ErrEmptyResult) {
		t.Fatalf("cross-space read: %v", err)
	}
	if leaked != "" {
		t.Fatalf("cross-space read leaked bot %q", leaked)
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
