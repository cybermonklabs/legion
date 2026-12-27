package markers_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/roleservice/jsstore"
	"github.com/sjawhar/envoy/internal/roleservice/markers"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/rolelease"
)

var endedMarkers = []struct{ bucket, marker string }{
	{rolelease.LeaseBucket, markerKey},
	{rolelease.SuccessionBucket, "link.ses-new.ses-old"},
}

type grantedBucket struct {
	bucket   *jsstore.Bucket
	stream   jetstream.Stream
	refusals chan error
}

func startGrantedBucket(t *testing.T, name, marker, omitted string) *grantedBucket {
	t.Helper()
	grant := natsgrant.RoleStorage()
	if omitted != "" {
		kept := slices.DeleteFunc(slices.Clone(grant.Publish), func(allow string) bool { return allow == omitted })
		if len(kept) != len(grant.Publish)-1 {
			t.Fatalf("role storage allows %s %d times, want once", omitted, len(grant.Publish)-len(kept))
		}
		grant.Publish = kept
	}
	seed, public := testnats.User(t)
	hub := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: testnats.Grant{
		Publish:   testnats.GrantRules{Allow: grant.Publish, Deny: grant.PublishDeny},
		Subscribe: testnats.GrantRules{Allow: grant.Subscribe, Deny: grant.SubscribeDeny},
	}})
	admin := testnats.Connect(t, hub.AdminURL)
	t.Cleanup(admin.Close)
	js, err := jetstream.New(admin, testnats.RequestTimeout(t))
	must(t, err)
	stream, err := js.CreateStream(testnats.Context(t), jetstream.StreamConfig{
		Name: "KV_" + name, Subjects: []string{"$KV." + name + ".>"},
		Storage: jetstream.MemoryStorage, MaxMsgsPerSubject: 1, Discard: jetstream.DiscardNew,
		AllowDirect: true, AllowAtomicPublish: true, Metadata: map[string]string{"envoy_stream_id": "0123456789abcdef0123456789abcdef"},
	})
	must(t, err)
	g := &grantedBucket{stream: stream, refusals: make(chan error, 8)}
	conn, err := testnats.AwaitConnectSeed(t, hub.URL(), seed,
		nats.ReconnectBufSize(-1), nats.CustomInboxPrefix(natsgrant.RoleStorageInbox),
		nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) { g.refusals <- err }))
	must(t, err)
	t.Cleanup(conn.Close)
	g.bucket, err = jsstore.NewBucket(t.Context(), conn, name)
	must(t, err)
	_, err = g.bucket.Apply(testnats.Context(t), rolelease.NewBatch(name, nil, rolelease.DeleteOp(marker, 0)))
	must(t, err)
	return g
}

func (g *grantedBucket) run(t *testing.T, call func(context.Context) error) (refused, err error) {
	t.Helper()
	ctx, cancel := context.WithCancel(testnats.Context(t))
	defer cancel()
	seen := make(chan error, 1)
	go func() {
		select {
		case refusal := <-g.refusals:
			seen <- refusal
			cancel()
		case <-ctx.Done():
		}
	}()
	err = call(ctx)
	select {
	case refused = <-seen:
	default:
	}
	return refused, err
}

func requireRefusedCall(t *testing.T, refused, err error, call string) {
	t.Helper()
	seen := errors.Join(err, refused)
	if err == nil || !errors.Is(seen, nats.ErrPermissionViolation) || !strings.Contains(seen.Error(), `Publish to "`+strings.TrimSuffix(call, "*")) {
		t.Fatalf("without %s the collector ended with %v, and the server refused %v", call, err, refused)
	}
}

func TestAnAgedMarkerPassNeedsItsStorageGrants(t *testing.T) {
	for _, row := range endedMarkers {
		stream := "KV_" + row.bucket
		for _, omit := range []struct {
			name, call string
			purged     bool
			consumers  *int
		}{
			{"granted", "", true, new(0)},
			{"without-create", "$JS.API.CONSUMER.CREATE." + stream + ".*", false, nil},
			{"without-next", "$JS.API.CONSUMER.MSG.NEXT." + stream + ".*", false, nil},
			{"without-purge", "$JS.API.STREAM.PURGE." + stream, false, nil},
			{"without-delete", "$JS.API.CONSUMER.DELETE." + stream + ".*", true, new(1)},
		} {
			t.Run(row.bucket+"/"+omit.name, func(t *testing.T) {
				g := startGrantedBucket(t, row.bucket, row.marker, omit.call)
				timer, counted := clocktest.New(time.Now()), 0
				collector, err := markers.New(t.Context(), row.bucket, 7, g.bucket, timer, func(string) { counted++ })
				must(t, err)
				if complete, err := collector.Pass(testnats.Context(t)); complete || err != nil {
					t.Fatalf("the pass before any aged evidence = %t, %v", complete, err)
				}
				timer.Advance(100 * time.Second)
				var complete bool
				refused, err := g.run(t, func(ctx context.Context) error {
					var err error
					complete, err = collector.Pass(ctx)
					return err
				})
				if omit.call == "" {
					if !complete || err != nil || refused != nil || counted != 1 {
						t.Fatalf("the granted pass = %t, %v, counted %d, refused %v", complete, err, counted, refused)
					}
				} else {
					requireRefusedCall(t, refused, err, omit.call)
					if complete || counted != 0 {
						t.Fatalf("a refused pass completed: %t, counted %d", complete, counted)
					}
				}
				_, err = g.stream.GetLastMsgForSubject(testnats.Context(t), "$KV."+row.bucket+"."+row.marker)
				if purged := errors.Is(err, jetstream.ErrMsgNotFound); purged != omit.purged || !purged && err != nil {
					t.Fatalf("the marker's purge = %t, want %t: %v", purged, omit.purged, err)
				}
				if omit.consumers == nil {
					return
				}
				info, err := g.stream.Info(testnats.Context(t))
				must(t, err)
				if info.State.Consumers != *omit.consumers {
					t.Fatalf("the pass left %d consumers, want %d", info.State.Consumers, *omit.consumers)
				}
			})
		}
	}
}

func TestAScanToTheTailNeedsItsConsumerInfoGrant(t *testing.T) {
	for _, row := range endedMarkers {
		for name, omitted := range map[string]string{"granted": "", "without-info": "$JS.API.CONSUMER.INFO.KV_" + row.bucket + ".*"} {
			t.Run(row.bucket+"/"+name, func(t *testing.T) {
				g := startGrantedBucket(t, row.bucket, row.marker, omitted)
				tail, err := g.bucket.Info(testnats.Context(t))
				must(t, err)
				var next uint64
				var seen []string
				refused, err := g.run(t, func(ctx context.Context) error {
					var err error
					next, err = g.bucket.Scan(ctx, tail.FirstSequence, tail.LastSequence+1, func(entry jsstore.ScanEntry) error {
						seen = append(seen, entry.Key)
						return nil
					})
					return err
				})
				if !slices.Equal(seen, []string{row.marker}) {
					t.Fatalf("the scan visited %q, want %s alone", seen, row.marker)
				}
				if omitted != "" {
					requireRefusedCall(t, refused, err, omitted)
				} else if err != nil || refused != nil || next != tail.LastSequence+1 {
					t.Fatalf("the granted scan = %d, %v, refused %v", next, err, refused)
				}
			})
		}
	}
}
