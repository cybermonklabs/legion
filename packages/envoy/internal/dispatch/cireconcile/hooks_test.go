//go:build testhooks

package cireconcile

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/cirecord"
	"github.com/cybermonklabs/legion/packages/envoy/cirecord/cirecordtest"
	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
)

var _ cirecord.SummaryObserver = (*summaryWitness)(nil)

func observedBy(_ *testing.T, witness *summaryWitness) cirecordtest.Option {
	return cirecordtest.WithSummaryObserver(witness)
}

func bucketWrappedBy(_ *testing.T, wrap func(envoybustest.KeyValue) envoybustest.KeyValue) cirecord.WriterOption {
	return cirecord.WithWriterBucketWrap(wrap)
}
