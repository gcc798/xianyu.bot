package rag

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestProviderLimiterKeepsIndependentConcurrency(t *testing.T) {
	limiter, err := NewProviderLimiter(map[string]int{"embedding": 2, "reranker": 1})
	require.NoError(t, err)

	var active atomic.Int64
	var maximum atomic.Int64
	started := make(chan struct{}, 2)
	release := make(chan struct{})
	call := func(ctx context.Context) error {
		current := active.Add(1)
		maximum.Store(max(maximum.Load(), current))
		started <- struct{}{}
		select {
		case <-ctx.Done():
			active.Add(-1)
			return ctx.Err()
		case <-release:
			active.Add(-1)
			return nil
		}
	}

	var calls sync.WaitGroup
	for range 3 {
		calls.Go(func() {
			require.NoError(t, limiter.Run(t.Context(), "embedding", call))
		})
	}
	<-started
	<-started
	require.Equal(t, int64(2), active.Load())
	close(release)
	calls.Wait()
	require.Equal(t, int64(2), maximum.Load())
}

func TestProviderLimiterRejectsUnknownProvider(t *testing.T) {
	limiter, err := NewProviderLimiter(map[string]int{"embedding": 1})
	require.NoError(t, err)

	err = limiter.Run(t.Context(), "reranker", func(context.Context) error { return nil })
	require.EqualError(t, err, "未配置 Provider 并发限制: reranker")
}
