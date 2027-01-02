package health

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/listener/healthtest"
	"github.com/sjawhar/envoy/internal/listener/parttest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
)

type deleteAfterFirstRead struct {
	natsgo.JetStreamContext
	stream  string
	deleted func(error)
	once    sync.Once
}

func (d *deleteAfterFirstRead) StreamInfo(stream string, opts ...natsgo.JSOpt) (*natsgo.StreamInfo, error) {
	info, err := d.JetStreamContext.StreamInfo(stream, opts...)
	if stream == d.stream {
		d.once.Do(func() { d.deleted(err) })
	}
	return info, err
}

func TestABucketDeletedAfterATicksBucketReadIsReportedMissing(t *testing.T) {
	t.Parallel()
	failure := fmt.Errorf("the failing cache's own error: %w", natsgo.ErrStreamNotFound)
	failing := Cache{name: "failing", cache: faultyCache{ping: failure}}
	for _, row := range []struct {
		name          string
		before, after []Cache
		want          error
	}{
		{name: "alone"},
		{name: "after a cache that fails with its bucket there", before: []Cache{failing}, want: failure},
		{name: "before a cache that fails with its bucket there", after: []Cache{failing}, want: failure},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			client := parttest.OwningClient(t)
			ci := healthtest.OpenReadyCIStore(t, client)
			js, err := client.Conn.JetStream(testnats.MaxWait(t))
			if err != nil {
				t.Fatalf("open JetStream: %v", err)
			}
			var firstRead, deleteErr error
			reads := &deleteAfterFirstRead{JetStreamContext: js, stream: "KV_" + bus.CIStateBucket, deleted: func(err error) {
				firstRead = err
				deleteErr = js.DeleteKeyValue(bus.CIStateBucket)
			}}
			missing := &MissingBuckets{}
			caches := slices.Concat(row.before, Caches(ci, missing), row.after)
			logs := &cmdtest.LockedBuffer{}

			err = probeSelfHealth(t.Context(), logging.NewWithWriter("test", logs), reads, CopiedBuckets(true), missing, caches)
			if firstRead != nil || deleteErr != nil {
				t.Fatalf("the tick's first read of %s answered %v and its delete %v, want the bucket read there and then deleted", bus.CIStateBucket, firstRead, deleteErr)
			}
			if names := missing.list(); !slices.Equal(names, []string{bus.CIStateBucket}) {
				t.Fatalf("after the tick, missing = %v, want [%s] alone", names, bus.CIStateBucket)
			}
			if !strings.Contains(logs.String(), missingBucketLine) {
				t.Fatalf("the tick never logged %q:\n%s", missingBucketLine, logs.String())
			}
			var missingErr *bucketsMissingError
			if named := errors.As(err, &missingErr); named != (row.want == nil) || row.want != nil && !errors.Is(err, row.want) {
				t.Fatalf("the tick that lost %s answered %v, want %v, or the missing bucket where no other cache fails", bus.CIStateBucket, err, row.want)
			}
			if rebuilds := isUnrecoverableSelfHealthFailure(err, client, caches); rebuilds != (row.want != nil) {
				t.Fatalf("the monitor would rebuild for %v: %v, want %v", err, rebuilds, row.want != nil)
			}
		})
	}
}
