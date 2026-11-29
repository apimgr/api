package cache

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// SlidingWindow must weight the current and previous fixed windows and track
// distinct keys independently.
func TestMemoryStoreWeightedWindow(t *testing.T) {
	m := newMemoryStore()
	ctx := context.Background()
	window := time.Second

	base := time.Unix(100, 0).UTC()

	count, resetAt, err := m.SlidingWindow(ctx, "client-a", base, window)
	assert.NoError(t, err)
	assert.Equal(t, 1, count)
	assert.True(t, resetAt.After(base))

	count, _, err = m.SlidingWindow(ctx, "client-a", base.Add(100*time.Millisecond), window)
	assert.NoError(t, err)
	assert.Equal(t, 2, count)

	// A different key must have its own independent window.
	count, _, err = m.SlidingWindow(ctx, "client-b", base.Add(100*time.Millisecond), window)
	assert.NoError(t, err)
	assert.Equal(t, 1, count)

	// The previous fixed window contributes its linearly weighted count.
	count, _, err = m.SlidingWindow(ctx, "client-a", base.Add(1100*time.Millisecond), window)
	assert.NoError(t, err)
	assert.Equal(t, 3, count)
}

// Close must be a safe no-op.
func TestMemoryStoreClose(t *testing.T) {
	m := newMemoryStore()
	assert.NoError(t, m.Close())
}

// sweepLoop must reclaim keys whose most recent hit is older than
// staleAfter, without touching keys that are still active.
func TestMemoryStoreSweepStaleKeys(t *testing.T) {
	m := &memoryStore{windows: make(map[string]*window)}

	m.windows["stale"] = &window{count: 1, updatedAt: time.Now().Add(-2 * staleAfter)}
	m.windows["fresh"] = &window{count: 1, updatedAt: time.Now()}

	m.sweep(time.Now())

	_, staleStillPresent := m.windows["stale"]
	_, freshStillPresent := m.windows["fresh"]
	assert.False(t, staleStillPresent, "stale key must be swept")
	assert.True(t, freshStillPresent, "fresh key must survive the sweep")
}
