package rolestore

import (
	"context"
	"log/slog"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/marks"
	"github.com/sjawhar/envoy/marks/markstore"
)

// OpenBucket opens one bucket as Open does, and counts no signal.
func OpenBucket(ctx context.Context, conn *nats.Conn, bucket string) (*Bucket, error) {
	return openBucket(ctx, conn, bucket, nil, slog.Default())
}

// ProjectsIn reads the private projects in list as Open does, and has judged none yet.
func ProjectsIn(list *Bucket) roleservice.Projects {
	return &projects{list: list, logger: slog.Default(), kept: map[question]judged{}}
}

// MarksIn reads the suspend marks of owners in store as Open does.
func MarksIn(store *markstore.Store, owners marks.Owners) roleservice.Marks {
	return suspendMarks{store, owners}
}
