package infra

import (
	"errors"
	"testing"
	"time"

	"github.com/gcc798/xianyu.bot/internal/model"
	"github.com/gcc798/xianyu.bot/internal/rag"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestCustomerReplyTaskAndOutboxAreAtomicAndIdempotent(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&model.CustomerReplyTask{}))
	require.NoError(t, db.Exec(`CREATE TABLE rag_outbox (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		idempotency_key TEXT NOT NULL UNIQUE,
		aggregate_type TEXT NOT NULL,
		aggregate_id TEXT NOT NULL,
		event_type TEXT NOT NULL,
		schema_version INTEGER NOT NULL,
		routing_key TEXT NOT NULL,
		payload JSON NOT NULL,
		trace_context JSON NOT NULL DEFAULT '{}',
		status TEXT NOT NULL
	)`).Error)
	message := model.Message{OwnerID: 7, AccountID: 9, SessionID: "buyer-session", MessageTime: 100, Direction: "inbound", ContentType: 1}
	message.ID = 11
	store := NewRAGTaskStore(db)

	rollbackErr := errors.New("rollback customer task")
	err = db.Transaction(func(tx *gorm.DB) error {
		_, _, createErr := store.CreateCustomerReplyTaskInTransaction(t.Context(), tx, message)
		require.NoError(t, createErr)
		return rollbackErr
	})
	require.ErrorIs(t, err, rollbackErr)
	var taskCount, outboxCount int64
	require.NoError(t, db.Model(&model.CustomerReplyTask{}).Count(&taskCount).Error)
	require.NoError(t, db.Table("rag_outbox").Count(&outboxCount).Error)
	require.Zero(t, taskCount)
	require.Zero(t, outboxCount)

	var task model.CustomerReplyTask
	err = db.Transaction(func(tx *gorm.DB) error {
		var created bool
		var createErr error
		task, created, createErr = store.CreateCustomerReplyTaskInTransaction(t.Context(), tx, message)
		require.True(t, created)
		return createErr
	})
	require.NoError(t, err)
	_, created, err := store.CreateCustomerReplyTaskInTransaction(t.Context(), db, message)
	require.NoError(t, err)
	require.False(t, created)
	require.NoError(t, db.Model(&model.CustomerReplyTask{}).Count(&taskCount).Error)
	require.NoError(t, db.Table("rag_outbox").Count(&outboxCount).Error)
	require.EqualValues(t, 1, taskCount)
	require.EqualValues(t, 1, outboxCount)

	var event struct {
		Type    string `gorm:"column:event_type"`
		Payload string `gorm:"column:payload"`
	}
	require.NoError(t, db.Table("rag_outbox").Select("event_type, payload").Take(&event).Error)
	require.Equal(t, rag.CustomerReplyTaskEventV1, event.Type)
	decoded, err := rag.DecodeCustomerReplyTaskMessage([]byte(event.Payload))
	require.NoError(t, err)
	require.EqualValues(t, task.ID, decoded.TaskID)
	require.EqualValues(t, message.ID, decoded.MessageID)
}

func TestCustomerReplyTaskClaimCompletionAndTakeoverCancellation(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&model.CustomerReplyTask{}, &model.Message{}, &model.ConversationTakeover{}))
	require.NoError(t, db.Exec(`CREATE TABLE rag_outbox (
		id INTEGER PRIMARY KEY AUTOINCREMENT, idempotency_key TEXT NOT NULL UNIQUE, aggregate_type TEXT NOT NULL,
		aggregate_id TEXT NOT NULL, event_type TEXT NOT NULL, schema_version INTEGER NOT NULL,
		routing_key TEXT NOT NULL, payload JSON NOT NULL, trace_context JSON NOT NULL DEFAULT '{}', status TEXT NOT NULL
	)`).Error)
	store := NewRAGTaskStore(db)
	trigger := model.Message{OwnerID: 7, AccountID: 9, PNMID: "buyer-message", SessionID: "buyer-session", ContentType: 1,
		Content: "商品有什么特点？", SenderUserID: "buyer", Direction: "inbound", MessageTime: 100}
	require.NoError(t, db.Create(&trigger).Error)
	var task model.CustomerReplyTask
	err = db.Transaction(func(tx *gorm.DB) error {
		var createErr error
		task, _, createErr = store.CreateCustomerReplyTaskInTransaction(t.Context(), tx, trigger)
		return createErr
	})
	require.NoError(t, err)
	claim, err := store.ClaimCustomerReplyTask(t.Context(), int64(task.ID), int64(trigger.ID), "worker-a", time.Minute)
	require.NoError(t, err)
	require.Equal(t, rag.CustomerReplyTaskClaimed, claim.State)
	loaded, err := store.LoadCustomerReplyMessage(t.Context(), claim.Task)
	require.NoError(t, err)
	require.Equal(t, trigger.Content, loaded.Content)
	busy, err := store.ClaimCustomerReplyTask(t.Context(), int64(task.ID), int64(trigger.ID), "worker-b", time.Minute)
	require.NoError(t, err)
	require.Equal(t, rag.CustomerReplyTaskBusy, busy.State)
	require.NoError(t, store.CompleteCustomerReplyTask(t.Context(), task.ID, "worker-a", model.CustomerReplyTaskReady,
		[]byte(`{"answerStatus":"generated","answer":"已核验建议","evidence":[]}`)))
	duplicate, err := store.ClaimCustomerReplyTask(t.Context(), int64(task.ID), int64(trigger.ID), "worker-b", time.Minute)
	require.NoError(t, err)
	require.Equal(t, rag.CustomerReplyTaskDuplicate, duplicate.State)
	owned, err := store.GetOwnedCustomerReplyTask(t.Context(), 7, trigger.ID)
	require.NoError(t, err)
	require.Equal(t, model.CustomerReplyTaskReady, owned.Status)
	require.JSONEq(t, `{"answerStatus":"generated","answer":"已核验建议","evidence":[]}`, string(owned.Result))
	require.ErrorIs(t, func() error {
		_, lookupErr := store.GetOwnedCustomerReplyTask(t.Context(), 8, trigger.ID)
		return lookupErr
	}(), gorm.ErrRecordNotFound)

	secondMessage := trigger
	secondMessage.ID = 0
	secondMessage.PNMID = "buyer-message-2"
	secondMessage.MessageTime++
	require.NoError(t, db.Create(&secondMessage).Error)
	err = db.Transaction(func(tx *gorm.DB) error {
		_, _, createErr := store.CreateCustomerReplyTaskInTransaction(t.Context(), tx, secondMessage)
		return createErr
	})
	require.NoError(t, err)
	claim, err = store.ClaimCustomerReplyTask(t.Context(), int64(owned.ID+1), int64(secondMessage.ID), "worker-c", time.Minute)
	require.NoError(t, err)
	require.Equal(t, rag.CustomerReplyTaskClaimed, claim.State)
	require.NoError(t, store.CancelCustomerReplyTasksForConversation(t.Context(), nil, trigger.AccountID, trigger.SessionID))
	require.ErrorIs(t, store.HeartbeatCustomerReplyTask(t.Context(), claim.Task.ID, "worker-c", time.Minute), rag.ErrTaskCancellationRequested)
	_, err = store.FailCustomerReplyTask(t.Context(), claim.Task.ID, "worker-c", "cancelled", false)
	require.NoError(t, err)
}

func TestCustomerReplyResultRequiresEvidenceBeforeReady(t *testing.T) {
	tests := []struct {
		name             string
		result           RAGRetrievalResult
		wantStatus       string
		wantAnswerStatus string
		wantAnswer       string
	}{
		{
			name:       "grounded answer",
			result:     RAGRetrievalResult{AnswerStatus: "generated", Answer: "已核验建议", Evidence: []rag.Evidence{{ChunkID: "chunk-1"}}},
			wantStatus: model.CustomerReplyTaskReady, wantAnswerStatus: "generated", wantAnswer: "已核验建议",
		},
		{
			name:       "generated answer without evidence",
			result:     RAGRetrievalResult{AnswerStatus: "generated", Answer: "无来源建议"},
			wantStatus: model.CustomerReplyTaskNeedsHuman, wantAnswerStatus: "insufficient_evidence",
		},
		{
			name:       "non-generated answer",
			result:     RAGRetrievalResult{AnswerStatus: "unavailable", Answer: "部分文本", Evidence: []rag.Evidence{{ChunkID: "chunk-1"}}},
			wantStatus: model.CustomerReplyTaskNeedsHuman, wantAnswerStatus: "unavailable",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			status, result := prepareCustomerReplyResult(test.result)
			require.Equal(t, test.wantStatus, status)
			require.Equal(t, test.wantAnswerStatus, result.AnswerStatus)
			require.Equal(t, test.wantAnswer, result.Answer)
		})
	}
}

func TestClaimCustomerReplyTaskRecoversExpiredLeaseAtAttemptLimit(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&model.CustomerReplyTask{}))
	store := NewRAGTaskStore(db)
	baseTime := time.Now().Add(-time.Hour).UTC()

	for _, testCase := range []struct {
		name          string
		attemptCount  int
		maxAttempts   int
		wantState     rag.CustomerReplyTaskClaimState
		wantTaskState string
	}{
		{name: "exhausted", attemptCount: 3, maxAttempts: 3, wantState: rag.CustomerReplyTaskDuplicate, wantTaskState: model.CustomerReplyTaskFailed},
		{name: "retry remains", attemptCount: 1, maxAttempts: 3, wantState: rag.CustomerReplyTaskClaimed, wantTaskState: model.CustomerReplyTaskRunning},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			task := model.CustomerReplyTask{
				OwnerID: 7, AccountID: uint(time.Now().UnixNano()), MessageID: uint(time.Now().UnixNano()),
				SessionID: testCase.name, Status: model.CustomerReplyTaskRunning,
				AttemptCount: testCase.attemptCount, MaxAttempts: testCase.maxAttempts,
				LeaseOwner: "crashed-worker", LeaseExpiresAt: &baseTime,
			}
			require.NoError(t, db.Create(&task).Error)

			claim, claimErr := store.ClaimCustomerReplyTask(t.Context(), int64(task.ID), int64(task.MessageID), "recovery-worker", time.Minute)
			require.NoError(t, claimErr)
			require.Equal(t, testCase.wantState, claim.State)
			require.Equal(t, testCase.wantTaskState, claim.Task.Status)
			if testCase.wantState == rag.CustomerReplyTaskDuplicate {
				require.Equal(t, "attempts_exhausted", claim.Task.ErrorCode)
			} else {
				require.Equal(t, testCase.attemptCount+1, claim.Task.AttemptCount)
				require.Equal(t, "recovery-worker", claim.Task.LeaseOwner)
			}
		})
	}
}
