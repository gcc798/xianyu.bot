package infra

import (
	"context"
	"errors"
	"fmt"
	"math"
	"regexp"
	"strings"

	"github.com/gcc798/xianyu.bot/internal/model"
	"github.com/gcc798/xianyu.bot/internal/rag"
	"gorm.io/gorm"
)

var ragProfileIDPattern = regexp.MustCompile(`^[a-z][a-z0-9-]{1,99}$`)

// RAGRetrievalProfileStore 读取和追加不可变检索策略快照。
type RAGRetrievalProfileStore struct {
	db *gorm.DB
}

// NewRAGRetrievalProfileStore 创建检索策略存储。
func NewRAGRetrievalProfileStore(db *gorm.DB) *RAGRetrievalProfileStore {
	return &RAGRetrievalProfileStore{db: db}
}

// List 返回数据库中已登记且可明确选择的检索策略。
func (s *RAGRetrievalProfileStore) List(ctx context.Context) ([]model.RAGRetrievalProfile, error) {
	var profiles []model.RAGRetrievalProfile
	if err := s.db.WithContext(ctx).Order("id").Find(&profiles).Error; err != nil {
		return nil, fmt.Errorf("查询 RAG Retrieval Profile: %w", err)
	}
	return profiles, nil
}

// Resolve 读取指定的不可变策略；空标识使用迁移中固定的 hybrid-v1 基线。
func (s *RAGRetrievalProfileStore) Resolve(ctx context.Context, id string) (rag.RetrievalProfile, error) {
	if strings.TrimSpace(id) == "" {
		id = "hybrid-v1"
	}
	var profile model.RAGRetrievalProfile
	if err := s.db.WithContext(ctx).Where("id = ?", id).First(&profile).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return rag.RetrievalProfile{}, errors.New("未知 RAG Retrieval Profile")
		}
		return rag.RetrievalProfile{}, fmt.Errorf("读取 RAG Retrieval Profile: %w", err)
	}
	return rag.RetrievalProfile{
		ID: profile.ID, Version: profile.Version, RRFConstant: profile.RRFConstant,
		RewriteQueries: profile.RewriteQueries, ExpandParents: profile.ExpandParents, Rerank: profile.Rerank,
	}, nil
}

// Create 追加一个新的实验策略快照，不允许覆盖已有配置 ID。
func (s *RAGRetrievalProfileStore) Create(ctx context.Context, profile model.RAGRetrievalProfile) (model.RAGRetrievalProfile, error) {
	profile.ID = strings.TrimSpace(profile.ID)
	profile.Version = strings.TrimSpace(profile.Version)
	if !ragProfileIDPattern.MatchString(profile.ID) || profile.Version == "" || len(profile.Version) > 64 ||
		math.IsNaN(profile.RRFConstant) || math.IsInf(profile.RRFConstant, 0) || profile.RRFConstant < 1 || profile.RRFConstant > 1000 {
		return model.RAGRetrievalProfile{}, rag.ErrInvalidRequest
	}
	if err := s.db.WithContext(ctx).Create(&profile).Error; err != nil {
		return model.RAGRetrievalProfile{}, fmt.Errorf("保存 RAG Retrieval Profile: %w", err)
	}
	return profile, nil
}
