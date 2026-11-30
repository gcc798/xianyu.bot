package infra

import (
	"testing"

	"github.com/gcc798/xianyu.bot/internal/config"
	"github.com/gcc798/xianyu.bot/internal/rag"
	"github.com/stretchr/testify/require"
)

func TestOpenVectorStoreRejectsInvalidProvider(t *testing.T) {
	_, _, err := OpenVectorStore(t.Context(), config.Vector{Provider: "unknown"}, nil)
	require.ErrorContains(t, err, "不支持的 VectorStore Provider")
}

func TestOpenVectorStoreRejectsMissingMilvusAddress(t *testing.T) {
	_, _, err := OpenVectorStore(t.Context(), config.Vector{Provider: milvusProvider}, nil)
	require.ErrorIs(t, err, rag.ErrInvalidRequest)
}

func TestOpenVectorStoreRequiresPostgres(t *testing.T) {
	_, _, err := OpenVectorStore(t.Context(), config.Vector{Provider: pgVectorProvider}, nil)
	require.ErrorContains(t, err, "pgvector 未初始化")
}
