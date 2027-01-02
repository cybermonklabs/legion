package docs

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/docupload"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/metrics"
)

const uploadReadBytes = "envoy_dispatch_upload_read_bytes"

var uploadSizeBuckets = []float64{1 << 10, 4 << 10, 16 << 10, 64 << 10, 256 << 10, 1 << 20}

type uploadReachMetrics struct{ bytes *metrics.Histogram }

func (m *uploadReachMetrics) register(registry *metrics.Registry) {
	if registry == nil {
		return
	}
	m.bytes = registry.NewHistogram(uploadReadBytes,
		"Bytes of Markdown that the document editor's code reads for an upload, or would read where the Go copy reads it, by what asked for them",
		uploadSizeBuckets)
}

// reachesAtCommit counts what an upload read once the transaction that ctx writes in has committed. A
// second run of the same write takes the place of the first.
func reachesAtCommit(ctx context.Context, artifactID string, reach func() docupload.Reach) {
	ledger := ledgerFrom(ctx)
	if ledger == nil || ledger.service.uploadMetered.bytes == nil {
		return
	}
	if ledger.uploadReaches == nil {
		ledger.uploadReaches = map[string]func() docupload.Reach{}
	}
	ledger.uploadReaches[artifactID] = reach
}

func (l *Ledger) countUploadReaches() {
	for _, reach := range l.uploadReaches {
		read := reach()
		l.service.uploadMetered.bytes.Observe(float64(read.Bytes), [2]string{"reason", read.Why})
	}
	l.uploadReaches = nil
}

func reachOfGo(was *pmdoc.RenderedDocument, markdown string) func() docupload.Reach {
	return func() docupload.Reach {
		if was == nil {
			was = noDocument()
		}
		return docupload.ReachOf(was, markdown)
	}
}
