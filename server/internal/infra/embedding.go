// Package infra 实现数据库、向量存储、文件存储和模型客户端等基础设施适配。
package infra

import (
	"context"
	"fmt"
	"time"

	openaiembedding "github.com/cloudwego/eino-ext/components/embedding/openai"
	"github.com/cloudwego/eino/components/embedding"
	"github.com/gcc798/xianyu.bot/internal/config"
)

// NewEmbeddingClient 根据进程配置初始化 OpenAI-compatible Embedding 客户端。
func NewEmbeddingClient(settings config.Embedding) (embedding.Embedder, error) {
	if settings.BaseURL == "" || settings.Model == "" || settings.Dimensions <= 0 || settings.TimeoutSeconds <= 0 {
		return nil, fmt.Errorf("Embedding 配置缺少地址、模型、维度或超时")
	}
	encodingFormat := openaiembedding.EmbeddingEncodingFormatFloat
	client, err := openaiembedding.NewEmbedder(context.Background(), &openaiembedding.EmbeddingConfig{
		BaseURL: settings.BaseURL, APIKey: settings.APIKey, Model: settings.Model,
		Dimensions: new(settings.Dimensions), EncodingFormat: &encodingFormat,
		Timeout: time.Duration(settings.TimeoutSeconds) * time.Second,
	})
	if err != nil {
		return nil, fmt.Errorf("创建 Embedding Provider: %w", err)
	}
	return client, nil
}
