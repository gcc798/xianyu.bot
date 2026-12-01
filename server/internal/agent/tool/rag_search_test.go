package agenttool

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/gcc798/xianyu.bot/internal/rag"
	ragretrieval "github.com/gcc798/xianyu.bot/internal/rag/retrieval"
	"github.com/stretchr/testify/require"
)

func TestRAGSearchUsesRunOwnerAndFixedBudget(t *testing.T) {
	var ownerID, accountID, productID uint
	var query string
	var topK, tokenBudget int
	search := NewRAGSearch(func(_ context.Context, owner, account, product uint, text string, limit, budget int) (ragretrieval.RAGRetrievalResult, error) {
		ownerID, accountID, productID, query, topK, tokenBudget = owner, account, product, text, limit, budget
		return ragretrieval.RAGRetrievalResult{Status: "ok", AnswerStatus: "unavailable", Evidence: []rag.Evidence{}}, nil
	})

	output, err := search.Invoke(t.Context(), Scope{OwnerID: 12}, json.RawMessage(`{"accountId":23,"productId":34,"query":"退货规则"}`))
	require.NoError(t, err)
	require.JSONEq(t, `{"status":"ok","answerStatus":"unavailable","evidence":[],"indexVersionIds":null,"profileId":"","profileVersion":"","retrievalRunId":"","rewrittenQueries":null,"degradations":null,"embeddingModel":"","timingsMs":null}`, output)
	require.Equal(t, uint(12), ownerID)
	require.Equal(t, uint(23), accountID)
	require.Equal(t, uint(34), productID)
	require.Equal(t, "退货规则", query)
	require.Equal(t, 8, topK)
	require.Equal(t, 2400, tokenBudget)
	require.True(t, search.Definition().ReadOnly)
	require.False(t, search.Definition().RequiresApproval)
}
