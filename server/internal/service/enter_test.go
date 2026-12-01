package service

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestServicesShareRootContext 验证对应测试场景。
func TestServicesShareRootContext(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	services, err := New(ctx, nil, nil)
	require.NoError(t, err)
	require.Equal(t, ctx, services.Delivery.root)
	require.Equal(t, ctx, services.Message.root)
	require.Equal(t, ctx, services.WebSocket.root)
	require.Equal(t, ctx, services.QRLogin.manager.root)
}
