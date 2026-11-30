package infra

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"testing"

	"github.com/cloudwego/eino/schema"
	"github.com/gcc798/xianyu.bot/internal/config"
	"github.com/gcc798/xianyu.bot/internal/rag"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

func TestPGVectorStoreContract(t *testing.T) {
	dsn := os.Getenv("TEST_PGVECTOR_DSN")
	if dsn == "" {
		t.Skip("TEST_PGVECTOR_DSN is required")
	}
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, sqlDB.Close()) })
	require.NoError(t, MigratePostgres(t.Context(), db))

	store, closeStore, err := OpenVectorStore(t.Context(), config.Vector{Provider: pgVectorProvider}, db)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, closeStore(context.WithoutCancel(t.Context()))) })
	runVectorStoreContract(t, pgVectorProvider, store)
}

func TestMilvusVectorStoreContract(t *testing.T) {
	address := os.Getenv("TEST_MILVUS_ADDRESS")
	if address == "" {
		t.Skip("TEST_MILVUS_ADDRESS is required")
	}
	store, closeStore, err := OpenVectorStore(t.Context(), config.Vector{
		Provider: milvusProvider, MilvusAddress: address, MilvusAPIKey: os.Getenv("TEST_MILVUS_API_KEY"),
	}, nil)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, closeStore(context.WithoutCancel(t.Context()))) })

	runVectorStoreContract(t, milvusProvider, store)
}

func TestVectorStoreIndexCopyBetweenProviders(t *testing.T) {
	dsn, address := os.Getenv("TEST_PGVECTOR_DSN"), os.Getenv("TEST_MILVUS_ADDRESS")
	if dsn == "" || address == "" {
		t.Skip("TEST_PGVECTOR_DSN and TEST_MILVUS_ADDRESS are required")
	}
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, sqlDB.Close()) })
	require.NoError(t, MigratePostgres(t.Context(), db))
	postgresStore, closePostgres, err := OpenVectorStore(t.Context(), config.Vector{Provider: pgVectorProvider}, db)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, closePostgres(context.WithoutCancel(t.Context()))) })
	milvusStore, closeMilvus, err := OpenVectorStore(t.Context(), config.Vector{
		Provider: milvusProvider, MilvusAddress: address, MilvusAPIKey: os.Getenv("TEST_MILVUS_API_KEY"),
	}, nil)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, closeMilvus(context.WithoutCancel(t.Context()))) })

	for _, pair := range []struct {
		sourceProvider string
		targetProvider string
		source         rag.VectorStore
		target         rag.VectorStore
	}{
		{pgVectorProvider, milvusProvider, postgresStore, milvusStore},
		{milvusProvider, pgVectorProvider, milvusStore, postgresStore},
	} {
		t.Run(pair.sourceProvider+"-to-"+pair.targetProvider, func(t *testing.T) {
			indexID := "copy-" + uuid.NewString()
			sourceIndex := rag.IndexSpec{
				ID: indexID, Provider: pair.sourceProvider, EmbeddingModel: "copy-embedding", Dimensions: 3, Distance: rag.DistanceCosine,
			}
			targetIndex := sourceIndex
			targetIndex.Provider = pair.targetProvider
			require.NoError(t, pair.source.EnsureIndex(t.Context(), sourceIndex))
			records := contractVectorRecords(indexID)
			require.NoError(t, pair.source.Upsert(t.Context(), sourceIndex, records))
			for _, storeIndex := range []struct {
				store rag.VectorStore
				index rag.IndexSpec
			}{{pair.source, sourceIndex}, {pair.target, targetIndex}} {
				t.Cleanup(func() {
					if err := storeIndex.store.DeleteIndex(context.WithoutCancel(t.Context()), storeIndex.index); err != nil && !errors.Is(err, rag.ErrIndexNotFound) {
						t.Errorf("清理迁移测试索引: %v", err)
					}
				})
			}

			reader, ok := pair.source.(rag.VectorStoreReader)
			require.True(t, ok)
			count, err := rag.CopyVectorIndex(t.Context(), pair.source, reader, sourceIndex, pair.target, targetIndex, 2)
			require.NoError(t, err)
			require.Equal(t, int64(len(records)), count)

			accountID, productID := uint(10), uint(20)
			comparison, err := rag.CompareVectorSearch(t.Context(), pair.source, sourceIndex, pair.target, targetIndex, rag.DenseSearch{
				Vector: []float64{1, 0, 0}, TopK: 10,
				Scope: rag.RetrievalScope{
					OwnerID: 1, AccountID: &accountID, ProductID: &productID,
					IndexVersionIDs: []string{indexID}, IncludePlatform: true,
				},
			})
			require.NoError(t, err)
			require.ElementsMatch(t, hitIDs(comparison.Primary), hitIDs(comparison.Candidate))
			require.Empty(t, comparison.PrimaryOnly)
			require.Empty(t, comparison.CandidateOnly)
		})
	}
}

// runVectorStoreContract 对所有 Provider 验证相同的索引、幂等、权限、过滤和删除语义。
func runVectorStoreContract(t *testing.T, provider string, store rag.VectorStore) {
	t.Helper()
	require.NoError(t, store.Health(t.Context()))
	for _, metric := range []rag.DistanceMetric{rag.DistanceCosine, rag.DistanceInnerProduct, rag.DistanceL2} {
		t.Run(string(metric), func(t *testing.T) {
			index := rag.IndexSpec{
				ID:       "contract-" + provider + "-" + string(metric) + "-" + uuid.NewString(),
				Provider: provider, EmbeddingModel: "contract-embedding", Dimensions: 3, Distance: metric,
			}
			require.NoError(t, store.EnsureIndex(t.Context(), index))
			t.Cleanup(func() {
				err := store.DeleteIndex(context.WithoutCancel(t.Context()), index)
				if err != nil && !errors.Is(err, rag.ErrIndexNotFound) {
					t.Errorf("清理 VectorStore 契约索引: %v", err)
				}
			})
			require.NoError(t, store.EnsureIndex(t.Context(), index), "重复 EnsureIndex 应保持幂等")

			conflict := index
			conflict.EmbeddingModel = "other-model"
			require.ErrorIs(t, store.EnsureIndex(t.Context(), conflict), rag.ErrIndexConflict)

			records := contractVectorRecords(index.ID)
			invalidRecords := slices.Clone(records)
			invalidRecords[0].Vector = []float64{1, 2}
			require.ErrorIs(t, store.Upsert(t.Context(), index, invalidRecords), rag.ErrInvalidRequest)
			count, err := store.Count(t.Context(), index)
			require.NoError(t, err)
			require.Zero(t, count, "批量参数验证失败时不得部分写入")
			require.NoError(t, store.Upsert(t.Context(), index, records))
			count, err = store.Count(t.Context(), index)
			require.NoError(t, err)
			require.Equal(t, int64(len(records)), count)
			reader, ok := store.(rag.VectorStoreReader)
			require.True(t, ok, "Provider 必须支持分批读取索引记录")
			var migratedRecords []rag.VectorRecord
			require.NoError(t, reader.ForEachBatch(t.Context(), index, 2, func(batch []rag.VectorRecord) error {
				require.LessOrEqual(t, len(batch), 2)
				migratedRecords = append(migratedRecords, batch...)
				return nil
			}))
			require.Len(t, migratedRecords, len(records))
			for _, expected := range records {
				actual := findVectorRecord(migratedRecords, expected.Document.ID)
				require.NotNil(t, actual.Document)
				require.Len(t, actual.Vector, len(expected.Vector))
				require.Equal(t, expected.Document.Content, actual.Document.Content)
				expectedMetadata := expected.Metadata
				expectedMetadata.ProductIDs = slices.Clone(actual.Metadata.ProductIDs)
				require.Equal(t, expectedMetadata, actual.Metadata)
				require.Equal(t, expected.Document.MetaData, actual.Document.MetaData)
				for i := range expected.Vector {
					require.InDelta(t, expected.Vector[i], actual.Vector[i], 1e-6)
				}
			}

			updated := records[1]
			updated.Document = &schema.Document{ID: updated.Document.ID, Content: "账号退款规则已更新", MetaData: map[string]any{"language": "zh-CN", "kind": "faq"}}
			require.NoError(t, store.Upsert(t.Context(), index, []rag.VectorRecord{updated}))
			count, err = store.Count(t.Context(), index)
			require.NoError(t, err)
			require.Equal(t, int64(len(records)), count, "相同 Chunk ID 必须幂等更新")

			accountID, productID := uint(10), uint(20)
			hits, err := store.Search(t.Context(), rag.DenseSearch{
				Index: index, Vector: []float64{1, 0, 0}, TopK: 10,
				Scope: rag.RetrievalScope{
					OwnerID: 1, AccountID: &accountID, ProductID: &productID,
					IndexVersionIDs: []string{index.ID}, IncludePlatform: true,
				},
			})
			require.NoError(t, err)
			require.ElementsMatch(t, []string{"platform", "account-1", "product-1"}, hitIDs(hits))
			require.NotContains(t, hitIDs(hits), "account-2")
			productHit := findHit(hits, "product-1")
			require.Equal(t, []uint{20}, productHit.Metadata.ProductIDs)

			filtered, err := store.Search(t.Context(), rag.DenseSearch{
				Index: index, Vector: []float64{1, 0, 0}, TopK: 10,
				Scope: rag.RetrievalScope{
					OwnerID: 1, AccountID: &accountID, ProductID: &productID,
					IndexVersionIDs: []string{index.ID}, IncludePlatform: true,
				},
				Filters: []rag.MetadataFilter{{Key: "kind", Values: []string{"faq"}}},
			})
			require.NoError(t, err)
			require.ElementsMatch(t, []string{"account-1", "product-1"}, hitIDs(filtered))

			require.NoError(t, store.DeleteIndex(t.Context(), index))
			_, err = store.Count(t.Context(), index)
			require.ErrorIs(t, err, rag.ErrIndexNotFound)
		})
	}
}

func findVectorRecord(records []rag.VectorRecord, id string) rag.VectorRecord {
	for _, record := range records {
		if record.Document.ID == id {
			return record
		}
	}
	return rag.VectorRecord{}
}

func contractVectorRecords(indexID string) []rag.VectorRecord {
	accountOne, accountTwo := uint(10), uint(11)
	return []rag.VectorRecord{
		contractVectorRecord("platform", "平台交易安全", indexID, []float64{0.9, 0.1, 0}, rag.ChunkMetadata{
			KnowledgeBaseID: 1, DocumentID: 1, DocumentVersionID: 1,
			IndexVersionID: indexID, Scope: rag.ScopePlatform, SourceURI: "text://platform/safety",
		}, map[string]any{"language": "zh-CN", "kind": "policy"}),
		contractVectorRecord("account-1", "账号退款规则", indexID, []float64{1, 0, 0}, rag.ChunkMetadata{
			OwnerID: 1, KnowledgeBaseID: 2, DocumentID: 2, DocumentVersionID: 2,
			IndexVersionID: indexID, Scope: rag.ScopeAccount, AccountID: &accountOne, SourceURI: "text://account/1/refund",
		}, map[string]any{"language": "zh-CN", "kind": "faq"}),
		contractVectorRecord("product-1", "商品成色说明", indexID, []float64{0.8, 0.2, 0}, rag.ChunkMetadata{
			OwnerID: 1, KnowledgeBaseID: 3, DocumentID: 3, DocumentVersionID: 3,
			IndexVersionID: indexID, Scope: rag.ScopeProduct, AccountID: &accountOne,
			ProductIDs: []uint{20}, SourceURI: "text://product/20/condition",
		}, map[string]any{"language": "zh-CN", "kind": "faq"}),
		contractVectorRecord("account-2", "其他用户账号知识", indexID, []float64{1, 0, 0}, rag.ChunkMetadata{
			OwnerID: 2, KnowledgeBaseID: 4, DocumentID: 4, DocumentVersionID: 4,
			IndexVersionID: indexID, Scope: rag.ScopeAccount, AccountID: &accountTwo, SourceURI: "text://account/2/private",
		}, map[string]any{"language": "zh-CN", "kind": "faq"}),
	}
}

func contractVectorRecord(
	id string,
	content string,
	indexID string,
	vector []float64,
	metadata rag.ChunkMetadata,
	attributes map[string]any,
) rag.VectorRecord {
	if metadata.IndexVersionID != indexID {
		panic(fmt.Sprintf("测试记录索引版本不一致: %s", id))
	}
	return rag.VectorRecord{
		Document: &schema.Document{ID: id, Content: content, MetaData: attributes},
		Metadata: metadata, Vector: vector,
	}
}

func hitIDs(hits []rag.SearchHit) []string {
	ids := make([]string, 0, len(hits))
	for _, hit := range hits {
		ids = append(ids, hit.Document.ID)
	}
	return ids
}

func findHit(hits []rag.SearchHit, id string) rag.SearchHit {
	for _, hit := range hits {
		if hit.Document.ID == id {
			return hit
		}
	}
	return rag.SearchHit{}
}
