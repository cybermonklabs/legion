package natsgrant_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/natsgrant"
)

// daemonTable reads a valid project's consumer table.
func daemonTable(t *testing.T, project string) []natsgrant.DaemonConsumer {
	t.Helper()
	table, err := natsgrant.DaemonConsumers(project)
	require.NoError(t, err, "consumer table for %q", project)
	return table
}
