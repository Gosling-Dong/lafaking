package lease

import (
	"context"
	"time"

	"github.com/redis/go-redis/v9"
)

// RedisStore is the production lease backend (SET NX PX + release/renew Lua).
// CI e2e 与 compose 部署提供 redis:7；本机无 Redis 时使用 InMemoryStore。
type RedisStore struct {
	RDB *redis.Client
}

func NewRedisStore(addr string) *RedisStore {
	return &RedisStore{RDB: redis.NewClient(&redis.Options{Addr: addr})}
}

const (
	luaRelease = `if redis.call("get", KEYS[1]) == ARGV[1] then return redis.call("del", KEYS[1]) else return 0 end`
	luaRenew   = `if redis.call("get", KEYS[1]) == ARGV[1] then return redis.call("pexpire", KEYS[1], ARGV[2]) else return 0 end`
)

func (s *RedisStore) Acquire(ctx context.Context, key, holder string, ttl time.Duration) error {
	ok, err := s.RDB.SetNX(ctx, key, holder, ttl).Result()
	if err != nil {
		return err
	}
	if !ok {
		cur, _ := s.RDB.Get(ctx, key).Result()
		if cur == holder {
			return s.Renew(ctx, key, holder, ttl) // re-entrant
		}
		return ErrBusy
	}
	return nil
}

func (s *RedisStore) Renew(ctx context.Context, key, holder string, ttl time.Duration) error {
	n, err := s.RDB.Eval(ctx, luaRenew, []string{key}, holder, ttl.Milliseconds()).Int()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotOwner
	}
	return nil
}

func (s *RedisStore) Release(ctx context.Context, key, holder string) error {
	n, err := s.RDB.Eval(ctx, luaRelease, []string{key}, holder).Int()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotOwner
	}
	return nil
}

func (s *RedisStore) Holder(ctx context.Context, key string) (string, error) {
	return s.RDB.Get(ctx, key).Result()
}
