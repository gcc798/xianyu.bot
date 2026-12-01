package evaluation

import (
	"testing"

	"github.com/gcc798/xianyu.bot/internal/model"
	"github.com/gcc798/xianyu.bot/internal/rag"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestRetrievalIdentityRequiresOwnedAccountAndCompleteCorpus(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&model.Account{}, &model.RAGDocument{}))
	account := model.Account{OwnerID: 7, Label: "benchmark"}
	require.NoError(t, db.Create(&account).Error)
	documents := []model.RAGDocument{
		{OwnerID: 7, KnowledgeBaseID: 1, SourceType: "text", Title: "one", SourceURI: "test://one"},
		{OwnerID: 9, KnowledgeBaseID: 2, SourceType: "text", Title: "two", SourceURI: "test://two"},
	}
	require.NoError(t, db.Create(&documents).Error)

	dataset := rag.EvaluationDataset{Corpus: []rag.EvaluationDocument{{ID: "1"}}}
	require.NoError(t, ValidateRetrievalIdentity(t.Context(), db, 7, account.ID, dataset))
	require.ErrorContains(t, ValidateRetrievalIdentity(t.Context(), db, 8, account.ID, dataset), "评估账号不属于指定 owner")

	dataset.Corpus = append(dataset.Corpus, rag.EvaluationDocument{ID: "2"})
	require.ErrorContains(t, ValidateRetrievalIdentity(t.Context(), db, 7, account.ID, dataset), "不属于 owner")
	dataset.Corpus = append(dataset.Corpus, rag.EvaluationDocument{ID: "999"})
	require.ErrorContains(t, ValidateRetrievalIdentity(t.Context(), db, 7, account.ID, dataset), "不属于 owner")
}

func TestResolveDatabaseDocumentIDsRejectsInvalidAndDuplicateIDs(t *testing.T) {
	_, err := ResolveDatabaseDocumentIDs(rag.EvaluationDataset{Corpus: []rag.EvaluationDocument{{ID: "external-id"}}})
	require.ErrorContains(t, err, "不会自动推测 ID 映射")
	_, err = ResolveDatabaseDocumentIDs(rag.EvaluationDataset{Corpus: []rag.EvaluationDocument{{ID: "1"}, {ID: "1"}}})
	require.ErrorContains(t, err, "重复数据库文档 ID")
}
