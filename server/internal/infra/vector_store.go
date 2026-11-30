package infra

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/gcc798/xianyu.bot/internal/config"
	"github.com/gcc798/xianyu.bot/internal/rag"
	"gorm.io/gorm"
)

// OpenVectorStore 按进程配置创建、注册并检查唯一启用的向量库 Provider。
func OpenVectorStore(ctx context.Context, settings config.Vector, db *gorm.DB) (rag.VectorStore, func(context.Context) error, error) {
	provider := strings.ToLower(strings.TrimSpace(settings.Provider))
	registry := rag.NewVectorStoreRegistry()
	closeStore := func(context.Context) error { return nil }

	var store rag.VectorStore
	switch provider {
	case pgVectorProvider:
		store = NewPGVectorStore(db)
	case milvusProvider:
		milvus, err := OpenMilvusVectorStore(ctx, settings.MilvusAddress, settings.MilvusAPIKey)
		if err != nil {
			return nil, nil, err
		}
		store = milvus
		closeStore = milvus.Close
	default:
		return nil, nil, fmt.Errorf("不支持的 VectorStore Provider: %q", settings.Provider)
	}

	if err := registry.Register(provider, store); err != nil {
		return nil, nil, errors.Join(err, closeStore(ctx))
	}
	if err := registry.Activate(provider); err != nil {
		return nil, nil, errors.Join(err, closeStore(ctx))
	}
	_, store, err := registry.Active()
	if err != nil {
		return nil, nil, errors.Join(err, closeStore(ctx))
	}
	if err := store.Health(ctx); err != nil {
		return nil, nil, errors.Join(fmt.Errorf("检查 VectorStore %s 健康状态: %w", provider, err), closeStore(ctx))
	}
	return store, closeStore, nil
}
