package cache

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"time"

	"github.com/redis/go-redis/v9"
)

// Redis is a shared cache for multi-replica deployments. Failures degrade to
// cache misses: Redis being down must never fail a user request.
type Redis struct {
	Client redis.UniversalClient
	Prefix string
	Log    *slog.Logger
}

func (r Redis) Get(ctx context.Context, key string) (Entry, bool) {
	b, err := r.Client.Get(ctx, r.Prefix+key).Bytes()
	if err != nil {
		if !errors.Is(err, redis.Nil) && r.Log != nil {
			r.Log.Warn("redis cache get failed", "err", err)
		}
		return Entry{}, false
	}
	var e Entry
	if json.Unmarshal(b, &e) != nil {
		return Entry{}, false
	}
	return e, true
}

func (r Redis) Set(ctx context.Context, key string, e Entry, ttl time.Duration) {
	if ttl <= 0 {
		return
	}
	b, err := json.Marshal(e)
	if err != nil {
		return
	}
	if err := r.Client.Set(ctx, r.Prefix+key, b, ttl).Err(); err != nil && r.Log != nil {
		r.Log.Warn("redis cache set failed", "err", err)
	}
}
