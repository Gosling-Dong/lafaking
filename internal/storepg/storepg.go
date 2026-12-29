// Package storepg is the Postgres-backed tenant store with row-level security.
// The RLS acceptance test (A2) runs only when TEST_PG_DSN is set (CI e2e job);
// migrations/001_init.sql installs tenant-isolation policies.
package storepg

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func Open(ctx context.Context, dsn string) (*pgxpool.Pool, error) {
	return pgxpool.New(ctx, dsn)
}

// WithSpace runs fn inside a transaction pinned to a tenant via app.space_id,
// mirroring the server-side RLS contract ("SET LOCAL" per transaction).
func WithSpace[T any](ctx context.Context, pool *pgxpool.Pool, spaceID string, fn func(context.Context, pgx.Tx) (T, error)) (T, error) {
	var zero T
	tx, err := pool.Begin(ctx)
	if err != nil {
		return zero, err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, "SELECT set_config('app.space_id', $1, true)", spaceID); err != nil {
		return zero, err
	}
	out, err := fn(ctx, tx)
	if err != nil {
		return zero, err
	}
	if err := tx.Commit(ctx); err != nil {
		return zero, err
	}
	return out, nil
}

// ErrEmptyResult is returned when RLS filtered out every row (cross-space read).
var ErrEmptyResult = errors.New("rls: no rows visible for this space")

// ListBotSlugs returns bot slugs visible to the current space (RLS-enforced).
func ListBotSlugs(ctx context.Context, tx pgx.Tx) ([]string, error) {
	rows, err := tx.Query(ctx, `SELECT slug FROM bots ORDER BY slug`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// SeedTestSpace inserts a named space, returning its uuid (test helper).
func SeedTestSpace(ctx context.Context, pool *pgxpool.Pool, name string) (string, error) {
	var id string
	err := pool.QueryRow(ctx,
		`INSERT INTO spaces (name) VALUES ($1) ON CONFLICT (name) DO UPDATE SET name = EXCLUDED.name RETURNING id`,
		name).Scan(&id)
	if err != nil {
		return "", fmt.Errorf("seed space %q: %w", name, err)
	}
	return id, nil
}

// SeedTestBot inserts a bot bound to a space (test helper).
func SeedTestBot(ctx context.Context, pool *pgxpool.Pool, spaceID, slug string) error {
	_, err := pool.Exec(ctx,
		`INSERT INTO bots (space_id, slug, name, system_prompt, approval_mode)
		 VALUES ($1, $2, $2, 'sys', 'auto')
		 ON CONFLICT (slug) DO UPDATE SET space_id = EXCLUDED.space_id`,
		spaceID, slug)
	return err
}
