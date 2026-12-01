package evaluation

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/gcc798/xianyu.bot/internal/model"
	"github.com/gcc798/xianyu.bot/internal/rag"
	"github.com/gcc798/xianyu.bot/internal/rag/retrieval"
	"github.com/gcc798/xianyu.bot/internal/rag/store"
	"gorm.io/gorm"
)

// RetrievalOptions 保存一次授权检索基准的身份、候选和证据预算。
type RetrievalOptions struct {
	OwnerID     uint   // OwnerID 是评估数据所有者。
	AccountID   uint   // AccountID 是检索授权账号。
	ProductID   uint   // ProductID 是可选的检索授权商品。
	TopK        int    // TopK 是单条查询的候选数量。
	TokenBudget int    // TokenBudget 是证据上下文预算。
	ProfileIDs  string // ProfileIDs 是逗号分隔的不可变 Retrieval Profile ID。
}

// RunRetrievalBenchmark 解析 Profile 并运行固定 K 的授权检索评估。
func RunRetrievalBenchmark(
	ctx context.Context,
	dataset rag.EvaluationDataset,
	options RetrievalOptions,
	retriever *retrieval.RAGRetrievalService,
	profiles *store.RAGRetrievalProfileStore,
) (rag.ExperimentReport, error) {
	if retriever == nil || profiles == nil || options.TopK <= 0 || options.TokenBudget <= 0 {
		return rag.ExperimentReport{}, errors.New("检索评估缺少检索服务、Profile 存储或有效预算")
	}
	profileIDs := strings.Split(options.ProfileIDs, ",")
	resolved := make([]rag.ExperimentProfile, 0, len(profileIDs))
	for _, profileID := range profileIDs {
		profile, err := profiles.Resolve(ctx, strings.TrimSpace(profileID))
		if err != nil {
			return rag.ExperimentReport{}, err
		}
		resolved = append(resolved, rag.ExperimentProfile{ID: profile.ID, Version: profile.Version})
	}
	return rag.RunRetrievalExperiment(ctx, dataset, resolved, []int{1, 3, 5, 10}, func(ctx context.Context, profile rag.ExperimentProfile, query rag.EvaluationQuery) ([]rag.RankedDocument, error) {
		result, err := retriever.RankForEvaluation(ctx, retrieval.RAGRetrievalRequest{
			OwnerID: options.OwnerID, AccountID: options.AccountID, ProductID: options.ProductID,
			Query: query.Text, TopK: options.TopK, TokenBudget: options.TokenBudget, ProfileID: profile.ID,
		})
		if err != nil {
			return nil, err
		}
		return rag.RankEvidence(result.Evidence), nil
	})
}

// ResolveDatabaseDocumentIDs 要求每个语料 ID 都唯一对应一个数据库文档 ID。
func ResolveDatabaseDocumentIDs(dataset rag.EvaluationDataset) ([]uint, error) {
	documentIDs := make([]uint, 0, len(dataset.Corpus))
	seen := make(map[uint]struct{}, len(dataset.Corpus))
	for _, document := range dataset.Corpus {
		id, err := strconv.ParseUint(document.ID, 10, 64)
		if err != nil || id == 0 || uint64(uint(id)) != id {
			return nil, fmt.Errorf("语料 ID %q 必须是数据库 rag_documents.id；评估结果不会自动推测 ID 映射", document.ID)
		}
		databaseID := uint(id)
		if _, exists := seen[databaseID]; exists {
			return nil, fmt.Errorf("评估语料重复数据库文档 ID %d", databaseID)
		}
		seen[databaseID] = struct{}{}
		documentIDs = append(documentIDs, databaseID)
	}
	return documentIDs, nil
}

// ValidateRetrievalIdentity 在评估前校验账号和完整语料均属于指定 owner。
func ValidateRetrievalIdentity(ctx context.Context, db *gorm.DB, ownerID, accountID uint, dataset rag.EvaluationDataset) error {
	if db == nil || ownerID == 0 || accountID == 0 {
		return errors.New("评估身份校验缺少数据库、owner 或账号")
	}
	documentIDs, err := ResolveDatabaseDocumentIDs(dataset)
	if err != nil {
		return err
	}
	var account model.Account
	if err := db.WithContext(ctx).Where("id = ? AND owner_id = ?", accountID, ownerID).Take(&account).Error; err != nil {
		return fmt.Errorf("评估账号不属于指定 owner: %w", err)
	}
	var ownedDocumentCount int64
	if err := db.WithContext(ctx).Table("rag_documents").Where("owner_id = ? AND id IN ?", ownerID, documentIDs).Count(&ownedDocumentCount).Error; err != nil {
		return fmt.Errorf("校验评估语料文档归属: %w", err)
	}
	if ownedDocumentCount != int64(len(documentIDs)) {
		return fmt.Errorf("评估语料包含不属于 owner %d 或不存在的数据库文档 ID", ownerID)
	}
	return nil
}
