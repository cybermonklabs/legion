package natscred_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/natscred"
)

func TestARetirementWritersNameNamesOneWindow(t *testing.T) {
	t.Parallel()
	require.Equal(t, "envoy-retirement-writer window-7", natscred.RetirementWriterName(7))
	require.True(t, natscred.IsRetirementWriter(natscred.RetirementWriterName(7)))
	for _, name := range []string{"", "envoy-infra hold", "envoy-retirement-writer", "envoy-retirement-writer-2 window-7"} {
		require.False(t, natscred.IsRetirementWriter(name), "%q", name)
	}
}
