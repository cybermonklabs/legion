package testnatsinprocess

import (
	"testing"

	internal "github.com/cybermonklabs/legion/internal/testkit/testnats"
)

type Cluster = internal.Cluster

func StartCluster(t testing.TB, n int) *Cluster {
	t.Helper()
	return internal.StartCluster(t, n)
}
