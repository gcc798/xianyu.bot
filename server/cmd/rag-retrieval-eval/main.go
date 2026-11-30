// Command rag-retrieval-eval runs a versioned retrieval benchmark against published knowledge indexes.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/gcc798/xianyu.bot/internal/config"
	"github.com/gcc798/xianyu.bot/internal/infra"
	"github.com/gcc798/xianyu.bot/internal/model"
	"github.com/gcc798/xianyu.bot/internal/rag"
)

type evaluationOptions struct {
	datasetPath string
	outputPath  string
	ownerID     uint
	accountID   uint
	productID   uint
	topK        int
	tokenBudget int
	profiles    string
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	var options evaluationOptions
	flag.StringVar(&options.datasetPath, "dataset", "", "版本化评估数据集 JSON 路径")
	flag.StringVar(&options.outputPath, "output", "", "报告 JSON 输出路径；默认写标准输出")
	flag.UintVar(&options.ownerID, "owner-id", 0, "授权数据所有者 ID")
	flag.UintVar(&options.accountID, "account-id", 0, "授权闲鱼账号 ID")
	flag.UintVar(&options.productID, "product-id", 0, "可选授权商品 ID")
	flag.IntVar(&options.topK, "top-k", 10, "每条查询的候选数量")
	flag.IntVar(&options.tokenBudget, "token-budget", 1200, "证据上下文预算")
	flag.StringVar(&options.profiles, "profiles", "hybrid-v1", "逗号分隔的不可变 Retrieval Profile ID")
	flag.Parse()
	if options.datasetPath == "" || options.ownerID == 0 || options.accountID == 0 || options.topK <= 0 || options.tokenBudget <= 0 {
		return errors.New("必须指定 dataset、owner-id、account-id，且 top-k/token-budget 大于零")
	}
	datasetFile, err := os.Open(options.datasetPath)
	if err != nil {
		return fmt.Errorf("打开评估数据集: %w", err)
	}
	defer datasetFile.Close()
	dataset, err := rag.DecodeEvaluationDataset(datasetFile)
	if err != nil {
		return err
	}
	documentIDs, err := resolveDatabaseDocumentIDs(dataset)
	if err != nil {
		return err
	}
	settings, err := config.Load()
	if err != nil {
		return fmt.Errorf("加载服务配置: %w", err)
	}
	db := infra.Postgres(settings.Postgres)
	if db == nil {
		return errors.New("评估运行器必须配置 PostgreSQL")
	}
	sqlDB, err := db.DB()
	if err != nil {
		return err
	}
	defer sqlDB.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	store, closeStore, err := infra.OpenVectorStore(ctx, settings.Vector, db)
	if err != nil {
		return err
	}
	defer closeStore(context.Background())
	retrieval, err := infra.NewRAGRetrievalService(db, store, settings.Embedding)
	if err != nil {
		return err
	}
	profileStore := infra.NewRAGRetrievalProfileStore(db)
	profileIDs := strings.Split(options.profiles, ",")
	profiles := make([]rag.ExperimentProfile, 0, len(profileIDs))
	for _, profileID := range profileIDs {
		profile, err := profileStore.Resolve(ctx, strings.TrimSpace(profileID))
		if err != nil {
			return err
		}
		profiles = append(profiles, rag.ExperimentProfile{ID: profile.ID, Version: profile.Version})
	}
	requestOwnerID, requestAccountID, requestProductID := options.ownerID, options.accountID, options.productID
	report, err := rag.RunRetrievalExperiment(ctx, dataset, profiles, []int{1, 3, 5, 10}, func(ctx context.Context, profile rag.ExperimentProfile, query rag.EvaluationQuery) ([]rag.RankedDocument, error) {
		result, err := retrieval.RankForEvaluation(ctx, infra.RAGRetrievalRequest{
			OwnerID: requestOwnerID, AccountID: requestAccountID, ProductID: requestProductID,
			Query: query.Text, TopK: options.topK, TokenBudget: options.tokenBudget, ProfileID: profile.ID,
		})
		if err != nil {
			return nil, err
		}
		ranking := make([]rag.RankedDocument, 0, len(result.Evidence))
		for _, evidence := range result.Evidence {
			ranking = append(ranking, rag.RankedDocument{DocumentID: fmt.Sprintf("%d", evidence.Source.DocumentID), Score: evidence.Score})
		}
		return ranking, nil
	})
	if err != nil {
		return err
	}
	// Keep this import-use check close to the evaluation identity so reports never masquerade as reviewed production data.
	var account model.Account
	if err := db.WithContext(ctx).Where("id = ? AND owner_id = ?", options.accountID, options.ownerID).Take(&account).Error; err != nil {
		return fmt.Errorf("评估账号不属于指定 owner: %w", err)
	}
	var ownedDocumentCount int64
	if err := db.WithContext(ctx).Table("rag_documents").Where("owner_id = ? AND id IN ?", options.ownerID, documentIDs).Count(&ownedDocumentCount).Error; err != nil {
		return fmt.Errorf("校验评估语料文档归属: %w", err)
	}
	if ownedDocumentCount != int64(len(documentIDs)) {
		return fmt.Errorf("评估语料包含不属于 owner %d 或不存在的数据库文档 ID", options.ownerID)
	}
	encoder := json.NewEncoder(os.Stdout)
	encoder.SetIndent("", "  ")
	if options.outputPath != "" {
		file, err := os.OpenFile(options.outputPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			return fmt.Errorf("创建评估报告: %w", err)
		}
		defer file.Close()
		encoder = json.NewEncoder(file)
		encoder.SetIndent("", "  ")
	}
	return encoder.Encode(report)
}

func resolveDatabaseDocumentIDs(dataset rag.EvaluationDataset) ([]uint, error) {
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
