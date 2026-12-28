package testnatsinprocess

import (
	"testing"

	internal "github.com/sjawhar/envoy/internal/testnats"
)

type Cluster = internal.Cluster

func StartCluster(t testing.TB, n int) *Cluster {
	t.Helper()
	return internal.StartCluster(t, n)
}
