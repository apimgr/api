package cache

import (
	"context"
	"crypto/tls"
	"fmt"
	"time"

	"github.com/apimgr/api/src/config"
	"github.com/apimgr/api/src/metrics"
	"github.com/redis/go-redis/v9"
)

// redisStore is the valkey/redis-backed Store. Both server.cache.type
// values use the same go-redis/v9 client (Valkey is wire-compatible with
// Redis), per AI.md PART 12 "Cache Configuration".
type redisStore struct {
	client     *redis.Client
	prefix     string
	timeout    time.Duration
	defaultTTL time.Duration
	// name is the low-cardinality `cache` label value reported by the PART 20
	// cache metrics: the driver name, never a key or any user-supplied value.
	name string
}

// redisCacheName maps the configured cache type onto the fixed set of driver
// label values, defaulting to "redis" for anything unexpected.
func redisCacheName(cfgType string) string {
	if normalizeType(cfgType) == "valkey" {
		return "valkey"
	}
	return "redis"
}

// newRedisStore connects to the configured valkey/redis instance. cfg.URL
// takes precedence over the discrete Host/Port/Username/Password/DB fields
// when set, matching the documented "url takes precedence if both are
// specified" rule.
func newRedisStore(cfg config.CacheConfig) (*redisStore, error) {
	timeout := parseDuration(cfg.Timeout, defaultTimeout)

	opts, err := redisOptions(cfg, timeout)
	if err != nil {
		return nil, err
	}

	client := redis.NewClient(opts)

	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	if err := client.Ping(ctx).Err(); err != nil {
		_ = client.Close()
		return nil, fmt.Errorf("connecting to %s cache: %w", cfg.Type, err)
	}

	return &redisStore{
		client:     client,
		prefix:     cfg.Prefix,
		timeout:    timeout,
		defaultTTL: parseDuration(cfg.TTL, time.Hour),
		name:       redisCacheName(cfg.Type),
	}, nil
}

// redisOptions builds go-redis client options from server.cache.* config.
func redisOptions(cfg config.CacheConfig, timeout time.Duration) (*redis.Options, error) {
	if cfg.URL != "" {
		opts, err := redis.ParseURL(cfg.URL)
		if err != nil {
			return nil, fmt.Errorf("parsing cache url: %w", err)
		}
		opts.DialTimeout = timeout
		opts.ReadTimeout = timeout
		opts.WriteTimeout = timeout
		if cfg.PoolSize > 0 {
			opts.PoolSize = cfg.PoolSize
		}
		if cfg.MinIdle > 0 {
			opts.MinIdleConns = cfg.MinIdle
		}
		return opts, nil
	}

	host := cfg.Host
	if host == "" {
		host = "localhost"
	}
	port := cfg.Port
	if port == 0 {
		port = 6379
	}

	opts := &redis.Options{
		Addr:         fmt.Sprintf("%s:%d", host, port),
		Username:     cfg.Username,
		Password:     cfg.Password,
		DB:           cfg.DB,
		PoolSize:     cfg.PoolSize,
		MinIdleConns: cfg.MinIdle,
		DialTimeout:  timeout,
		ReadTimeout:  timeout,
		WriteTimeout: timeout,
	}

	if cfg.TLS {
		// #nosec G402 -- TLSSkipVerify is an explicit, documented operator
		// opt-in for self-signed setups, never the default.
		opts.TLSConfig = &tls.Config{InsecureSkipVerify: cfg.TLSSkipVerify}
	}

	return opts, nil
}

var weightedWindowScript = redis.NewScript(`
local window = tonumber(ARGV[1])
local now = tonumber(ARGV[2])
local hit = tonumber(ARGV[3])
local start = tonumber(redis.call('HGET', KEYS[1], 'start'))
local count = tonumber(redis.call('HGET', KEYS[1], 'count')) or 0
local previous = tonumber(redis.call('HGET', KEYS[1], 'previous')) or 0
local currentStart
if not start then
  start = math.floor(now)
else
  local elapsed = now - start
  currentStart = start + math.floor(elapsed / window) * window
end
if currentStart and currentStart > start then
  local passed = math.floor((currentStart - start) / window)
  previous = (passed == 1) and count or 0
  count = 0
  start = currentStart
end
if hit == 1 then count = count + 1 end
local elapsed = now - start
if elapsed < 0 then elapsed = 0 end
local effective = math.ceil(count + previous * (1 - elapsed / window))
redis.call('HSET', KEYS[1], 'start', start, 'count', count, 'previous', previous, 'updated', now)
redis.call('PEXPIRE', KEYS[1], math.ceil(window * 2000))
return {effective, start + 2 * window, count + previous}
`)

// SlidingWindow records one hit in a weighted current/previous fixed-window
// counter. Redis executes the transition atomically across server instances.
func (r *redisStore) SlidingWindow(ctx context.Context, key string, now time.Time, window time.Duration) (int, time.Time, error) {
	return r.weightedWindow(ctx, key, now, window, true)
}

// CountWindow reads and prunes a window without recording a hit.
func (r *redisStore) CountWindow(ctx context.Context, key string, now time.Time, window time.Duration) (int, time.Time, error) {
	return r.weightedWindow(ctx, key, now, window, false)
}

func (r *redisStore) weightedWindow(ctx context.Context, key string, now time.Time, window time.Duration, hit bool) (int, time.Time, error) {
	if window < time.Second {
		return 0, time.Time{}, fmt.Errorf("cache weighted window must be at least one second")
	}
	ctx, cancel := context.WithTimeout(ctx, r.timeout)
	defer cancel()
	increment := int64(0)
	if hit {
		increment = 1
	}
	result, err := weightedWindowScript.Run(ctx, r.client, []string{r.prefix + key}, window.Seconds(), float64(now.UnixNano())/float64(time.Second), increment).Slice()
	if err != nil {
		return 0, time.Time{}, fmt.Errorf("cache weighted window: %w", err)
	}
	if len(result) != 3 {
		return 0, time.Time{}, fmt.Errorf("cache weighted window returned an invalid result")
	}
	count, err := redisInt64(result[0])
	if err != nil {
		return 0, time.Time{}, err
	}
	reset, err := redisInt64(result[1])
	if err != nil {
		return 0, time.Time{}, err
	}
	current, _ := redisInt64(result[2])
	if hit {
		r.recordLookup(current, 0)
	}
	if reset == 0 {
		return int(count), time.Time{}, nil
	}
	return int(count), time.Unix(reset, 0).UTC(), nil
}

func redisInt64(value interface{}) (int64, error) {
	switch number := value.(type) {
	case int64:
		return number, nil
	case string:
		var parsed int64
		_, err := fmt.Sscan(number, &parsed)
		return parsed, err
	default:
		return 0, fmt.Errorf("cache weighted window returned %T", value)
	}
}

// recordLookup reports one sliding-window lookup to the PART 20 cache metrics.
// card counts the entries left in the window including the hit just added, so
// anything above one means the key was already populated; trimmed counts the
// entries the window trim expired out of the set.
func (r *redisStore) recordLookup(card, trimmed int64) {
	debugCacheLog(r.name, card > 0, int(trimmed), 0)
	mx := metrics.GetMetrics()
	if card > 1 {
		mx.RecordCacheHit(r.name)
	} else {
		mx.RecordCacheMiss(r.name)
	}
	for i := int64(0); i < trimmed; i++ {
		mx.RecordCacheEviction(r.name)
	}
}

// Close closes the underlying redis client connection pool.
func (r *redisStore) Close() error {
	return r.client.Close()
}
