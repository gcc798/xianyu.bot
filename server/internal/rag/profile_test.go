package rag

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestResolveRetrievalProfile(t *testing.T) {
	profile, err := ResolveRetrievalProfile("")
	require.NoError(t, err)
	require.Equal(t, "hybrid-v1", profile.ID)

	parent, err := ResolveRetrievalProfile("parent-child-v1")
	require.NoError(t, err)
	require.True(t, parent.ExpandParents)

	_, err = ResolveRetrievalProfile("mutable-default")
	require.Error(t, err)
}
