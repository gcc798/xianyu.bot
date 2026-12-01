// Command rag-retrieval-eval 使用已发布知识索引运行版本化检索基准测试。
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/gcc798/xianyu.bot/internal/config"
	"github.com/gcc798/xianyu.bot/internal/infra"
	"github.com/gcc798/xianyu.bot/internal/rag"
	"github.com/gcc798/xianyu.bot/internal/rag/evaluation"
	ragretrieval "github.com/gcc798/xianyu.bot/internal/rag/retrieval"
	ragstore "github.com/gcc798/xianyu.bot/internal/rag/store"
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
	// 1：解析评估范围和预算参数，拒绝缺少数据集或无效检索范围的运行。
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
	// 2：读取版本化数据集和运行配置，并验证评估账号与所有者范围。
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
	if err := evaluation.ValidateRetrievalIdentity(ctx, db, options.ownerID, options.accountID, dataset); err != nil {
		return err
	}
	// 3：初始化向量检索依赖并执行指定 Profile 的基准评估。
	store, closeStore, err := infra.OpenVectorStore(ctx, settings.Vector, db)
	if err != nil {
		return err
	}
	defer closeStore(context.Background())
	embedder, err := infra.NewEmbeddingClient(settings.Embedding)
	if err != nil {
		return err
	}
	retrieval, err := ragretrieval.NewRAGRetrievalService(db, store, settings.Embedding, embedder)
	if err != nil {
		return err
	}
	profileStore := ragstore.NewRAGRetrievalProfileStore(db)
	report, err := evaluation.RunRetrievalBenchmark(ctx, dataset, evaluation.RetrievalOptions{
		OwnerID: options.ownerID, AccountID: options.accountID, ProductID: options.productID,
		TopK: options.topK, TokenBudget: options.tokenBudget, ProfileIDs: options.profiles,
	}, retrieval, profileStore)
	if err != nil {
		return err
	}
	// 4：将评估报告编码到标准输出，或以独占创建方式写入指定文件。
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
