package rag

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCreateBuildTaskRequestValidate(t *testing.T) {
	request := CreateBuildTaskRequest{
		OwnerID: 7, DocumentVersionID: 10, IndexVersionID: "index-v1", PipelineVersion: "pipeline-v1",
		IdempotencyKey: "document-10-pipeline-v1", MaxAttempts: 4,
	}
	require.NoError(t, request.Validate())

	request.DocumentVersionID = 0
	require.EqualError(t, request.Validate(), "构建任务缺少文档版本")
}

func TestBuildTaskMessageRoundTrip(t *testing.T) {
	body, err := EncodeBuildTaskMessage(BuildTask{ID: 42, DocumentVersionID: 10})
	require.NoError(t, err)

	message, err := DecodeBuildTaskMessage(body)
	require.NoError(t, err)
	require.Equal(t, BuildTaskMessage{SchemaVersion: 1, TaskID: 42, DocumentVersionID: 10}, message)

	_, err = DecodeBuildTaskMessage([]byte(`{"schemaVersion":2,"taskId":42,"documentVersionId":10}`))
	require.EqualError(t, err, "不支持的构建任务消息版本: 2")

	_, err = DecodeBuildTaskMessage([]byte(`{"schemaVersion":1,"taskId":42,"documentVersionId":10,"secret":"unexpected"}`))
	require.ErrorContains(t, err, "unknown field")
}
