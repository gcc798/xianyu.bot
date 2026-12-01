package agenttool

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/eino-contrib/jsonschema"
	ragretrieval "github.com/gcc798/xianyu.bot/internal/rag/retrieval"
)

type ragSearchInput struct {
	AccountID uint   `json:"accountId" jsonschema_description:"当前用户拥有的闲鱼账号 ID"`
	ProductID uint   `json:"productId,omitempty" jsonschema_description:"可选的当前账号商品 ID"`
	Query     string `json:"query" jsonschema_description:"买家或运营人员提出的问题"`
}

type ragSearchTool struct {
	search func(context.Context, uint, uint, uint, string, int, int) (ragretrieval.RAGRetrievalResult, error)
}

// NewRAGSearch 创建复用管理端权限解析的只读知识检索工具。
func NewRAGSearch(search func(context.Context, uint, uint, uint, string, int, int) (ragretrieval.RAGRetrievalResult, error)) Tool {
	return &ragSearchTool{search: search}
}

// Definition 返回客服与运营 Agent 共用的受限检索工具定义。
func (*ragSearchTool) Definition() Definition {
	return Definition{
		Code: "rag_search", Name: "检索知识库",
		Description: "查询指定闲鱼账号及可选商品的已发布知识，只返回检索证据；实时订单、库存、物流和账号状态必须使用对应业务工具。",
		Source:      "local", Parameters: jsonschema.Reflect(ragSearchInput{}), ReadOnly: true,
		Timeout: 20 * time.Second, BudgetClass: BudgetSearch,
	}
}

// Invoke 使用当前运行 owner 检索知识，并在服务不可用时返回安全错误。
func (t *ragSearchTool) Invoke(ctx context.Context, scope Scope, arguments json.RawMessage) (string, error) {
	var input ragSearchInput
	if scope.OwnerID == 0 || t.search == nil || json.Unmarshal(arguments, &input) != nil || input.AccountID == 0 || input.Query == "" {
		return "", &ExecutionError{Code: "invalid_arguments", Message: "知识检索参数无效", Cause: errors.New("owner、账号或查询内容缺失")}
	}
	result, err := t.search(ctx, scope.OwnerID, input.AccountID, input.ProductID, input.Query, 8, 2400)
	if err != nil {
		return "", &ExecutionError{Code: "knowledge_unavailable", Message: "知识检索暂时不可用", Cause: err}
	}
	encoded, err := json.Marshal(result)
	if err != nil {
		return "", &ExecutionError{Code: "invalid_result", Message: "知识检索结果不可用", Cause: err}
	}
	return string(encoded), nil
}
