package rag

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestVectorStoreRegistry(t *testing.T) {
	registry := NewVectorStoreRegistry()
	store := &stubVectorStore{}
	require.NoError(t, registry.Register(" PGVector ", store))

	resolved, err := registry.Get("pgvector")
	require.NoError(t, err)
	require.Same(t, store, resolved)
	require.ErrorIs(t, registry.Register("pgvector", &stubVectorStore{}), ErrIndexConflict)
	_, err = registry.Get("milvus")
	require.ErrorIs(t, err, ErrProviderUnavailable)
}

func TestVectorStoreRegistrySwitchKeepsCurrentProviderOnFailedValidation(t *testing.T) {
	registry := NewVectorStoreRegistry()
	primary := &stubVectorStore{count: 4}
	candidate := &stubVectorStore{count: 4}
	require.NoError(t, registry.Register("pgvector", primary))
	require.NoError(t, registry.Register("milvus", candidate))
	require.NoError(t, registry.Activate("pgvector"))

	index := IndexSpec{ID: "index-v1", Provider: "milvus", EmbeddingModel: "embedding-v1", Dimensions: 3, Distance: DistanceCosine}
	candidate.count = 3
	require.ErrorIs(t, registry.Switch(t.Context(), "milvus", index, 4), ErrIndexConflict)
	active, store, err := registry.Active()
	require.NoError(t, err)
	require.Equal(t, "pgvector", active)
	require.Same(t, primary, store)

	candidate.count = 4
	require.NoError(t, registry.Switch(t.Context(), "milvus", index, 4))
	active, store, err = registry.Active()
	require.NoError(t, err)
	require.Equal(t, "milvus", active)
	require.Same(t, candidate, store)

	primary.healthErr = errors.New("provider unavailable")
	index.Provider = "pgvector"
	require.ErrorIs(t, registry.Switch(t.Context(), "pgvector", index, 4), ErrProviderUnavailable)
	active, store, err = registry.Active()
	require.NoError(t, err)
	require.Equal(t, "milvus", active)
	require.Same(t, candidate, store)
}

type stubVectorStore struct {
	count     int64
	healthErr error
}

func (*stubVectorStore) EnsureIndex(context.Context, IndexSpec) error             { return nil }
func (*stubVectorStore) Upsert(context.Context, IndexSpec, []VectorRecord) error  { return nil }
func (*stubVectorStore) Search(context.Context, DenseSearch) ([]SearchHit, error) { return nil, nil }
func (s *stubVectorStore) Count(context.Context, IndexSpec) (int64, error)        { return s.count, nil }
func (*stubVectorStore) DeleteIndex(context.Context, IndexSpec) error             { return nil }
func (s *stubVectorStore) Health(context.Context) error                           { return s.healthErr }
