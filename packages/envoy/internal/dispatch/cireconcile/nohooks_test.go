//go:build !testhooks

package cireconcile

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/cirecord"
	"github.com/cybermonklabs/legion/packages/envoy/cirecord/cirecordtest"
	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
)

func observedBy(t *testing.T, _ *summaryWitness) cirecordtest.Option {
	t.Helper()
	t.Fatal("this test observes the listener's summary loop: run it with -tags testhooks")
	return nil
}

func bucketWrappedBy(t *testing.T, _ func(envoybustest.KeyValue) envoybustest.KeyValue) cirecord.WriterOption {
	t.Helper()
	t.Fatal("this test wraps the CI bucket a writer opens: run it with -tags testhooks")
	return nil
}
