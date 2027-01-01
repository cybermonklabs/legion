//go:build testhooks

package cireconcile

import (
	"testing"

	"github.com/sjawhar/envoy/cirecord"
	"github.com/sjawhar/envoy/cirecord/cirecordtest"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
)

func observedBy(_ *testing.T, witness *summaryWitness) cirecordtest.Option {
	return cirecordtest.WithSummaryObserver(witness)
}

func bucketWrappedBy(_ *testing.T, wrap func(envoybustest.KeyValue) envoybustest.KeyValue) cirecord.WriterOption {
	return cirecord.WithWriterBucketWrap(wrap)
}
