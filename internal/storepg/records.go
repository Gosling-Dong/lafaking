// records.go — 应用层记录持久化（runs / approvals 审计）。
// server_records 表：payload 存完整 RunRecord/Approval JSON（含 steps 证据链），
// space_ref 文本 RLS 隔离。LAFACING_PG_DSN 未配置时 server 使用内存兜底。
package storepg

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// RecordStore persists server records (runs/approvals) as JSON payloads.
type RecordStore struct {
	pool *pgxpool.Pool
}

func NewRecordStore(pool *pgxpool.Pool) *RecordStore { return &RecordStore{pool: pool} }

// WithSpaceRef pins the transaction to a space via app.space_id_ref (text),
// 与 002_server_records.sql 的 tenant_isolation policy 对应。
func WithSpaceRef(ctx context.Context, pool *pgxpool.Pool, spaceRef string, fn func(context.Context, pgx.Tx) error) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, "SELECT set_config('app.space_id_ref', $1, true)", spaceRef); err != nil {
		return err
	}
	if err := fn(ctx, tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// Save upserts one record (idempotent by id).
func (s *RecordStore) Save(ctx context.Context, kind, id, spaceRef, botRef string, payload any) error {
	b, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	return WithSpaceRef(ctx, s.pool, spaceRef, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			INSERT INTO server_records (id, kind, space_ref, bot_ref, payload)
			VALUES ($1, $2, $3, $4, $5)
			ON CONFLICT (id) DO UPDATE SET payload = EXCLUDED.payload`,
			id, kind, spaceRef, botRef, b)
		return err
	})
}

// Get loads one record payload for the space (RLS-enforced; empty => not found).
func (s *RecordStore) Get(ctx context.Context, spaceRef, kind, id string, out any) (bool, error) {
	var b []byte
	err := WithSpaceRef(ctx, s.pool, spaceRef, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx,
			`SELECT payload FROM server_records WHERE id = $1 AND kind = $2 LIMIT 1`, id, kind).
			Scan(&b)
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		return false, err
	}
	return true, json.Unmarshal(b, out)
}

// ListRecordMeta returns recent record ids/kinds for a space (ascending created).
type RecordMeta struct {
	ID        string    `json:"id"`
	Kind      string    `json:"kind"`
	BotRef    string    `json:"botRef,omitempty"`
	CreatedAt time.Time `json:"createdAt"`
}

func (s *RecordStore) List(ctx context.Context, spaceRef, kind string, limit int) ([]RecordMeta, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	metas := []RecordMeta{}
	err := WithSpaceRef(ctx, s.pool, spaceRef, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT id, kind, COALESCE(bot_ref,''), created_at
			FROM server_records WHERE kind = $1
			ORDER BY created_at DESC LIMIT $2`, kind, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var m RecordMeta
			if err := rows.Scan(&m.ID, &m.Kind, &m.BotRef, &m.CreatedAt); err != nil {
				return err
			}
			metas = append(metas, m)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	return metas, nil
}

// LoadPayloads hydrates full payloads for a kind (重启恢复 run 历史用)。
func (s *RecordStore) LoadPayloads(ctx context.Context, spaceRef, kind string, limit int, factory func() any, sink func(any)) error {
	var payloads []json.RawMessage
	err := WithSpaceRef(ctx, s.pool, spaceRef, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT payload FROM server_records WHERE kind = $1
			ORDER BY created_at DESC LIMIT $2`, kind, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var raw json.RawMessage
			if err := rows.Scan(&raw); err != nil {
				return err
			}
			payloads = append(payloads, raw)
		}
		return rows.Err()
	})
	if err != nil {
		return err
	}
	for _, raw := range payloads {
		v := factory()
		if err := json.Unmarshal(raw, v); err != nil {
			return fmt.Errorf("decode record: %w", err)
		}
		sink(v)
	}
	return nil
}
