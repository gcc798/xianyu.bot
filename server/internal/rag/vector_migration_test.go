package rag

import (
	"cmp"
	"context"
	"slices"
	"testing"

	"github.com/cloudwego/eino/schema"
	"github.com/stretchr/testify/require"
)

func TestCopyVectorIndexPreservesRecords(t *testing.T) {
	sourceIndex := testMigrationIndex("pgvector")
	targetIndex := testMigrationIndex("milvus")
	source := &migrationVectorStore{records: migrationRecords(sourceIndex)}
	target := &migrationVectorStore{}

	count, err := CopyVectorIndex(t.Context(), source, source, sourceIndex, target, targetIndex, 2)
	require.NoError(t, err)
	require.Equal(t, int64(3), count)
	require.Equal(t, source.records, target.records)
}

func TestCopyVectorIndexRejectsIncompatibleSnapshot(t *testing.T) {
	sourceIndex := testMigrationIndex("pgvector")
	targetIndex := testMigrationIndex("milvus")
	targetIndex.Dimensions++
	_, err := CopyVectorIndex(t.Context(), &migrationVectorStore{}, &migrationVectorStore{}, sourceIndex, &migrationVectorStore{}, targetIndex, 2)
	require.ErrorIs(t, err, ErrInvalidRequest)
}

func TestCompareVectorSearchReportsCandidateDifferences(t *testing.T) {
	primaryIndex := testMigrationIndex("pgvector")
	candidateIndex := testMigrationIndex("milvus")
	primary := &migrationVectorStore{hits: []SearchHit{migrationHit("a"), migrationHit("b")}}
	candidate := &migrationVectorStore{hits: []SearchHit{migrationHit("b"), migrationHit("c")}}
	query := DenseSearch{
		Vector: []float64{0.1, 0.2, 0.3}, TopK: 3,
		Scope: RetrievalScope{OwnerID: 1, IndexVersionIDs: []string{primaryIndex.ID}, IncludePlatform: true},
	}

	comparison, err := CompareVectorSearch(t.Context(), primary, primaryIndex, candidate, candidateIndex, query)
	require.NoError(t, err)
	require.Equal(t, []string{"b"}, comparison.SharedChunkIDs)
	require.Equal(t, []string{"a"}, comparison.PrimaryOnly)
	require.Equal(t, []string{"c"}, comparison.CandidateOnly)
}

type migrationVectorStore struct {
	index   IndexSpec
	records []VectorRecord
	hits    []SearchHit
}

func (s *migrationVectorStore) EnsureIndex(_ context.Context, index IndexSpec) error {
	s.index = index
	return nil
}

func (s *migrationVectorStore) Upsert(_ context.Context, index IndexSpec, records []VectorRecord) error {
	if s.index.ID == "" {
		s.index = index
	}
	for _, record := range records {
		if err := record.Validate(index); err != nil {
			return err
		}
		updated := false
		for i := range s.records {
			if s.records[i].Document.ID == record.Document.ID {
				s.records[i] = record
				updated = true
				break
			}
		}
		if !updated {
			s.records = append(s.records, record)
		}
	}
	return nil
}

func (s *migrationVectorStore) Search(_ context.Context, query DenseSearch) ([]SearchHit, error) {
	if err := query.Validate(); err != nil {
		return nil, err
	}
	return s.hits, nil
}

func (s *migrationVectorStore) Count(context.Context, IndexSpec) (int64, error) {
	return int64(len(s.records)), nil
}

func (s *migrationVectorStore) DeleteIndex(context.Context, IndexSpec) error {
	s.records = nil
	return nil
}

func (*migrationVectorStore) Health(context.Context) error { return nil }

func (s *migrationVectorStore) ForEachBatch(_ context.Context, _ IndexSpec, batchSize int, yield func([]VectorRecord) error) error {
	ordered := append([]VectorRecord(nil), s.records...)
	slices.SortFunc(ordered, func(left, right VectorRecord) int {
		return cmp.Compare(left.Document.ID, right.Document.ID)
	})
	for start := 0; start < len(ordered); start += batchSize {
		end := min(start+batchSize, len(ordered))
		if err := yield(ordered[start:end]); err != nil {
			return err
		}
	}
	return nil
}

func testMigrationIndex(provider string) IndexSpec {
	return IndexSpec{ID: "migration-v1", Provider: provider, EmbeddingModel: "embedding-v1", Dimensions: 3, Distance: DistanceCosine}
}

func migrationRecords(index IndexSpec) []VectorRecord {
	records := make([]VectorRecord, 0, 3)
	for i, id := range []string{"chunk-1", "chunk-2", "chunk-3"} {
		accountID := uint(5)
		records = append(records, VectorRecord{
			Document: &schema.Document{ID: id, Content: id, MetaData: map[string]any{"kind": "faq"}},
			Metadata: ChunkMetadata{
				OwnerID: 1, KnowledgeBaseID: 2, DocumentID: 3, DocumentVersionID: 4,
				IndexVersionID: index.ID, Scope: ScopeAccount, AccountID: &accountID,
				SourceURI: "text://migration", Position: i,
			},
			Vector: []float64{float64(i) + 0.1, 0.2, 0.3},
		})
	}
	return records
}

func migrationHit(id string) SearchHit {
	return SearchHit{Document: &schema.Document{ID: id}}
}
