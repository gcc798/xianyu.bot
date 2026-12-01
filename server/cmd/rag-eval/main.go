// Command rag-eval 对 OpenAI Compatible Embedding 服务执行可复现的基础能力和吞吐验证。
package main

import (
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/gcc798/xianyu.bot/internal/rag/evaluation"
)

func main() {
	if err := evaluation.Run(parseFlags()); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func parseFlags() evaluation.EmbeddingOptions {
	var options evaluation.EmbeddingOptions
	flag.StringVar(&options.BaseURL, "base-url", "http://localhost:11434/v1", "OpenAI Compatible API Base URL")
	flag.StringVar(&options.APIKey, "api-key", "ollama", "API Key")
	flag.StringVar(&options.Models, "models", "qwen3-embedding:0.6b,bge-m3", "逗号分隔的 Embedding 模型")
	flag.IntVar(&options.Dimensions, "dimensions", 1024, "期望向量维度")
	flag.IntVar(&options.BatchSize, "batch-size", 32, "单次批量文本数量")
	flag.IntVar(&options.Concurrency, "concurrency", 2, "并发请求数")
	flag.IntVar(&options.Requests, "requests", 4, "吞吐测试总请求数")
	flag.DurationVar(&options.Timeout, "timeout", 10*time.Minute, "完整验证超时")
	flag.StringVar(&options.Output, "output", "", "可选 JSON 报告输出路径")
	flag.StringVar(&options.Dataset, "dataset", "", "可选统一评估数据 JSON 路径")
	flag.Parse()
	return options
}
