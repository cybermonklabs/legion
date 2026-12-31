package testnatsinprocess

import (
	"testing"

	internal "github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
)

type Cluster = internal.Cluster

func StartCluster(t testing.TB, n int) *Cluster {
	t.Helper()
	return internal.StartCluster(t, n)
}
