package rag

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
)

// VectorStoreRegistry 保存进程已配置的向量库实现，业务代码只按 Provider 名称选择。
type VectorStoreRegistry struct {
	mu       sync.RWMutex           // mu 保护启动装配与运行查询之间的并发访问。
	switchMu sync.Mutex             // switchMu 串行完成索引校验和活动 Provider 切换。
	stores   map[string]VectorStore // stores 使用规范化 Provider 名称定位实现。
	active   string
}

// NewVectorStoreRegistry 创建空的 Provider 注册表。
func NewVectorStoreRegistry() *VectorStoreRegistry {
	return &VectorStoreRegistry{stores: make(map[string]VectorStore)}
}

// Register 注册一个 Provider；重复名称或空实现会被拒绝，避免配置静默覆盖。
func (r *VectorStoreRegistry) Register(name string, store VectorStore) error {
	if r == nil {
		return errors.New("VectorStore 注册表未初始化")
	}
	name = strings.ToLower(strings.TrimSpace(name))
	if name == "" || store == nil {
		return errors.New("VectorStore Provider 名称或实现为空")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.stores[name]; exists {
		return fmt.Errorf("%w: VectorStore Provider 已注册: %s", ErrIndexConflict, name)
	}
	r.stores[name] = store
	return nil
}

// Get 返回指定 Provider；调用方可用 ErrProviderUnavailable 识别缺失配置。
func (r *VectorStoreRegistry) Get(name string) (VectorStore, error) {
	if r == nil {
		return nil, errors.New("VectorStore 注册表未初始化")
	}
	name = strings.ToLower(strings.TrimSpace(name))
	r.mu.RLock()
	store, exists := r.stores[name]
	r.mu.RUnlock()
	if !exists {
		return nil, fmt.Errorf("%w: VectorStore Provider 未配置: %s", ErrProviderUnavailable, name)
	}
	return store, nil
}

// Active 返回当前活动 Provider；尚未选择 Provider 时返回 ErrProviderUnavailable。
func (r *VectorStoreRegistry) Active() (string, VectorStore, error) {
	if r == nil {
		return "", nil, errors.New("VectorStore 注册表未初始化")
	}
	r.mu.RLock()
	active := r.active
	store, exists := r.stores[active]
	r.mu.RUnlock()
	if active == "" || !exists {
		return "", nil, fmt.Errorf("%w: 尚未选择活动 VectorStore Provider", ErrProviderUnavailable)
	}
	return active, store, nil
}

// Activate 设置启动时的 Provider；运行期间切换应使用 Switch 先验证索引完整性。
func (r *VectorStoreRegistry) Activate(name string) error {
	if r == nil {
		return errors.New("VectorStore 注册表未初始化")
	}
	name = strings.ToLower(strings.TrimSpace(name))
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.stores[name]; !exists {
		return fmt.Errorf("%w: VectorStore Provider 未配置: %s", ErrProviderUnavailable, name)
	}
	r.active = name
	return nil
}

// Switch 仅在目标健康且两侧均含有预期数量的完整版本时切换 Provider。
func (r *VectorStoreRegistry) Switch(ctx context.Context, name string, index IndexSpec, expectedCount int64) error {
	if r == nil {
		return errors.New("VectorStore 注册表未初始化")
	}
	name = strings.ToLower(strings.TrimSpace(name))
	if expectedCount < 0 || !strings.EqualFold(strings.TrimSpace(index.Provider), name) {
		return invalidRequest("Provider 切换目标或预期索引数量无效")
	}
	if err := index.Validate(); err != nil {
		return err
	}
	r.switchMu.Lock()
	defer r.switchMu.Unlock()
	target, err := r.Get(name)
	if err != nil {
		return err
	}
	if err := target.Health(ctx); err != nil {
		return fmt.Errorf("%w: 检查目标 Provider: %w", ErrProviderUnavailable, err)
	}
	targetCount, err := target.Count(ctx, index)
	if err != nil {
		return err
	}
	if targetCount != expectedCount {
		return fmt.Errorf("%w: 目标 Provider 索引不完整，预期 %d，实际 %d", ErrIndexConflict, expectedCount, targetCount)
	}

	r.mu.RLock()
	active := r.active
	current := r.stores[active]
	r.mu.RUnlock()
	if active != "" && active != name {
		currentIndex := index
		currentIndex.Provider = active
		if err := current.Health(ctx); err != nil {
			return fmt.Errorf("%w: 检查当前 Provider: %w", ErrProviderUnavailable, err)
		}
		currentCount, err := current.Count(ctx, currentIndex)
		if err != nil {
			return err
		}
		if currentCount != expectedCount {
			return fmt.Errorf("%w: 当前 Provider 索引数量不符，预期 %d，实际 %d", ErrIndexConflict, expectedCount, currentCount)
		}
	}
	r.mu.Lock()
	r.active = name
	r.mu.Unlock()
	return nil
}
