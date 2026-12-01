package main

import (
	"testing"

	"github.com/gcc798/xianyu.bot/internal/rag"
	"github.com/gcc798/xianyu.bot/internal/rag/evaluation"
	"github.com/stretchr/testify/require"
)

func TestResolveDatabaseDocumentIDs(t *testing.T) {
	dataset := rag.EvaluationDataset{Corpus: []rag.EvaluationDocument{{ID: "12"}, {ID: "34"}}}
	ids, err := evaluation.ResolveDatabaseDocumentIDs(dataset)
	require.NoError(t, err)
	require.Equal(t, []uint{12, 34}, ids)

	dataset.Corpus[0].ID = "return-policy"
	_, err = evaluation.ResolveDatabaseDocumentIDs(dataset)
	require.ErrorContains(t, err, "不会自动推测 ID 映射")
}

func TestResolveDatabaseDocumentIDsRejectsDuplicates(t *testing.T) {
	dataset := rag.EvaluationDataset{Corpus: []rag.EvaluationDocument{{ID: "12"}, {ID: "12"}}}
	_, err := evaluation.ResolveDatabaseDocumentIDs(dataset)
	require.ErrorContains(t, err, "重复数据库文档 ID")
}
