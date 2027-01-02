package kvwatch_test

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/kvwatch"
	"github.com/cybermonklabs/legion/packages/envoy/kvwatch/kvwatchtest"
)

type watchedBy struct {
	jetstream.KeyValue
	step watchStep
}

func (k watchedBy) Watch(ctx context.Context, _ string, _ ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
	return k.step(ctx, k.KeyValue)
}

func (k watchedBy) WatchFiltered(ctx context.Context, _ []string, _ ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
	return k.step(ctx, k.KeyValue)
}

type quietScan struct {
	kv        bus.KeyValue
	watch     watchStep
	filters   []string
	delivered int
	ends      bool
}

func (s quietScan) run(t *testing.T, opts ...kvwatch.ScanOption) (kvwatch.KeyScan, scanVisits, error) {
	t.Helper()
	type ended struct {
		scan kvwatch.KeyScan
		err  error
	}
	kv, idle, visits, done := s.kv, clocktest.New(time.Now()), make(scanVisits), make(chan ended, 1)
	if s.watch != nil {
		kv = bus.NewKeyValue(kv.Legacy(), watchedBy{KeyValue: kv.WatchHandle(), step: s.watch}, kv.Streams())
	}
	var stops kvwatch.ScanStops
	ctx := stops.Context(testwait.Context(t))
	go func() {
		var got ended
		if len(s.filters) == 0 {
			got.scan, got.err = kvwatch.ScanExistingKeysOn(ctx, kv, jetstream.AllKeys, "quiet scan", kvwatch.ScanIdleTimeout, idle, slog.Default(), visits.visit, opts...)
		} else {
			got.scan, got.err = kvwatch.ScanFilteredKeysOn(ctx, kv, s.filters, "quiet scan", kvwatch.ScanIdleTimeout, idle, slog.Default(), visits.visit, opts...)
		}
		done <- got
	}()
	if !s.ends {
		testwait.Until(t, "the scan to arm its idle wait after each record that its watch delivers", func() (int, bool) {
			return idle.Arms(), idle.Arms() > s.delivered
		})
		idle.Advance(kvwatch.ScanIdleTimeout)
	}
	got := testwait.Receive(t, "the scan to end, with its watch or once that is quiet for its limit", done)
	stops.Wait()
	return got.scan, visits, got.err
}

func damagedScanBucket(t *testing.T, history uint8, damaged []string, rows ...[2]string) bus.KeyValue {
	t.Helper()
	conn := kvwatchtest.StartDamaged(t, natsgo.KeyValueConfig{Bucket: testBucketName, History: history}, damaged, rows...)
	kv, err := bus.OpenKeyValue(testwait.Context(t), conn, jetStream(t, conn), testBucketName)
	if err != nil {
		t.Fatalf("open the bucket: %v", err)
	}
	return kv
}

func TestAScanOfAQuietBucketBesideADamagedRecordEnds(t *testing.T) {
	t.Parallel()
	before, after, damaged := [2]string{"w.before", "body-before"}, [2]string{"w.after", "body-after"}, [2]string{"w.damaged", damagedBody}
	for name, test := range map[string]struct {
		rows [][2]string
		want scanVisits
	}{
		"an older record":   {rows: [][2]string{before, damaged, after}, want: scanVisits{"w.before": 1, "w.after": 3}},
		"the newest record": {rows: [][2]string{before, after, damaged}, want: scanVisits{"w.before": 1, "w.after": 2}},
		"the only record":   {rows: [][2]string{damaged}, want: scanVisits{}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			kv := damagedScanBucket(t, 1, []string{damagedBody}, test.rows...)
			for _, filters := range [][]string{nil, {"w.before", "w.after", "w.damaged"}} {
				quiet := quietScan{kv: kv, filters: filters, delivered: len(test.want)}
				var unread []string
				for _, opts := range [][]kvwatch.ScanOption{nil, {kvwatch.ScanOnUnread(func(key string) { unread = append(unread, key) })}} {
					scan, visits, err := quiet.run(t, opts...)
					if err != nil || scan != (kvwatch.KeyScan{Puts: len(test.want)}) || !maps.Equal(visits, test.want) {
						t.Errorf("the scan under %v with %d options gave %+v, %v and visited %v; want each of %v and no error", filters, len(opts), scan, err, visits, test.want)
					}
				}
				if !slices.Equal(unread, []string{"w.damaged"}) {
					t.Errorf("the scan under %v named %v as unread, want w.damaged alone", filters, unread)
				}
				scan, _, err := quiet.run(t, kvwatch.ScanFailOnUnread())
				if !errors.Is(err, bus.ErrUnreadableSubject) || !strings.Contains(err.Error(), `"w.damaged"`) || scan != (kvwatch.KeyScan{}) {
					t.Errorf("the scan under %v that fails on an unread row gave %+v, %v; want no count and an error that names w.damaged", filters, scan, err)
				}
			}
		})
	}
}

func TestAScanThatItsWatchEndsNamesTheRecordItCouldNotRead(t *testing.T) {
	t.Parallel()
	kv := damagedScanBucket(t, 1, []string{damagedBody}, [2]string{"w.before", "body-before"}, [2]string{"w.damaged", damagedBody}, [2]string{"w.after", "body-after"})
	var unread []string
	scan, _, err := quietScan{kv: kv, watch: deliversOnly(2, true), ends: true}.run(t, kvwatch.ScanOnUnread(func(key string) { unread = append(unread, key) }))
	if err != nil || scan != (kvwatch.KeyScan{Puts: 2}) || !slices.Equal(unread, []string{"w.damaged"}) {
		t.Errorf("the scan gave %+v, %v and named %v as unread; want two records, no error and w.damaged", scan, err, unread)
	}
}

func TestAScanOfAQuietBucketTimesOutWhileAHealthyRecordIsOnItsWay(t *testing.T) {
	t.Parallel()
	newerOnItsWay := [][2]string{{"w.live", "older"}, {"w.before", "body-before"}, {"w.after", "body-after"}, {"w.live", "newer"}, {"w.damaged", damagedBody}}
	for name, test := range map[string]struct {
		damaged []string
		rows    [][2]string
		scan    quietScan
	}{
		"a newer record of a key that came": {
			damaged: []string{damagedBody}, rows: newerOnItsWay, scan: quietScan{watch: deliversOnly(3, false), delivered: 3},
		},
		"a newer record under the second filter alone": {
			damaged: []string{damagedBody}, rows: newerOnItsWay,
			scan: quietScan{watch: deliversOnly(3, false), filters: []string{"w.damaged", "w.live"}, delivered: 3},
		},
		"an older record that the watch left out": {
			damaged: []string{damagedBody},
			rows:    [][2]string{{"w.before", "body-before"}, {"w.late", "body-late"}, {"w.after", "body-after"}, {"w.damaged", damagedBody}},
			scan: quietScan{watch: func(ctx context.Context, kv jetstream.KeyValue) (jetstream.KeyWatcher, error) {
				return leaveOut{KeyValue: kv, key: "w.late"}.Watch(ctx, jetstream.AllKeys)
			}, delivered: 2},
		},
		"only the watch's end, beside no damaged record": {
			rows: [][2]string{{"w.before", "body-before"}, {"w.after", "body-after"}}, scan: quietScan{watch: deliversOnly(2, false), delivered: 2},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			test.scan.kv = damagedScanBucket(t, 2, test.damaged, test.rows...)
			if scan, _, err := test.scan.run(t); !errors.Is(err, kvwatch.ErrScanTimedOut) || scan != (kvwatch.KeyScan{}) {
				t.Errorf("the scan gave %+v, %v; want no count and %v", scan, err, kvwatch.ErrScanTimedOut)
			}
		})
	}
}
