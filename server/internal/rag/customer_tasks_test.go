package rag

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCustomerReplyTaskMessageRequiresVersionAndIdentifiers(t *testing.T) {
	message := CustomerReplyTaskMessage{SchemaVersion: CustomerReplyTaskSchemaV1, TaskID: 12, MessageID: 34}
	payload, err := EncodeCustomerReplyTaskMessage(message)
	require.NoError(t, err)
	decoded, err := DecodeCustomerReplyTaskMessage(payload)
	require.NoError(t, err)
	require.Equal(t, message, decoded)

	_, err = DecodeCustomerReplyTaskMessage([]byte(`{"schemaVersion":1,"taskId":12,"messageId":34,"content":"private"}`))
	require.Error(t, err)
	_, err = EncodeCustomerReplyTaskMessage(CustomerReplyTaskMessage{SchemaVersion: CustomerReplyTaskSchemaV1})
	require.ErrorIs(t, err, ErrInvalidRequest)
	_, err = DecodeCustomerReplyTaskMessage([]byte(`{"schemaVersion":9,"taskId":12,"messageId":34}`))
	require.ErrorIs(t, err, ErrInvalidRequest)
}
