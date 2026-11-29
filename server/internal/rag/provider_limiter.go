package rag

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"golang.org/x/sync/semaphore"
)

// ProviderLimiter 按 Provider 名称隔离并发配额，避免慢速外部服务耗尽 Worker 资源。
type ProviderLimiter struct {
	limits map[string]*semaphore.Weighted // limits 保存配置中明确启用的 Provider 并发配额。
}

// NewProviderLimiter 校验并创建 Provider 并发限制；名称为空或并发不为正时拒绝启动。
func NewProviderLimiter(concurrency map[string]int) (*ProviderLimiter, error) {
	if len(concurrency) == 0 {
		return nil, errors.New("Provider 并发配置不能为空")
	}
	limits := make(map[string]*semaphore.Weighted, len(concurrency))
	for name, limit := range concurrency {
		name = strings.TrimSpace(name)
		if name == "" || limit <= 0 {
			return nil, errors.New("Provider 名称不能为空且并发数必须大于零")
		}
		if _, exists := limits[name]; exists {
			return nil, fmt.Errorf("Provider 并发配置重复: %s", name)
		}
		limits[name] = semaphore.NewWeighted(int64(limit))
	}
	return &ProviderLimiter{limits: limits}, nil
}

// Run 在指定 Provider 配额内执行调用；等待期间响应上下文取消，并始终归还配额。
func (l *ProviderLimiter) Run(ctx context.Context, provider string, call func(context.Context) error) error {
	if l == nil || call == nil {
		return errors.New("Provider 限流器或调用未初始化")
	}
	limit, exists := l.limits[strings.TrimSpace(provider)]
	if !exists {
		return fmt.Errorf("未配置 Provider 并发限制: %s", provider)
	}
	if err := limit.Acquire(ctx, 1); err != nil {
		return fmt.Errorf("等待 Provider 并发配额: %w", err)
	}
	defer limit.Release(1)
	return call(ctx)
}
