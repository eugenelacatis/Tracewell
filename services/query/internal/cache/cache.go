// Package cache caches project-scoped GET responses in Redis, failing open if Redis is down.
package cache

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"github.com/redis/go-redis/v9"
)

const DefaultTTL = 10 * time.Second

var RequestsTotal = promauto.NewCounterVec(prometheus.CounterOpts{
	Name: "query_cache_requests_total",
	Help: "Cache lookups on cacheable query-svc GET routes by result (hit or miss).",
}, []string{"result"})

// Store reads and writes cached response bodies by key.
type Store interface {
	Get(ctx context.Context, key string) ([]byte, bool, error)
	Set(ctx context.Context, key string, body []byte, ttl time.Duration) error
}

// Key builds "qc:<project_id>:<route>:<sha256 hex of sorted query string>" per docs/contracts/README.md.
func Key(projectID, routePath string, q url.Values) string {
	canonical := canonicalQuery(q)
	sum := sha256.Sum256([]byte(canonical))
	return "qc:" + projectID + ":" + routePath + ":" + hex.EncodeToString(sum[:])
}

func canonicalQuery(q url.Values) string {
	if len(q) == 0 {
		return ""
	}
	keys := make([]string, 0, len(q))
	for k := range q {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	var b strings.Builder
	for _, k := range keys {
		vals := slices.Clone(q[k])
		slices.Sort(vals)
		keyEsc := url.QueryEscape(k)
		for _, v := range vals {
			if b.Len() > 0 {
				b.WriteByte('&')
			}
			b.WriteString(keyEsc)
			b.WriteByte('=')
			b.WriteString(url.QueryEscape(v))
		}
	}
	return b.String()
}

// RedisStore implements Store on go-redis/v9.
type RedisStore struct {
	Client *redis.Client
}

func (r RedisStore) Get(ctx context.Context, key string) ([]byte, bool, error) {
	if r.Client == nil {
		return nil, false, nil
	}
	b, err := r.Client.Get(ctx, key).Bytes()
	if errors.Is(err, redis.Nil) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return b, true, nil
}

func (r RedisStore) Set(ctx context.Context, key string, body []byte, ttl time.Duration) error {
	if r.Client == nil {
		return nil
	}
	return r.Client.Set(ctx, key, body, ttl).Err()
}
