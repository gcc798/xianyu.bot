package rag

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

const (
	// CustomerReplyTaskEventV1 标识客服建议任务的稳定事件类型。
	CustomerReplyTaskEventV1 = "xianyu.customer.reply.requested.v1"
	// CustomerReplyTaskSchemaV1 标识客服建议任务消息结构版本。
	CustomerReplyTaskSchemaV1 = 1
)

// CustomerReplyTaskClaimState 描述客服 Worker 收到投递后的领取结果。
type CustomerReplyTaskClaimState string

const (
	// CustomerReplyTaskClaimed 表示当前 Worker 已获得执行租约。
	CustomerReplyTaskClaimed CustomerReplyTaskClaimState = "claimed"
	// CustomerReplyTaskDuplicate 表示任务已终止或被取消，重复投递可确认。
	CustomerReplyTaskDuplicate CustomerReplyTaskClaimState = "duplicate"
	// CustomerReplyTaskBusy 表示其他 Worker 持有有效租约，应延迟重试。
	CustomerReplyTaskBusy CustomerReplyTaskClaimState = "busy"
)

// CustomerReplyTaskMessage 仅定位数据库任务和入站消息，不携带消息正文。
type CustomerReplyTaskMessage struct {
	SchemaVersion int   `json:"schemaVersion"` // SchemaVersion 是任务消息的结构版本。
	TaskID        int64 `json:"taskId"`        // TaskID 是待领取的持久客服任务标识。
	MessageID     int64 `json:"messageId"`     // MessageID 是任务对应的入站消息标识。
}

// EncodeCustomerReplyTaskMessage 校验并编码不含业务正文的 Worker 消息。
func EncodeCustomerReplyTaskMessage(message CustomerReplyTaskMessage) ([]byte, error) {
	if message.SchemaVersion != CustomerReplyTaskSchemaV1 || message.TaskID <= 0 || message.MessageID <= 0 {
		return nil, fmt.Errorf("%w: 客服任务消息缺少有效任务或消息 ID", ErrInvalidRequest)
	}
	return json.Marshal(message)
}

// DecodeCustomerReplyTaskMessage 拒绝缺失标识和额外 JSON 值，避免错误路由任务。
func DecodeCustomerReplyTaskMessage(payload []byte) (CustomerReplyTaskMessage, error) {
	var message CustomerReplyTaskMessage
	decoder := json.NewDecoder(bytes.NewReader(payload))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&message); err != nil {
		return CustomerReplyTaskMessage{}, fmt.Errorf("解析客服任务消息: %w", err)
	}
	var trailing json.RawMessage
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		if err == nil {
			return CustomerReplyTaskMessage{}, errors.New("客服任务消息包含多个 JSON 值")
		}
		return CustomerReplyTaskMessage{}, fmt.Errorf("解析客服任务消息尾部: %w", err)
	}
	if message.SchemaVersion != CustomerReplyTaskSchemaV1 || message.TaskID <= 0 || message.MessageID <= 0 {
		return CustomerReplyTaskMessage{}, fmt.Errorf("%w: 客服任务消息缺少有效任务或消息 ID", ErrInvalidRequest)
	}
	return message, nil
}
