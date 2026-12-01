package agent

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/cloudwego/eino/schema"
	"github.com/gcc798/xianyu.bot/internal/model"
	xyRequest "github.com/gcc798/xianyu.bot/internal/model/request"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/minio/minio-go/v7"
	"go.uber.org/zap"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type telegramDialogResult struct {
	ID            int64      `json:"telegram_id"`
	AccessHash    *int64     `json:"access_hash"`
	Name          string     `json:"name"`
	Username      string     `json:"username"`
	DialogType    string     `json:"dialog_type"`
	MemberCount   *int       `json:"member_count"`
	IsChannel     bool       `json:"is_channel"`
	IsGroup       bool       `json:"is_group"`
	IsMegagroup   bool       `json:"is_megagroup"`
	IsBroadcast   bool       `json:"is_broadcast"`
	IsArchived    bool       `json:"is_archived"`
	IsMuted       bool       `json:"is_muted"`
	UnreadCount   int        `json:"unread_count"`
	LastMessageID *int64     `json:"last_message_id"`
	LastMessageAt *time.Time `json:"last_message_at"`
	LastReadID    *int64     `json:"last_read_message_id"`
	Status        string     `json:"status"`
	IsCreator     bool       `json:"is_creator"`
}

type telegramMessageResult struct {
	ID   int64 `json:"id"`
	File *struct {
		Name     string `json:"name"`
		Size     int64  `json:"size"`
		MIMEType string `json:"mime_type"`
	} `json:"file"`
}

type telegramMessagesResult struct {
	Status string `json:"status"`
	Data   struct {
		Messages []telegramMessageResult `json:"messages"`
	} `json:"data"`
}

var adultTelegramSourcePattern = regexp.MustCompile(`成人|色情|情色|成人视频|裸聊|裸舞|裸播|裸照|约炮|炮友|一夜情|援交|福利姬|福利视频|福利资源|熟女|少妇|人妻|萝莉|乱伦|母狗|调教|换妻|群交|迷奸|强奸|自拍偷拍|国产自拍|鲍鱼资源|草榴|杏吧|色花堂|海角社区|stripchat|onlyfans|pornhub|xvideos|xhamster|redtube|18禁|无码|有码|av女优|\b(porn|xxx|nsfw|jav)\b`)

// ListTelegramSources 返回当前用户可用的 Telegram 来源。
func (s *ResourceCatalog) ListTelegramSources(ctx context.Context) ([]model.TelegramDialog, error) {
	sources := make([]model.TelegramDialog, 0)
	adultMode, adultIDs, err := s.telegramAdultSettings(ctx, s.db)
	if err != nil {
		return nil, err
	}
	err = s.db.WithContext(ctx).Where("status = ? AND resource_compliance_status = ? AND (is_group OR is_broadcast)", "normal", "allowed").Order("last_message_at DESC NULLS LAST, name").Find(&sources).Error
	if err != nil {
		return nil, err
	}
	return filterTelegramSources(sources, adultMode, adultIDs), nil
}

func (s *ResourceCatalog) telegramAdultSettings(ctx context.Context, db *gorm.DB) (bool, map[int64]bool, error) {
	var settings []struct {
		Key   string
		Value string
	}
	if err := db.WithContext(ctx).Table("tg_settings").Where("key IN ?", []string{"adult_mode", "adult_dialog_ids"}).Find(&settings).Error; err != nil {
		return false, nil, err
	}
	values := make(map[string]string, len(settings))
	for _, setting := range settings {
		values[setting.Key] = setting.Value
	}
	if values["adult_mode"] == "true" {
		return true, nil, nil
	}
	var configuredIDs []int64
	if value := values["adult_dialog_ids"]; value != "" {
		if err := json.Unmarshal([]byte(value), &configuredIDs); err != nil {
			return false, nil, errors.New("Telegram 来源合规配置无效")
		}
	}
	adultIDs := make(map[int64]bool, len(configuredIDs))
	for _, id := range configuredIDs {
		adultIDs[id] = true
	}
	return false, adultIDs, nil
}

func filterTelegramSources(sources []model.TelegramDialog, adultMode bool, adultIDs map[int64]bool) []model.TelegramDialog {
	if adultMode {
		return sources
	}
	filtered := sources[:0]
	for _, source := range sources {
		if adultIDs[int64(source.ID)] || adultTelegramSourcePattern.MatchString(strings.ToLower(source.Name+" "+source.Username)) {
			continue
		}
		filtered = append(filtered, source)
	}
	return filtered
}

// TelegramResourceOptions 返回批量采集的文件类型和大小限制。
func (s *ResourceCatalog) TelegramResourceOptions() model.TelegramResourceOptions {
	return model.TelegramResourceOptions{
		FileTypes:   []string{"pdf", "md", "txt", "csv", "json", "xml", "epub", "mobi", "doc", "docx", "xls", "xlsx", "ppt", "pptx", "rtf", "odt", "ods", "odp", "jpg", "jpeg", "png", "webp", "mp4", "webm", "mov", "m4v", "mp3", "m4a", "wav", "ogg", "zip"},
		MaxFileSize: 200 * 1024 * 1024,
	}
}

type telegramToolFailure struct {
	Code              string `json:"code"`
	Message           string `json:"message"`
	Retryable         bool   `json:"retryable"`
	RetryAfterSeconds int64  `json:"retryAfterSeconds"`
}

var telegramURLPattern = regexp.MustCompile(`https?://[^\s"'<>]+`)
var telegramSecretPattern = regexp.MustCompile(`(?i)\b(api[_-]?hash|api[_-]?key|access[_-]?token|authorization|token|secret|password|signature)(\s*[:=]\s*)[^\s,;]+`)

// SyncTelegramSources 从 Telegram MCP 同步来源目录。
func (s *ResourceCatalog) SyncTelegramSources(ctx context.Context) ([]model.TelegramDialog, error) {
	registry := s.telegramRegistry()
	cached, exists := registry.catalogTool("telegram__dialog_list")
	if !exists {
		return nil, errors.New("Telegram MCP 未提供 dialog_list")
	}
	// 1：先完整读取分页目录，再同步到本地；避免远程 I/O 持有数据库事务。
	dialogs, err := fetchTelegramSourceDialogs(ctx, registry, cached)
	if err != nil {
		return nil, err
	}
	if err := s.persistTelegramSourceDialogs(ctx, dialogs); err != nil {
		return nil, err
	}
	return s.ListTelegramSources(ctx)
}

// fetchTelegramSourceDialogs 按 MCP 分页读取来源目录，直到总量满足或服务端返回空页。
func fetchTelegramSourceDialogs(ctx context.Context, registry *MCPRegistry, cached mcpCatalogTool) ([]telegramDialogResult, error) {
	var response struct {
		Data struct {
			Dialogs []telegramDialogResult `json:"dialogs"`
			Total   int                    `json:"total"`
		} `json:"data"`
	}
	for page := 1; ; page++ {
		requestContext, cancel := context.WithTimeout(ctx, time.Duration(cached.Server.RequestTimeoutSeconds)*time.Second)
		result, callErr := registry.CallMCPTool(requestContext, 0, cached.Server.Code, mcp.CallToolRequest{Params: mcp.CallToolParams{
			Name: cached.Remote.Name, Arguments: map[string]any{"page": page, "page_size": 100, "kind": ""},
		}})
		cancel()
		if callErr != nil || result == nil || result.IsError {
			return nil, errors.New("Telegram 来源列表读取失败")
		}
		payload, marshalErr := json.Marshal(mcpToolResultValue(result))
		if marshalErr != nil {
			return nil, fmt.Errorf("编码 Telegram 来源响应: %w", marshalErr)
		}
		var pageResult struct {
			Status string `json:"status"`
			Data   struct {
				Dialogs []telegramDialogResult `json:"dialogs"`
				Total   int                    `json:"total"`
			} `json:"data"`
		}
		if err := json.Unmarshal(payload, &pageResult); err != nil || pageResult.Status != "success" {
			return nil, errors.New("Telegram 来源列表响应无效")
		}
		response.Data.Dialogs = append(response.Data.Dialogs, pageResult.Data.Dialogs...)
		response.Data.Total = pageResult.Data.Total
		if len(pageResult.Data.Dialogs) == 0 || page*100 >= response.Data.Total {
			break
		}
	}
	return response.Data.Dialogs, nil
}

// persistTelegramSourceDialogs 将有效来源映射为本地记录，并按 Telegram ID 幂等更新。
func (s *ResourceCatalog) persistTelegramSourceDialogs(ctx context.Context, dialogs []telegramDialogResult) error {
	now := time.Now()
	for _, item := range dialogs {
		if item.ID == 0 || strings.TrimSpace(item.Name) == "" {
			continue
		}
		source := model.TelegramDialog{
			TelegramID: item.ID, AccessHash: item.AccessHash, Name: item.Name, Username: item.Username,
			DialogType: item.DialogType, MemberCount: item.MemberCount, IsChannel: item.IsChannel,
			IsGroup: item.IsGroup, IsMegagroup: item.IsMegagroup, IsBroadcast: item.IsBroadcast,
			IsArchived: item.IsArchived, IsMuted: item.IsMuted, UnreadCount: item.UnreadCount,
			LastMessageID: item.LastMessageID, LastMessageAt: item.LastMessageAt, LastReadMessageID: item.LastReadID,
			Status: item.Status, IsCreator: item.IsCreator, ResourceComplianceStatus: "allowed",
			CreatedAt: now, UpdatedAt: now,
		}
		if err := s.db.WithContext(ctx).Clauses(clause.OnConflict{
			Columns: []clause.Column{{Name: "telegram_id"}},
			DoUpdates: clause.AssignmentColumns([]string{
				"access_hash", "name", "username", "dialog_type", "member_count", "is_channel", "is_group",
				"is_megagroup", "is_broadcast", "is_archived", "is_muted", "unread_count", "last_message_id",
				"last_message_at", "last_read_message_id", "status", "is_creator", "updated_at",
			}),
		}).Create(&source).Error; err != nil {
			return fmt.Errorf("保存 Telegram 来源: %w", err)
		}
	}
	return nil
}

// CreateTelegramTask 校验权限范围并创建 Telegram 批量采集任务。
func (s *ResourceCatalog) CreateTelegramTask(ctx context.Context, ownerID uint, input xyRequest.CreateTelegramResourceTask) (model.TelegramResourceTask, error) {
	if ownerID == 0 || strings.TrimSpace(input.Keyword) == "" || input.MaxDownloads < 1 || input.MaxDownloads > 100 || !slices.Contains([]string{"smart", "all", "manual"}, input.SourceMode) {
		return model.TelegramResourceTask{}, errors.New("Telegram 采集任务参数无效")
	}
	input.Keyword = strings.TrimSpace(input.Keyword)
	input.FileTypes = uniqueStrings(input.FileTypes)
	allowedTypes := s.TelegramResourceOptions().FileTypes
	for _, fileType := range input.FileTypes {
		if !slices.Contains(allowedTypes, fileType) {
			return model.TelegramResourceTask{}, errors.New("文件类型无效")
		}
	}
	slices.Sort(input.SourceDialogIDs)
	input.SourceDialogIDs = slices.Compact(input.SourceDialogIDs)
	if input.SourceMode == "manual" && len(input.SourceDialogIDs) == 0 {
		return model.TelegramResourceTask{}, errors.New("手动模式至少选择一个来源")
	}
	strategy := "pending"
	if input.SourceMode == "all" {
		strategy = "all"
	}
	if input.SourceMode == "manual" {
		strategy = "manual"
	}
	task := model.TelegramResourceTask{
		OwnerID: ownerID, Keyword: input.Keyword, MaxDownloads: input.MaxDownloads,
		SourceMode: input.SourceMode, SourceStrategy: strategy, SourceDialogIDs: input.SourceDialogIDs,
		FileTypes: input.FileTypes, Status: "queued",
	}
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if input.SourceMode == "manual" {
			adultMode, adultIDs, err := s.telegramAdultSettings(ctx, tx)
			if err != nil {
				return err
			}
			var selected []model.TelegramDialog
			if err := tx.Where("id IN ? AND status = ? AND resource_compliance_status = ? AND (is_group OR is_broadcast)", input.SourceDialogIDs, "normal", "allowed").Find(&selected).Error; err != nil {
				return err
			}
			if len(filterTelegramSources(selected, adultMode, adultIDs)) != len(input.SourceDialogIDs) {
				return errors.New("选择的 Telegram 来源不可用")
			}
		}
		return tx.Create(&task).Error
	})
	return task, err
}

// ListTelegramTasks 按所有者分页查询 Telegram 采集任务。
func (s *ResourceCatalog) ListTelegramTasks(ctx context.Context, ownerID uint, input xyRequest.ResourceTaskSearch) ([]model.TelegramResourceTask, int64, error) {
	if ownerID == 0 {
		return nil, 0, errors.New("用户未登录")
	}
	db := s.db.WithContext(ctx).Model(&model.TelegramResourceTask{}).Where("owner_id = ?", ownerID)
	if input.State != "" {
		db = db.Where("status = ?", input.State)
	}
	var total int64
	if err := db.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	tasks := make([]model.TelegramResourceTask, 0)
	err := db.Scopes(input.Paginate()).Order("id DESC").Find(&tasks).Error
	return tasks, total, err
}

// CancelTelegramTask 取消所有者名下的 Telegram 采集任务。
func (s *ResourceCatalog) CancelTelegramTask(ctx context.Context, ownerID, taskID uint) (model.TelegramResourceTask, error) {
	if ownerID == 0 || taskID == 0 {
		return model.TelegramResourceTask{}, errors.New("任务 ID 无效")
	}
	var task model.TelegramResourceTask
	if err := s.db.WithContext(ctx).Where("id = ? AND owner_id = ?", taskID, ownerID).First(&task).Error; err != nil {
		return task, err
	}
	if task.Status == "queued" {
		task.Status, task.SourceStrategy = "cancelled", "cancelled"
		completedAt := time.Now()
		task.CompletedAt = &completedAt
		return task, s.db.WithContext(ctx).Model(&task).Updates(map[string]any{"status": task.Status, "source_strategy": task.SourceStrategy, "completed_at": task.CompletedAt}).Error
	}
	if task.Status != "running" {
		return model.TelegramResourceTask{}, errors.New("任务当前不能取消")
	}
	if err := s.db.WithContext(ctx).Model(&task).Update("cancel_requested", true).Error; err != nil {
		return model.TelegramResourceTask{}, err
	}
	task.CancelRequested = true
	return task, nil
}

// StartTelegramTasks 恢复并执行持久化队列中的采集任务。
func (s *ResourceCatalog) StartTelegramTasks(ctx context.Context) {
	go func() {
		for {
			err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
				if err := tx.Model(&model.TelegramResourceTask{}).Where("status = ? AND cancel_requested", "running").Updates(map[string]any{"status": "cancelled", "completed_at": time.Now()}).Error; err != nil {
					return err
				}
				return tx.Model(&model.TelegramResourceTask{}).Where("status = ? AND NOT cancel_requested", "running").Updates(map[string]any{"status": "queued", "started_at": nil, "files_found": 0, "files_completed": 0}).Error
			})
			if err == nil {
				break
			}
			zap.L().Error("恢复 Telegram 采集队列失败", zap.Error(err))
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Second):
			}
		}
		for {
			var task model.TelegramResourceTask
			err := s.db.WithContext(ctx).Where("status = ?", "queued").Order("id").Limit(1).Find(&task).Error
			if err != nil {
				zap.L().Error("查询 Telegram 采集队列失败", zap.Error(err))
			} else if task.ID != 0 {
				claim := s.db.WithContext(ctx).Model(&model.TelegramResourceTask{}).
					Where("id = ? AND status = ?", task.ID, "queued").Updates(map[string]any{"status": "running", "started_at": time.Now()})
				if claim.Error != nil {
					zap.L().Error("领取 Telegram 采集任务失败", zap.Uint("task_id", task.ID), zap.Error(claim.Error))
				} else if claim.RowsAffected == 1 {
					task.Status = "running"
					s.runTelegramTask(ctx, task)
				}
				continue
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Second):
			}
		}
	}()
}

func (s *ResourceCatalog) runTelegramTask(ctx context.Context, task model.TelegramResourceTask) {
	recordFailure := func(failure model.TelegramTaskFailure) {
		task.FailureCount++
		if len(task.FailureDetails) < 5 {
			task.FailureDetails = append(task.FailureDetails, failure)
		}
		if task.ErrorCode == "" {
			task.ErrorCode, task.ErrorStage, task.ErrorMessage = failure.Code, failure.Stage, failure.Message
		}
		fields := []zap.Field{
			zap.Uint("task_id", task.ID), zap.String("stage", failure.Stage),
			zap.String("error_code", failure.Code), zap.String("error", failure.Message),
		}
		if failure.SourceID != 0 {
			fields = append(fields, zap.Uint("source_id", failure.SourceID))
		}
		if failure.RetryAfterSeconds != 0 {
			fields = append(fields, zap.Int64("retry_after_seconds", failure.RetryAfterSeconds))
		}
		if failure.DurationMS != 0 {
			fields = append(fields, zap.Int64("duration_ms", failure.DurationMS))
		}
		zap.L().Warn("Telegram 采集步骤失败", fields...)
	}
	saveFailure := func(failure model.TelegramTaskFailure) {
		recordFailure(failure)
		task.Status = "failed"
		task.CompletedAt = new(time.Now())
		if err := s.db.WithContext(context.WithoutCancel(ctx)).Model(&task).
			Select("status", "error_message", "error_code", "error_stage", "failure_count", "failure_details", "completed_at").
			Updates(&task).Error; err != nil {
			zap.L().Error("保存 Telegram 任务失败信息失败", zap.Uint("task_id", task.ID), zap.Error(err))
		}
	}

	fail := func(stage, code string, err error) {
		saveFailure(telegramTaskFailureFromError(stage, 0, code, err))
	}
	task.ErrorMessage, task.ErrorCode, task.ErrorStage = "", "", ""
	// 1：重置本次运行的错误与计数，并按任务模式解析来源范围。
	task.FailureCount, task.FailureDetails = 0, []model.TelegramTaskFailure{}
	task.CompletedAt = nil
	sourceIDs := task.SourceDialogIDs
	fileTypes := task.FileTypes
	if task.SourceMode == "smart" || task.SourceMode == "all" {
		sources, err := s.ListTelegramSources(ctx)
		if err != nil {
			fail("来源准备", "source_list_failed", err)
			return
		}
		if task.SourceMode == "smart" {
			sources, task.SourceStrategy = s.rankTelegramSources(ctx, task.Keyword, sources)
		}
		sourceIDs = make([]uint, len(sources))
		for i := range sources {
			sourceIDs[i] = sources[i].ID
		}
		task.SourceDialogIDs = sourceIDs
		if err := s.db.WithContext(ctx).Model(&task).Select("source_selection", "source_strategy").Updates(&task).Error; err != nil {
			fail("来源准备", "database_update_failed", err)
			return
		}
	}
	// 2：只查询合规状态允许的来源，并确认所需 Telegram 工具可用。
	var sources []model.TelegramDialog
	if err := s.db.WithContext(ctx).Where("id IN ? AND status = ? AND resource_compliance_status = ?", sourceIDs, "normal", "allowed").Find(&sources).Error; err != nil {
		fail("来源准备", "database_query_failed", err)
		return
	}
	registry := s.telegramRegistry()
	searchCached, searchExists := registry.catalogTool("telegram__message_search")
	uploadCached, uploadExists := registry.catalogTool("telegram__telegram_upload")
	if !searchExists || !uploadExists {
		fail("MCP 工具发现", "mcp_tool_unavailable", errors.New("Telegram MCP 缺少消息检索或文件交付工具"))
		return
	}
	found, completed := 0, 0
	// 3：逐来源检索并交付文件；取消或单条失败不会伪装成完整成功。
	for _, source := range sources {
		if found >= task.MaxDownloads || telegramTaskCancelled(ctx, s.db, task.ID) {
			break
		}
		messages, failure := searchTelegramSourceMessages(ctx, task, source, searchCached, registry)
		if failure != nil {
			recordFailure(*failure)
			continue
		}
		for _, message := range messages {
			if found >= task.MaxDownloads || telegramTaskCancelled(ctx, s.db, task.ID) {
				break
			}
			if message.ID <= 0 || message.File == nil || message.File.Size > s.TelegramResourceOptions().MaxFileSize || !telegramFileAllowed(message.File.Name, message.File.Size, fileTypes) {
				continue
			}
			externalID := fmt.Sprintf("%d:%d", source.TelegramID, message.ID)
			var existing int64
			if err := s.db.WithContext(ctx).Table("resource_sources AS rs").
				Joins("JOIN resources AS r ON r.id = rs.resource_id").
				Where("r.owner_id = ? AND rs.mcp_server_code = ? AND rs.external_id = ?", task.OwnerID, "telegram", externalID).
				Count(&existing).Error; err != nil {
				fail("资源去重检查", "database_query_failed", err)
				return
			}
			if existing > 0 {
				found++
				completed++
				_ = s.db.WithContext(ctx).Model(&task).Updates(map[string]any{"files_found": found, "files_completed": completed}).Error
				continue
			}
			found++
			_ = s.db.WithContext(ctx).Model(&task).Update("files_found", found).Error
			wasCompleted, failure, fatalStage, fatalCode, err := s.deliverTelegramFile(ctx, task, source, message, externalID, uploadCached, registry)
			if err != nil {
				fail(fatalStage, fatalCode, err)
				return
			}
			if failure != nil {
				recordFailure(*failure)
				continue
			}
			if wasCompleted {
				completed++
			}
			_ = s.db.WithContext(ctx).Model(&task).Updates(map[string]any{"files_found": found, "files_completed": completed}).Error
		}
	}
	if ctx.Err() != nil {
		return
	}
	// 4：根据取消、失败和完成数量确定终态，再保存本次采集统计。
	status := "completed"
	if telegramTaskCancelled(ctx, s.db, task.ID) {
		status = "cancelled"
	} else if task.FailureCount > 0 {
		if completed == 0 {
			status = "failed"
		}
		task.ErrorMessage = fmt.Sprintf("%s（共 %d 项失败）", task.ErrorMessage, task.FailureCount)
	}
	task.FilesFound, task.FilesCompleted, task.Status = found, completed, status
	completedAt := time.Now()
	task.CompletedAt = &completedAt
	if err := s.db.WithContext(context.WithoutCancel(ctx)).Model(&task).
		Select("files_found", "files_completed", "status", "completed_at", "error_message", "error_code", "error_stage", "failure_count", "failure_details").
		Updates(&task).Error; err != nil {
		zap.L().Error("保存 Telegram 任务结果失败", zap.Uint("task_id", task.ID), zap.Error(err))
	}
}

// searchTelegramSourceMessages 调用来源的消息检索工具并验证响应；失败返回可记录的来源级错误。
func searchTelegramSourceMessages(
	ctx context.Context,
	task model.TelegramResourceTask,
	source model.TelegramDialog,
	searchCached mcpCatalogTool,
	registry *MCPRegistry,
) ([]telegramMessageResult, *model.TelegramTaskFailure) {
	searchContext, cancel := context.WithTimeout(ctx, time.Duration(searchCached.Server.TaskTimeoutSeconds)*time.Second)
	searchStarted := time.Now()
	searchArguments := telegramPeerArguments(source)
	searchArguments["dialog_id"] = float64(source.TelegramID)
	searchArguments["query"], searchArguments["limit"], searchArguments["task_id"] = task.Keyword, 100, task.ID
	result, err := registry.CallMCPTool(searchContext, task.OwnerID, searchCached.Server.Code, mcp.CallToolRequest{Params: mcp.CallToolParams{
		Name: searchCached.Remote.Name, Arguments: searchArguments,
	}})
	searchDuration := time.Since(searchStarted).Milliseconds()
	cancel()
	if err != nil {
		failure := telegramTaskFailureFromError("消息检索", source.ID, "mcp_call_failed", err)
		failure.DurationMS = searchDuration
		return nil, &failure
	}
	if result == nil || result.IsError {
		failure, ok := telegramTaskFailureFromTool(mcpToolResultValue(result), "消息检索", source.ID)
		if !ok {
			failure = telegramTaskFailureFromError("消息检索", source.ID, "mcp_tool_failed", errors.New("Telegram MCP 消息检索失败"))
		}
		failure.DurationMS = searchDuration
		return nil, &failure
	}
	payload, err := json.Marshal(mcpToolResultValue(result))
	if err != nil {
		failure := telegramTaskFailureFromError("消息检索", source.ID, "mcp_invalid_response", err)
		return nil, &failure
	}
	var messages telegramMessagesResult
	if err := json.Unmarshal(payload, &messages); err != nil {
		failure := telegramTaskFailureFromError("消息检索", source.ID, "mcp_invalid_response", err)
		return nil, &failure
	}
	if messages.Status != "success" {
		failure, ok := telegramTaskFailureFromTool(mcpToolResultValue(result), "消息检索", source.ID)
		if !ok {
			failure = telegramTaskFailureFromError("消息检索", source.ID, "mcp_tool_failed", errors.New("Telegram MCP 未能完成消息检索"))
		}
		failure.DurationMS = searchDuration
		return nil, &failure
	}
	return messages.Data.Messages, nil
}

// deliverTelegramFile 生成临时上传地址、调用 Telegram MCP 并登记资源；交付失败时清理临时对象。
func (s *ResourceCatalog) deliverTelegramFile(
	ctx context.Context,
	task model.TelegramResourceTask,
	source model.TelegramDialog,
	message telegramMessageResult,
	externalID string,
	uploadCached mcpCatalogTool,
	registry *MCPRegistry,
) (bool, *model.TelegramTaskFailure, string, string, error) {
	key := fmt.Sprintf("telegram/%d/%d/%d-%d", task.OwnerID, task.ID, source.TelegramID, message.ID)
	store, bucket, err := s.storage()
	if err != nil {
		return false, nil, "对象存储准备", "object_store_unavailable", err
	}
	if err := ensureResourceBucket(ctx, store, bucket); err != nil {
		return false, nil, "对象存储准备", "object_store_bucket_failed", err
	}
	uploadURL, err := store.PresignedPutObject(ctx, bucket, key, resourceDeliveryTTL)
	if err != nil {
		failure := telegramTaskFailureFromError("上传地址生成", source.ID, "object_store_presign_failed", err)
		return false, &failure, "", "", nil
	}

	uploadContext, cancel := context.WithTimeout(ctx, time.Duration(uploadCached.Server.TaskTimeoutSeconds)*time.Second)
	uploadStarted := time.Now()
	uploadArguments := telegramPeerArguments(source)
	uploadArguments["telegram_id"], uploadArguments["message_id"] = float64(source.TelegramID), float64(message.ID)
	uploadArguments["upload_url"], uploadArguments["task_id"] = uploadURL.String(), task.ID
	uploadResult, uploadErr := registry.CallMCPTool(uploadContext, task.OwnerID, uploadCached.Server.Code, mcp.CallToolRequest{Params: mcp.CallToolParams{
		Name: uploadCached.Remote.Name, Arguments: uploadArguments,
	}})
	uploadDuration := time.Since(uploadStarted).Milliseconds()
	cancel()
	cleanup := func() {
		_ = store.RemoveObject(context.WithoutCancel(ctx), bucket, key, minio.RemoveObjectOptions{})
	}
	if uploadErr != nil {
		cleanup()
		failure := telegramTaskFailureFromError("文件交付", source.ID, "mcp_call_failed", uploadErr)
		failure.DurationMS = uploadDuration
		return false, &failure, "", "", nil
	}
	if uploadResult == nil || uploadResult.IsError {
		cleanup()
		failure, ok := telegramTaskFailureFromTool(mcpToolResultValue(uploadResult), "文件交付", source.ID)
		if !ok {
			failure = telegramTaskFailureFromError("文件交付", source.ID, "mcp_tool_failed", errors.New("Telegram MCP 文件交付失败"))
		}
		failure.DurationMS = uploadDuration
		return false, &failure, "", "", nil
	}
	var uploaded struct {
		Status string `json:"status"`
		Data   struct {
			Name     string `json:"name"`
			Size     int64  `json:"size"`
			MIMEType string `json:"mime_type"`
			SHA256   string `json:"sha256"`
		} `json:"data"`
	}
	encoded, err := json.Marshal(mcpToolResultValue(uploadResult))
	if err == nil {
		err = json.Unmarshal(encoded, &uploaded)
	}
	if err != nil {
		cleanup()
		failure := telegramTaskFailureFromError("文件交付", source.ID, "mcp_invalid_response", err)
		return false, &failure, "", "", nil
	}
	if uploaded.Status != "success" {
		cleanup()
		failure, ok := telegramTaskFailureFromTool(mcpToolResultValue(uploadResult), "文件交付", source.ID)
		if !ok {
			failure = telegramTaskFailureFromError("文件交付", source.ID, "mcp_tool_failed", errors.New("Telegram MCP 未能交付文件"))
		}
		failure.DurationMS = uploadDuration
		return false, &failure, "", "", nil
	}
	_, err = s.RegisterTelegramResource(ctx, xyRequest.RegisterTelegramResource{
		OwnerID: task.OwnerID, Name: uploaded.Data.Name, Size: uploaded.Data.Size,
		MIMEType: uploaded.Data.MIMEType, SHA256: uploaded.Data.SHA256, ObjectKey: key,
		SourceName: source.Name, SourceReference: fmt.Sprintf("telegram://%d/%d", source.TelegramID, message.ID),
		ExternalID: externalID,
	})
	if err != nil {
		cleanup()
		failure := telegramTaskFailureFromError("资源登记", source.ID, "resource_register_failed", err)
		return false, &failure, "", "", nil
	}
	return true, nil, "", "", nil
}

func telegramPeerArguments(source model.TelegramDialog) map[string]any {
	arguments := map[string]any{"dialog_type": source.DialogType}
	if source.Username != "" {
		arguments["username"] = source.Username
	}
	if source.AccessHash != nil {
		arguments["access_hash"] = *source.AccessHash
	}
	return arguments
}

func telegramTaskFailureFromError(stage string, sourceID uint, code string, err error) model.TelegramTaskFailure {
	if code == "mcp_call_failed" {
		switch {
		case errors.Is(err, context.DeadlineExceeded):
			code = "mcp_timeout"
		case strings.Contains(strings.ToLower(err.Error()), "disconnected"):
			code = "telegram_disconnected"
		}
	}
	message := safeTelegramErrorMessage(err.Error())
	if message == "" {
		message = "请求失败，未返回错误说明"
	}
	return model.TelegramTaskFailure{Stage: stage, Code: code, Message: message, SourceID: sourceID, Retryable: code == "mcp_timeout" || code == "telegram_disconnected" || code == "mcp_call_failed"}
}

func telegramTaskFailureFromTool(value any, stage string, sourceID uint) (model.TelegramTaskFailure, bool) {
	encoded, err := json.Marshal(value)
	if err != nil {
		return model.TelegramTaskFailure{}, false
	}
	var envelope struct {
		Status string               `json:"status"`
		Error  *telegramToolFailure `json:"error"`
	}
	if json.Unmarshal(encoded, &envelope) != nil || envelope.Status == "success" || envelope.Error == nil {
		return model.TelegramTaskFailure{}, false
	}
	failure := model.TelegramTaskFailure{
		Stage: stage, Code: envelope.Error.Code, Message: safeTelegramErrorMessage(envelope.Error.Message),
		SourceID: sourceID, Retryable: envelope.Error.Retryable, RetryAfterSeconds: envelope.Error.RetryAfterSeconds,
	}
	if failure.Code == "" {
		failure.Code = "telegram_tool_failed"
	}
	if failure.Message == "" {
		failure.Message = "Telegram 工具未能完成请求"
	}
	return failure, true
}

func safeTelegramErrorMessage(message string) string {
	message = telegramURLPattern.ReplaceAllString(message, "[已隐藏的 URL]")
	message = telegramSecretPattern.ReplaceAllString(message, "$1$2[已隐藏]")
	runes := []rune(strings.TrimSpace(message))
	if len(runes) > 500 {
		runes = runes[:500]
	}
	return string(runes)
}

func (s *ResourceCatalog) rankTelegramSources(ctx context.Context, keyword string, sources []model.TelegramDialog) ([]model.TelegramDialog, string) {
	local := append([]model.TelegramDialog(nil), sources...)
	slices.SortStableFunc(local, func(a, b model.TelegramDialog) int {
		return cmp.Compare(telegramSourceScore(keyword, b), telegramSourceScore(keyword, a))
	})
	var models []model.AIModel
	if s.db.WithContext(ctx).Where("enabled = ? AND api_key <> ''", true).Order("priority, id").Find(&models).Error != nil || len(models) == 0 {
		return local, "metadata"
	}
	metadata := make([]map[string]any, 0, len(local))
	for _, source := range local {
		metadata = append(metadata, map[string]any{"id": source.ID, "name": source.Name, "username": source.Username, "type": source.DialogType})
	}
	encoded, _ := json.Marshal(metadata)
	for _, configured := range models {
		chat, err := newConfiguredAgentModel(ctx, configured, model.DefaultAgentConfig())
		if err != nil {
			continue
		}
		response, err := chat.Generate(ctx, []*schema.Message{
			{Role: schema.System, Content: `根据搜索关键词对来源名称进行相关性排序。只输出 JSON：{"source_ids":[整数ID]}，不得编造 ID。`},
			{Role: schema.User, Content: fmt.Sprintf("关键词：%s\n来源：%s", keyword, encoded)},
		})
		if err != nil {
			continue
		}
		var ranked struct {
			SourceIDs []uint `json:"source_ids"`
		}
		if json.Unmarshal([]byte(response.Content), &ranked) != nil {
			continue
		}
		byID := make(map[uint]model.TelegramDialog, len(local))
		for _, source := range local {
			byID[source.ID] = source
		}
		ordered := make([]model.TelegramDialog, 0, len(local))
		seen := make(map[uint]bool, len(local))
		for _, id := range ranked.SourceIDs {
			if source, ok := byID[id]; ok && !seen[id] {
				ordered = append(ordered, source)
				seen[id] = true
			}
		}
		for _, source := range local {
			if !seen[source.ID] {
				ordered = append(ordered, source)
			}
		}
		return ordered, "ai"
	}
	return local, "metadata"
}

func telegramSourceScore(keyword string, source model.TelegramDialog) int {
	name := strings.ToLower(source.Name + " " + source.Username)
	query := strings.ToLower(keyword)
	if strings.Contains(name, query) {
		return 100
	}
	return 0
}

func (s *ResourceCatalog) telegramRegistry() *MCPRegistry {
	if s.registry != nil {
		return s.registry
	}
	return NewMCPRegistry(s.db)
}

func uniqueStrings(values []string) []string {
	seen := make(map[string]bool, len(values))
	unique := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.ToLower(strings.TrimPrefix(strings.TrimSpace(value), "."))
		if value != "" && !seen[value] {
			seen[value] = true
			unique = append(unique, value)
		}
	}
	return unique
}

func telegramFileAllowed(name string, size int64, types []string) bool {
	if size <= 0 {
		return false
	}
	parts := strings.Split(name, ".")
	if len(parts) < 2 {
		return false
	}
	extension := strings.ToLower(parts[len(parts)-1])
	if len(types) == 0 {
		return true
	}
	for _, fileType := range types {
		if extension == fileType {
			return true
		}
	}
	return false
}

func telegramTaskCancelled(ctx context.Context, db *gorm.DB, taskID uint) bool {
	var task model.TelegramResourceTask
	if err := db.WithContext(ctx).Select("status, cancel_requested").First(&task, taskID).Error; err != nil {
		return true
	}
	return task.CancelRequested || task.Status == "cancelled"
}
