package rolestore_test

import (
	"fmt"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/roleservice/storetest"
	"github.com/sjawhar/envoy/internal/rolestore"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAValueOfALeaseOrALinkIsDeletedByItsNumber(t *testing.T) {
	r := start(t)
	for bucket, want := range map[string]struct{ room, end, purges int32 }{
		bus.RoleLeasesBucket:     {room: 2, end: 3},
		bus.RoleSuccessionBucket: {room: 2, end: 3},
		bus.RoleGroupsBucket:     {purges: 1},
	} {
		t.Run(bucket, func(t *testing.T) {
			var deletes, purges atomic.Int32
			counts := func(url, call string, count *atomic.Int32) string {
				return testnats.StartPublishRewriteRelayOn(t, url, "$JS.API."+call+".KV_"+bucket, func(request []byte) ([]byte, error) {
					count.Add(1)
					return request, nil
				}).URL()
			}
			r.empty(t, "KV_"+bucket)
			key := role
			if bucket == bus.RoleGroupsBucket {
				key = bus.RoleGroupSmall
			}
			store := r.bucket(t, r.client(t, counts(counts(r.cluster.Servers[0].URL(), "STREAM.MSG.DELETE", &deletes), "STREAM.PURGE", &purges)), bucket)
			ctx := testwait.Context(t)
			last := uint64(0)
			for i := range rolestore.KeptValues + 2 {
				if landed, err := store.Write(ctx, key, storetest.Record(fmt.Sprint(i)), last); err != nil || !landed {
					t.Fatalf("write %d: %t (%v)", i, landed, err)
				}
				record, err := store.Read(ctx, key)
				if err != nil {
					t.Fatal(err)
				}
				last = record.Revision
			}
			if got := deletes.Swap(0); got != want.room {
				t.Errorf("%d writes of one key deleted %d values by number, want %d", rolestore.KeptValues+2, got, want.room)
			}
			if landed, err := store.Delete(ctx, key, last); err != nil || !landed {
				t.Fatalf("the delete: %t (%v)", landed, err)
			}
			if d, p := deletes.Load(), purges.Load(); d != want.end || p != want.purges {
				t.Errorf("the end of the key took %d deletes by number and %d purges, want %d and %d", d, p, want.end, want.purges)
			}
			if record, err := store.Read(ctx, key); err != nil || record.Found {
				t.Errorf("then the key holds %+v (%v)", record, err)
			}
		})
	}
}
