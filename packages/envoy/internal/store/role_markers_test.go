package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// markerRig uses real scans and purges. Only the server's reported time moves on a fake;
// timestamps still originate in real stored records. Neither watcher runs a timed repair.
// A saved scan may have older marker times, modelling the backlog without sleeping 100 seconds.
type markerRig struct {
	t *testing.T
	*repairRig
	js        natsgo.JetStreamContext
	collector *roleMarkerCollector
	server    *clocktest.Fake
	loop      *clocktest.Fake
	streams   *markerStreams
	logs      *logtest.Buffer
}

type markerStreams struct {
	jetstream.JetStream
	mu      sync.Mutex
	now     func() time.Time
	change  func(*jetstream.StreamInfo)
	before  func(context.Context)
	failure error
	reads   int
}

type markerStream struct {
	jetstream.Stream
	info *jetstream.StreamInfo
}

func (s markerStream) CachedInfo() *jetstream.StreamInfo { return s.info }

func (s *markerStreams) Stream(ctx context.Context, name string) (jetstream.Stream, error) {
	stream, err := s.JetStream.Stream(ctx, name)
	if err != nil {
		return nil, err
	}
	info := *stream.CachedInfo()
	s.mu.Lock()
	s.reads++
	info.TimeStamp = s.now()
	change, before := s.change, s.before
	failure := s.failure
	s.mu.Unlock()
	if change != nil {
		change(&info)
	}
	if before != nil {
		before(ctx)
	}
	if failure != nil {
		return nil, failure
	}
	return markerStream{stream, &info}, nil
}

func newMarkerRig(t *testing.T) *markerRig {
	t.Helper()
	rig := newRepairRig(t, nil, WithRoleClaimWatch(kvwatch.WithStreamProbeInterval(0)))
	return markerRigOn(t, rig)
}

func markerRigOn(t *testing.T, rig *repairRig) *markerRig {
	t.Helper()
	logs := &logtest.Buffer{}
	rig.reg.log = slog.New(slog.NewJSONHandler(logs, nil))
	js, err := rig.conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	initial, err := rig.reg.roles().ReadStreamState(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if initial.TimeStamp.IsZero() || initial.MaxMsgsPerSubject != 1 {
		t.Fatalf("the real stream info lost its timestamp or per-subject limit: %+v", initial)
	}
	server := clocktest.New(initial.TimeStamp)
	loop := clocktest.New(initial.TimeStamp)
	rig.reg.timers = loop
	streams := &markerStreams{JetStream: rig.reg.roles().Streams(), now: server.Now}
	kv := rig.reg.roles()
	rig.reg.roleKV = bus.NewKeyValue(kv.Legacy(), kv.WatchHandle(), streams)
	return &markerRig{t: t, repairRig: rig, js: js, server: server, loop: loop, streams: streams, logs: logs,
		collector: &roleMarkerCollector{log: rig.reg.logger(), clock: loop, purgeAge: roleMarkerPurgeAge}}
}

func (rig *markerRig) tick() {
	rig.t.Helper()
	due := rig.loop.Now().Add(time.Second)
	rig.loop.AwaitArmedAt(rig.t, "the next role reap", due)
	rig.loop.Advance(time.Second)
}

func (rig *markerRig) claim(key string) uint64 {
	rig.t.Helper()
	revision, err := rig.roles.Put(key, []byte(`{"holder_session_id":"ses_kept","renewed_at":1700000000000}`))
	if err != nil {
		rig.t.Fatal(err)
	}
	return revision
}

func (rig *markerRig) marker(key string) uint64 {
	rig.t.Helper()
	if err := rig.roles.Delete(key); err != nil {
		rig.t.Fatal(err)
	}
	entry, err := rig.js.GetLastMsg("KV_"+bus.RoleClaimBucket, "$KV."+bus.RoleClaimBucket+"."+key, natsgo.DirectGet())
	if err != nil {
		rig.t.Fatal(err)
	}
	// Start each artificial age at an observed server write, not at the rig's construction:
	// even a large backlog takes a variable amount of real network time to seed.
	if entry.Time.After(rig.server.Now()) {
		rig.server.Set(entry.Time)
	}
	return entry.Sequence
}

func (rig *markerRig) scan(old ...string) (bus.StreamState, roleRecords) {
	rig.t.Helper()
	kv := rig.reg.roles()
	read, err := kv.ReadStreamState(rig.t.Context())
	if err != nil {
		rig.t.Fatal(err)
	}
	records, err := rig.reg.roleRecordsUntil(rig.t.Context(), kv)
	if err != nil {
		rig.t.Fatal(err)
	}
	for i := range records.markers {
		if slices.Contains(old, records.markers[i].key) {
			records.markers[i].created = read.TimeStamp.Add(-2 * roleMarkerPurgeAge)
		}
	}
	return read, records
}

func (rig *markerRig) collect(read bus.StreamState, records roleRecords, purges *markerPurges) roleMarkerReport {
	rig.t.Helper()
	report, err := rig.collectWith(rig.t.Context(), read, records, purges)
	if err != nil {
		rig.t.Fatal(err)
	}
	return report
}

type markerPurgeConnection struct {
	jetstream.JetStream
	conn *natsgo.Conn
}

func (s markerPurgeConnection) Conn() *natsgo.Conn { return s.conn }

func (rig *markerRig) collectWith(ctx context.Context, read bus.StreamState, records roleRecords, purges *markerPurges) (roleMarkerReport, error) {
	rig.t.Helper()
	if purges == nil {
		return rig.collector.collectRoleMarkers(ctx, rig.reg.roles(), read, records)
	}
	type request struct {
		subject string
		body    []byte
		reply   chan []byte
	}
	requests := make(chan request)
	done := make(chan struct{})
	defer close(done)
	conn, err := natsgo.Connect(natsgo.DefaultURL, natsgo.NoReconnect(), natsgo.Name(rig.t.Name()),
		natsgo.InProcessServer(emptyKeyList{answer: func(subject string, body []byte) []byte {
			incoming := request{subject: subject, body: body, reply: make(chan []byte, 1)}
			select {
			case requests <- incoming:
			case <-done:
				return nil
			}
			select {
			case answer := <-incoming.reply:
				return answer
			case <-done:
				return nil
			}
		}}))
	if err != nil {
		rig.t.Fatal(err)
	}
	defer conn.Close()
	kv := rig.reg.roles()
	kv = bus.NewKeyValue(kv.Legacy(), kv.WatchHandle(), markerPurgeConnection{JetStream: kv.Streams(), conn: conn})
	type result struct {
		report roleMarkerReport
		err    error
	}
	returned := make(chan result, 1)
	go func() {
		report, err := rig.collector.collectRoleMarkers(ctx, kv, read, records)
		returned <- result{report: report, err: err}
	}()
	giveUp := testwait.Context(rig.t)
	for {
		select {
		case incoming := <-requests:
			incoming.reply <- purges.answer(rig, incoming.subject, incoming.body)
		case result := <-returned:
			return result.report, result.err
		case <-giveUp.Done():
			rig.t.Fatal("the role marker collection did not return")
		}
	}
}

func (rig *markerRig) wantKeys(want ...string) {
	rig.t.Helper()
	ops := bucketOps(rig.t, rig.roles)
	got := make([]string, 0, len(ops))
	for key := range ops {
		got = append(got, key)
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		rig.t.Fatalf("stored keys = %v, want %v", got, want)
	}
}

// The stand-in receives requestMarkerPurge's real request and forwards its bytes to JetStream.
// Hooks run on the collecting test goroutine, before the real request or its reply is delivered.
type markerPurges struct {
	requests []natsgo.StreamPurgeRequest
	before   func(int, string, *natsgo.StreamPurgeRequest) error
	after    func(int)
	silent   bool
}

func (p *markerPurges) answer(rig *markerRig, subject string, body []byte) []byte {
	rig.t.Helper()
	if subject != "$JS.API.STREAM.PURGE.KV_"+bus.RoleClaimBucket {
		rig.t.Fatalf("unexpected purge API subject %q", subject)
	}
	var request natsgo.StreamPurgeRequest
	if err := json.Unmarshal(body, &request); err != nil {
		rig.t.Fatal(err)
	}
	p.requests = append(p.requests, request)
	n := len(p.requests)
	if p.before != nil {
		if err := p.before(n, "KV_"+bus.RoleClaimBucket, &request); err != nil {
			api := &natsgo.APIError{Code: 503, Description: err.Error()}
			var reported *natsgo.APIError
			if errors.As(err, &reported) {
				api = reported
			}
			answer, marshalErr := json.Marshal(struct {
				Error *natsgo.APIError `json:"error"`
			}{Error: api})
			if marshalErr != nil {
				rig.t.Fatal(marshalErr)
			}
			return answer
		}
	}
	if p.silent {
		return nil
	}
	answer, err := rig.conn.RequestWithContext(testnats.Context(rig.t), subject, body)
	if err != nil {
		rig.t.Fatal(err)
	}
	if p.after != nil {
		p.after(n)
	}
	return answer.Data
}

// IncludeHistory makes the real server deliver successive operations of the same key.
// The reaper must retain its newest record, not count a put and its marker independently.
// watches counts the watches opened through it: the newest record wins without history too, so
// only that count shows the scan asked for history at all.
type markerHistory struct {
	jetstream.KeyValue
	watches *atomic.Int32
}

func (k markerHistory) Watch(ctx context.Context, keys string, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
	k.watches.Add(1)
	return k.KeyValue.Watch(ctx, keys, append(opts, jetstream.IncludeHistory())...)
}

func TestEveryRoleScanKeepsOnlyTheNewestRecordOfAKey(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name           string
		kept, revision uint64
		held, replaces bool
	}{
		{name: "first delivery", revision: 7, replaces: true},
		{name: "higher revision", kept: 7, held: true, revision: 8, replaces: true},
		{name: "duplicate delivery", kept: 7, held: true, revision: 7},
		{name: "older delivery", kept: 7, held: true, revision: 6},
	} {
		if got := newerRevision(row.kept, row.held, row.revision); got != row.replaces {
			t.Errorf("%s: newerRevision(%d, %t, %d) = %t, want %t", row.name, row.kept, row.held, row.revision, got, row.replaces)
		}
	}
}

func TestTheRoleReapersScanReturnsEachMarkerBesideEachLiveClaim(t *testing.T) {
	t.Parallel()
	rig := newMarkerRig(t)
	for i := range 3 {
		rig.claim(fmt.Sprintf("claim_%d", i))
	}
	for i := range 4 {
		key := fmt.Sprintf("marker_%d", i)
		if i%2 == 0 {
			if err := rig.roles.Purge(key); err != nil {
				t.Fatal(err)
			}
		} else {
			rig.marker(key)
		}
	}
	_, records := rig.scan()
	if len(records.claims) != 3 || len(records.markers) != 4 {
		t.Fatalf("scan = %+v", records)
	}
	for _, marker := range records.markers {
		entry, err := rig.js.GetLastMsg("KV_"+bus.RoleClaimBucket, "$KV."+bus.RoleClaimBucket+"."+marker.key, natsgo.DirectGet())
		if err != nil || marker.revision != entry.Sequence || !marker.created.Equal(entry.Time) {
			t.Fatalf("marker %+v differs from stored record %v: %v", marker, entry, err)
		}
	}
	// Malformed live records must protect their revisions and remain reaper errors.
	if _, err := rig.roles.Put("malformed", []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	_, records = rig.scan()
	if len(records.claims) != 4 || len(records.markers) != 4 {
		t.Fatalf("malformed scan = %+v", records)
	}
	if !slices.ContainsFunc(records.claims, func(c scannedRoleClaim) bool { return c.Role == "malformed" && errors.Is(c.Err, ErrMalformedRoleClaim) }) {
		t.Fatal("the malformed live record disappeared from the reaper's claims")
	}
	info, err := rig.js.StreamInfo("KV_envoy_roles")
	if err != nil {
		t.Fatal(err)
	}
	info.Config.MaxMsgsPerSubject = 4
	if _, err := rig.js.UpdateStream(&info.Config); err != nil {
		t.Fatal(err)
	}
	rig.claim("deleted_after_put")
	deleted := rig.marker("deleted_after_put")
	rig.claim("put_after_marker")
	rig.marker("put_after_marker")
	live := rig.claim("put_after_marker")
	kv := rig.reg.roles()
	var watches atomic.Int32
	records, err = rig.reg.roleRecordsUntil(t.Context(), bus.NewKeyValue(kv.Legacy(), markerHistory{KeyValue: kv.WatchHandle(), watches: &watches}, kv.Streams()))
	if err != nil {
		t.Fatal(err)
	}
	if watches.Load() == 0 {
		t.Fatal("the reaper's scan opened no watch through the history handle, so the check below read no key's earlier operations")
	}
	if len(records.claims) != 5 || len(records.markers) != 5 ||
		!slices.ContainsFunc(records.claims, func(c scannedRoleClaim) bool { return c.Role == "put_after_marker" && c.Claim.Revision == live }) ||
		!slices.ContainsFunc(records.markers, func(m roleMarker) bool { return m.key == "deleted_after_put" && m.revision == deleted }) {
		t.Fatalf("the newest operation did not win: %+v", records)
	}
}

func TestARolePassPurgesEveryMarkerPastThePurgeAgeAndKeepsEveryClaim(t *testing.T) {
	t.Parallel()
	rig := newMarkerRig(t)
	rig.marker("below")
	malformed, err := rig.roles.Put("malformed", []byte(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	kept := rig.claim("live")
	rig.marker("above")
	rig.marker("young")
	read, records := rig.scan("below", "above")
	report := rig.collect(read, records, nil)
	if report.found != 3 || report.floorPurged != 1 || report.subjectPurged != 1 || report.young != 1 || report.live != 2 || report.floor != malformed {
		t.Fatalf("report = %+v", report)
	}
	rig.wantKeys("live", "young", "malformed")
	entry, err := rig.roles.Get("live")
	if err != nil || entry.Revision() != kept {
		t.Fatalf("live = %v, %v", entry, err)
	}
}

func TestTenThousandReleasedRolesLeaveNoMarkerPastThePurgeAge(t *testing.T) {
	t.Parallel()
	rig := newMarkerRig(t)
	for i := range 10_000 {
		key := fmt.Sprintf("released_%05d", i)
		rig.claim(key)
		rig.marker(key)
	}
	rig.server.Advance(2 * roleMarkerPurgeAge)
	read, records := rig.scan()
	if len(records.markers) != 10_000 {
		t.Fatalf("found %d markers", len(records.markers))
	}
	report := rig.collect(read, records, nil)
	if report.floorPurged != 10_000 {
		t.Fatalf("report = %+v", report)
	}
	rig.wantKeys()
}

func TestAClaimGrantedAfterTheMarkerSurvivesItsPurge(t *testing.T) {
	t.Parallel()
	rig := newMarkerRig(t)
	rig.claim("floor")
	rig.marker("rewritten")
	read, records := rig.scan("rewritten")
	revision := rig.claim("rewritten")
	rig.collect(read, records, nil)
	entry, err := rig.roles.Get("rewritten")
	if err != nil || entry.Revision() != revision {
		t.Fatalf("new claim = %v, %v", entry, err)
	}
}

func TestAClaimThatReachesTheCopyBetweenTheScanAndThePurgeStays(t *testing.T) {
	t.Parallel()
	rig := newMarkerRig(t)
	rig.claim("floor")
	rig.marker("rewritten")
	read, records := rig.scan("rewritten")
	purges := &markerPurges{before: func(_ int, _ string, _ *natsgo.StreamPurgeRequest) error {
		rig.claim("rewritten")
		rig.caughtUp()
		if got := holderOf(rig.reg, "rewritten"); got != "ses_kept" {
			t.Fatalf("holder = %q", got)
		}
		return nil
	}}
	rig.collect(read, records, purges)
	if got := holderOf(rig.reg, "rewritten"); got != "ses_kept" {
		t.Fatalf("purge removed the new cached holder %q", got)
	}
	rig.wantKeys("floor", "rewritten")
}

func TestAPurgedMarkerLeavesNoFenceEntry(t *testing.T) {
	t.Parallel()
	rig := newMarkerRig(t)
	rig.claim("floor")
	rig.marker("released")
	rig.caughtUp()
	rig.reg.holdersMu.RLock()
	before := rig.reg.roleHolders.FenceLen()
	rig.reg.holdersMu.RUnlock()
	read, records := rig.scan("released")
	rig.collect(read, records, nil)
	rig.reg.holdersMu.RLock()
	after := rig.reg.roleHolders.FenceLen()
	rig.reg.holdersMu.RUnlock()
	if before != 1 || after != before {
		t.Fatalf("fences before/after = %d/%d, want live claim alone", before, after)
	}
	// Purging an old marker cannot evict a later claim or its fence either.
	rig.claim("released")
	rig.caughtUp()
	rig.collect(read, records, nil)
	if got := holderOf(rig.reg, "released"); got != "ses_kept" {
		t.Fatalf("later holder = %q", got)
	}
	rig.reg.holdersMu.RLock()
	fences := rig.reg.roleHolders.FenceLen()
	rig.reg.holdersMu.RUnlock()
	if fences != 2 {
		t.Fatalf("a later claim lost its fence: %d, want 2", fences)
	}
}

func TestAPassPurgesTheMarkerOfTheLastReleaseWhenNothingIsWrittenAfterIt(t *testing.T) {
	t.Parallel()
	rig := newMarkerRig(t)
	rig.claim("last")
	last := rig.marker("last")
	rig.server.Advance(roleMarkerPurgeAge + time.Second)
	read, records := rig.scan()
	if read.LastSeq != last {
		t.Fatalf("last sequence = %d, marker = %d", read.LastSeq, last)
	}
	rig.collect(read, records, nil)
	rig.wantKeys()
}

func TestAPassWithNoLiveClaimPurgesEveryOldMarkerBelowTheFloorInOneRequest(t *testing.T) {
	t.Parallel()
	for _, young := range []bool{false, true} {
		t.Run(fmt.Sprint(young), func(t *testing.T) {
			t.Parallel()
			rig := newMarkerRig(t)
			rig.marker("old_a")
			rig.marker("old_b")
			if young {
				rig.marker("young")
			}
			read, records := rig.scan("old_a", "old_b")
			purges := &markerPurges{}
			report := rig.collect(read, records, purges)
			if len(purges.requests) != 1 || purges.requests[0].Subject != "" || report.floorPurged != 2 {
				t.Fatalf("requests %v, report %+v", purges.requests, report)
			}
			if young {
				rig.wantKeys("young")
			} else {
				rig.wantKeys()
			}
		})
	}
}

func TestOldMarkersBelowARenewedClaimGoByTheFloorEveryPass(t *testing.T) {
	t.Parallel()
	rig := newMarkerRig(t)
	for pass := range 3 {
		key := fmt.Sprintf("old_%d", pass)
		rig.marker(key)
		floor := rig.claim("renewed")
		read, records := rig.scan(key)
		purges := &markerPurges{}
		report := rig.collect(read, records, purges)
		if report.floor != floor || report.floorPurged != 1 || len(purges.requests) != 1 || purges.requests[0].Subject != "" {
			t.Fatalf("pass %d: %+v, %v", pass, report, purges.requests)
		}
		rig.wantKeys("renewed")
		rig.server.Advance(90 * time.Second)
	}
}

func TestAYoungMarkerCapsTheFloorAndOldMarkersAboveItGoBySubject(t *testing.T) {
	t.Parallel()
	rig := newMarkerRig(t)
	rig.marker("below")
	floor := rig.marker("young")
	upper := rig.marker("above")
	read, records := rig.scan("below", "above")
	purges := &markerPurges{}
	report := rig.collect(read, records, purges)
	if report.floor != floor || report.deciding != "young marker" || report.floorPurged != 1 || report.subjectPurged != 1 || len(purges.requests) != 2 || purges.requests[1].Subject != "$KV.envoy_roles.above" || purges.requests[1].Sequence != upper+1 {
		t.Fatalf("%+v, %v", report, purges.requests)
	}
	rig.wantKeys("young")
}

func TestAFloorThatDidNotRunPurgesEveryOldMarkerBySubject(t *testing.T) {
	t.Parallel()
	for _, limit := range []int64{1, 2} {
		t.Run(fmt.Sprint(limit), func(t *testing.T) {
			t.Parallel()
			rig := newMarkerRig(t)
			if limit == 1 {
				rig.claim("floor")
			}
			rig.marker("old_a")
			rig.marker("old_b")
			if limit == 2 {
				info, err := rig.js.StreamInfo("KV_" + bus.RoleClaimBucket)
				if err != nil {
					t.Fatal(err)
				}
				info.Config.MaxMsgsPerSubject = limit
				if _, err := rig.js.UpdateStream(&info.Config); err != nil {
					t.Fatal(err)
				}
			}
			read, records := rig.scan("old_a", "old_b")
			purges := &markerPurges{}
			report := rig.collect(read, records, purges)
			if report.floorPurged != 0 || report.subjectPurged != 2 || len(purges.requests) != 2 {
				t.Fatalf("%+v, %v", report, purges.requests)
			}
			for _, request := range purges.requests {
				if request.Subject == "" {
					t.Fatal("a skipped floor was sent")
				}
			}
			if limit == 1 {
				rig.wantKeys("floor")
			} else {
				rig.wantKeys()
			}
		})
	}
	t.Run("the fresh history limit refuses the planned floor", func(t *testing.T) {
		t.Parallel()
		rig := newMarkerRig(t)
		rig.marker("old")
		rig.claim("live")
		read, records := rig.scan("old")
		rig.streams.change = func(info *jetstream.StreamInfo) { info.Config.MaxMsgsPerSubject = 2 }
		purges := &markerPurges{}
		report := rig.collect(read, records, purges)
		if len(purges.requests) != 0 || !strings.Contains(report.reason, "per-subject limit") {
			t.Fatalf("%+v, %v", report, purges.requests)
		}
		rig.wantKeys("old", "live")
	})
}

func TestAPurgeWithoutAnAnswerEndsTheBatch(t *testing.T) {
	t.Parallel()
	for _, ending := range []string{"request deadline", "reaper context", "API error response"} {
		t.Run(ending, func(t *testing.T) {
			t.Parallel()
			rig := newMarkerRig(t)
			rig.claim("floor")
			rig.marker("a")
			rig.marker("b")
			read, records := rig.scan("a", "b")
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			api := &natsgo.APIError{Code: 503, ErrorCode: 10007, Description: "the server refused the purge"}
			want := error(context.DeadlineExceeded)
			purges := &markerPurges{silent: true, before: func(int, string, *natsgo.StreamPurgeRequest) error {
				switch ending {
				case "request deadline":
					rig.loop.Advance(bus.RequestTimeout)
				case "reaper context":
					cancel()
				case "API error response":
					return api
				}
				return nil
			}}
			if ending == "reaper context" {
				want = context.Canceled
			} else if ending == "API error response" {
				want = api
			}
			report, err := rig.collectWith(ctx, read, records, purges)
			if ending == "API error response" {
				var response *natsgo.APIError
				if !errors.As(err, &response) || *response != *api {
					t.Fatalf("purge error = %v, want API response %+v", err, api)
				}
			} else if !errors.Is(err, want) {
				t.Fatalf("purge error = %v, want %v", err, want)
			}
			if len(purges.requests) != 1 || report.floorPurged != 0 || report.subjectPurged != 0 {
				t.Fatalf("%+v, %v, %v", report, err, purges.requests)
			}
			var line map[string]any
			if err := json.Unmarshal([]byte(rig.logs.Lines(`"msg":"role markers collected"`)), &line); err != nil {
				t.Fatalf("read the pass line: %v; %s", err, rig.logs.String())
			}
			if cause, ok := line["error"].(string); !ok || !strings.Contains(cause, want.Error()) {
				t.Fatalf("the pass line lost its error %v: %v", want, line)
			}
			if strings.Contains(rig.logs.String(), "permission denied") {
				t.Fatal(rig.logs.String())
			}
			rig.wantKeys("floor", "a", "b")
		})
	}
}

func TestAClaimWrittenAtTheFloorJustBeforeTheFloorPurgeStays(t *testing.T) {
	t.Parallel()
	rig := newMarkerRig(t)
	rig.marker("old")
	read, records := rig.scan("old")
	purges := &markerPurges{before: func(_ int, _ string, request *natsgo.StreamPurgeRequest) error {
		if revision := rig.claim("arrived"); revision != request.Sequence || revision != read.LastSeq+1 {
			t.Fatalf("claim %d, floor %d", revision, request.Sequence)
		}
		return nil
	}}
	rig.collect(read, records, purges)
	rig.wantKeys("arrived")
}

func TestThePurgeKeepsWorkingWhenLiveClaimsAreNeverRewritten(t *testing.T) {
	t.Parallel()
	rig := newMarkerRig(t)
	first := rig.claim("never_renewed")
	for pass := range 3 {
		key := fmt.Sprintf("old_%d", pass)
		rig.marker(key)
		read, records := rig.scan(key)
		report := rig.collect(read, records, nil)
		if report.floor != first || report.subjectPurged != 1 {
			t.Fatalf("pass %d: %+v", pass, report)
		}
		rig.server.Advance(90 * time.Second)
		rig.wantKeys("never_renewed")
	}
}

func TestTheFirstPassPurgesTheBacklogBelowTheFloorInOneRequest(t *testing.T) {
	t.Parallel()
	rig := newMarkerRig(t)
	for i := range 5_000 {
		rig.marker(fmt.Sprintf("backlog_%05d", i))
	}
	rig.claim("live")
	rig.server.Advance(2 * roleMarkerPurgeAge)
	read, records := rig.scan()
	purges := &markerPurges{}
	report := rig.collect(read, records, purges)
	if report.floorPurged != 5_000 || len(purges.requests) != 1 || purges.requests[0].Subject != "" {
		t.Fatalf("%+v, %v", report, purges.requests)
	}
	rig.wantKeys("live")
}

func TestALateClaimPlannedBeforeAReleaseStaysRefusedWhileTheMarkerIsYoungerThanThePurgeAge(t *testing.T) {
	t.Parallel()
	rig := newMarkerRig(t)
	planned, err := rig.reg.roles().GetLatest("released")
	if !errors.Is(err, natsgo.ErrKeyNotFound) || planned.Revision != 0 {
		t.Fatalf("the plan did not read an absent key: %+v, %v", planned, err)
	}
	rig.claim("released")
	rig.marker("released")
	rig.claim("later_live")
	read, records := rig.scan()
	rig.collect(read, records, nil)
	if _, err := rig.roles.Update("released", []byte("ses_late"), planned.Revision); !bus.IsCASConflict(err) {
		t.Fatalf("late claim = %v, want conflict", err)
	}
	rig.wantKeys("released", "later_live")
	// Control: without the retained marker that same zero-revision plan could recreate the key.
	rig.server.Advance(roleMarkerPurgeAge + time.Second)
	read, records = rig.scan()
	rig.collect(read, records, nil)
	if _, err := rig.roles.Update("released", []byte("ses_late"), planned.Revision); err != nil {
		t.Fatalf("the purged-marker control still refused the zero-revision plan: %v", err)
	}
}

func TestARoleMarkersAgeIsTheServersTimeOfThePassMinusItsStoredTime(t *testing.T) {
	t.Parallel()
	rig := newMarkerRig(t)
	rig.reg.now = func() time.Time { return rig.server.Now().Add(-time.Hour) }
	rig.marker("released")
	rig.server.Advance(roleMarkerPurgeAge + time.Second)
	read, records := rig.scan()
	if rig.reg.now().After(records.markers[0].created) {
		t.Fatal("listener clock is not behind the marker")
	}
	rig.collect(read, records, nil)
	rig.wantKeys()
	t.Run("each subject uses its fresh server time", func(t *testing.T) {
		t.Parallel()
		rig := newMarkerRig(t)
		rig.claim("floor")
		rig.marker("old")
		read, records := rig.scan("old")
		rig.server.Set(records.markers[0].created.Add(roleMarkerPurgeAge / 2))
		purges := &markerPurges{}
		report := rig.collect(read, records, purges)
		if len(purges.requests) != 0 || !strings.Contains(report.reason, "fresh server time") {
			t.Fatalf("%+v, %v", report, purges.requests)
		}
		rig.wantKeys("floor", "old")
	})
	for _, live := range []bool{false, true} {
		for _, timestamp := range []string{"missing", "backward leaves a covered marker young", "backward precedes markers", "valid"} {
			t.Run(fmt.Sprintf("floor/live=%t/%s", live, timestamp), func(t *testing.T) {
				t.Parallel()
				rig := newMarkerRig(t)
				rig.marker("old_a")
				rig.marker("old_b")
				var claimRevision uint64
				if live {
					claimRevision = rig.claim("live")
				}
				read, records := rig.scan("old_a", "old_b")
				// Both markers are old at read 1. The first stays old when a backward
				// clock step leaves the second young, so checking just one is insufficient.
				records.markers[0].created = read.TimeStamp.Add(-3 * roleMarkerPurgeAge)
				fresh := read.TimeStamp
				switch timestamp {
				case "missing":
					fresh = time.Time{}
				case "backward leaves a covered marker young":
					fresh = read.TimeStamp.Add(-3 * roleMarkerPurgeAge / 2)
				case "backward precedes markers":
					fresh = read.TimeStamp.Add(-4 * roleMarkerPurgeAge)
				}
				rig.streams.change = func(info *jetstream.StreamInfo) { info.TimeStamp = fresh }
				before := bucketState(t, rig.js, bus.RoleClaimBucket)
				purges := &markerPurges{}
				report := rig.collect(read, records, purges)
				floor := read.LastSeq + 1
				deciding := "scan prefix plus one"
				if live {
					floor, deciding = claimRevision, "live claim"
				}
				if report.floor != floor || report.deciding != deciding {
					t.Fatalf("the fresh age check changed the planned floor: %+v, want %d from %s", report, floor, deciding)
				}
				if timestamp == "valid" {
					if len(purges.requests) != 1 || purges.requests[0].Subject != "" || purges.requests[0].Sequence != floor ||
						report.floorPurged != 2 || report.subjectPurged != 0 || report.reason != "" {
						t.Fatalf("valid floor time: %+v, requests %v", report, purges.requests)
					}
					if live {
						rig.wantKeys("live")
					} else {
						rig.wantKeys()
					}
				} else {
					if len(purges.requests) != 0 || report.floorPurged != 0 || report.subjectPurged != 0 || !strings.Contains(report.reason, "fresh server time") {
						t.Fatalf("unproved floor age: %+v, requests %v", report, purges.requests)
					}
					if after := bucketState(t, rig.js, bus.RoleClaimBucket); after.FirstSeq != before.FirstSeq || after.LastSeq != before.LastSeq || after.Msgs != before.Msgs {
						t.Fatalf("a refused floor changed the stored stream: before %+v, after %+v", before, after)
					}
					if live {
						rig.wantKeys("old_a", "old_b", "live")
					} else {
						rig.wantKeys("old_a", "old_b")
					}
				}
				if live {
					entry, err := rig.roles.Get("live")
					if err != nil || entry.Revision() != claimRevision {
						t.Fatalf("the live claim changed: %v, %v", entry, err)
					}
				}
			})
		}
	}
}

func TestARolePurgeSendsTheStreamPurgeSubjectItsGrantMustAllow(t *testing.T) {
	t.Parallel()
	rig := newMarkerRig(t)
	rig.claim("floor")
	a := rig.marker("a")
	b := rig.marker("b")
	read, records := rig.scan("a", "b")
	requests, err := rig.conn.SubscribeSync("$JS.API.STREAM.PURGE.KV_envoy_roles")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = requests.Unsubscribe() })
	if err := rig.conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	before := rig.streams.reads
	first := newRoleHold()
	t.Cleanup(first.let)
	purges := &markerPurges{before: func(n int, name string, request *natsgo.StreamPurgeRequest) error {
		if name != "KV_envoy_roles" || request.Subject == "" || rig.streams.reads != before+n {
			return fmt.Errorf("purge %d lacks its own single stream info: %s %+v, reads %d", n, name, request, rig.streams.reads-before)
		}
		if n == 1 {
			close(first.reached)
			<-first.released
		}
		return nil
	}}
	finished := make(chan error, 1)
	go func() {
		_, err := rig.collectWith(t.Context(), read, records, purges)
		finished <- err
	}()
	testwait.Receive(t, "the first purge waiting for its answer", first.reached)
	if len(purges.requests) != 1 {
		t.Fatal("a second purge started while the first was unanswered")
	}
	first.let()
	if err := testwait.Receive(t, "the purge batch", finished); err != nil {
		t.Fatal(err)
	}
	for _, want := range []struct {
		key      string
		revision uint64
	}{{"a", a}, {"b", b}} {
		msg, err := requests.NextMsgWithContext(testwait.Context(t))
		if err != nil {
			t.Fatal(err)
		}
		if msg.Subject != "$JS.API.STREAM.PURGE.KV_envoy_roles" || !strings.Contains(string(msg.Data), `"filter":"$KV.envoy_roles.`+want.key+`"`) || !strings.Contains(string(msg.Data), fmt.Sprintf(`"seq":%d`, want.revision+1)) {
			t.Fatalf("wire purge = %s %s", msg.Subject, msg.Data)
		}
	}
	testAdmittedRolePurges(t)
}

func TestAPurgeBatchStopsOnARaftGroupChangeWithTheSameCreatedTime(t *testing.T) {
	t.Parallel()
	rig := newMarkerRig(t)
	rig.claim("floor")
	rig.marker("a")
	rig.marker("b")
	read, records := rig.scan("a", "b")
	purges := &markerPurges{after: func(int) {
		rig.streams.change = func(info *jetstream.StreamInfo) { info.Cluster = &jetstream.ClusterInfo{RaftGroup: "replacement"} }
	}}
	report := rig.collect(read, records, purges)
	if len(purges.requests) != 1 || !strings.Contains(report.reason, "identity") {
		t.Fatalf("%+v, %v", report, purges.requests)
	}
	rig.wantKeys("floor", "b")
}

func TestABucketRecreatedDuringABatchEndsItBeforeTheNextPurge(t *testing.T) {
	t.Parallel()
	rig := newMarkerRig(t)
	rig.claim("floor")
	rig.marker("a")
	rig.marker("b")
	read, records := rig.scan("a", "b")
	purges := &markerPurges{after: func(int) {
		if err := rig.js.DeleteKeyValue(bus.RoleClaimBucket); err != nil {
			t.Fatal(err)
		}
		rig.roles = testnats.RecreateKeyValue(t, rig.js, &natsgo.KeyValueConfig{Bucket: bus.RoleClaimBucket, Storage: natsgo.FileStorage})
		rig.claim("b")
	}}
	report := rig.collect(read, records, purges)
	if len(purges.requests) != 1 || !strings.Contains(report.reason, "identity") {
		t.Fatalf("%+v, %v", report, purges.requests)
	}
	if strings.Count(rig.logs.String(), `"reason":"the stream identity changed"`) != 1 {
		t.Fatal(rig.logs.String())
	}
	rig.wantKeys("b")
}

func TestASequenceRollbackDuringABatchEndsIt(t *testing.T) {
	t.Parallel()
	for _, field := range []string{"first", "last", "failed stream check"} {
		t.Run(field, func(t *testing.T) {
			t.Parallel()
			rig := newMarkerRig(t)
			rig.marker("below")
			rig.claim("floor")
			rig.marker("a")
			rig.marker("b")
			read, records := rig.scan("below", "a", "b")
			purges := &markerPurges{after: func(n int) {
				if n == 2 {
					if field == "failed stream check" {
						rig.streams.failure = errRefusedByTheTest
						return
					}
					rig.streams.change = func(info *jetstream.StreamInfo) {
						if field == "first" {
							info.State.FirstSeq = read.FirstSeq
						} else {
							info.State.LastSeq = read.LastSeq - 1
						}
					}
				}
			}}
			report := rig.collect(read, records, purges)
			wantReason := "backward"
			if field == "failed stream check" {
				wantReason = "stream check failed"
			}
			if len(purges.requests) != 2 || !strings.Contains(report.reason, wantReason) {
				t.Fatalf("%+v, %v", report, purges.requests)
			}
			rig.wantKeys("floor", "b")
		})
	}
}

func TestARolePassChangesNoSettingOfTheBucket(t *testing.T) {
	t.Parallel()
	rig := newMarkerRig(t)
	rig.marker("old")
	rig.claim("live")
	before, err := rig.js.StreamInfo("KV_envoy_roles")
	if err != nil {
		t.Fatal(err)
	}
	read, records := rig.scan("old")
	rig.collect(read, records, nil)
	after, err := rig.js.StreamInfo("KV_envoy_roles")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(before.Config, after.Config) {
		t.Fatalf("configuration changed: before %+v, after %+v", before.Config, after.Config)
	}
}

func TestTheCollectorRunsOnTheReapersScanAndAddsNoRead(t *testing.T) {
	t.Parallel()
	rig := newMarkerRig(t)
	rig.marker("old")
	rig.claim("live")
	rig.server.Advance(2 * roleMarkerPurgeAge)
	creates := testnats.FollowConsumerCreates(t, rig.conn, "KV_envoy_roles")
	ctx, cancel := context.WithCancel(t.Context())
	done := rig.reg.StartRoleClaimReaper(ctx, func(string) bool { return true }, time.Second, time.Hour, time.Hour)
	t.Cleanup(func() { cancel(); testwait.Receive(t, "role reaper shutdown", done) })
	rig.tick()
	testwait.Until(t, "the marker batch to finish", func() (string, bool) {
		logs := rig.logs.String()
		return logs, strings.Contains(logs, "role markers collected")
	})
	cancel()
	testwait.Receive(t, "role reaper shutdown", done)
	got := creates.Take(t)
	if len(got) != 1 {
		t.Fatalf("one reaper pass created %d consumers, want its one scan: %+v", len(got), got)
	}
}

func TestALongPurgeBatchDoesNotDelayTheNextReap(t *testing.T) {
	t.Parallel()
	rig := newMarkerRig(t)
	rig.marker("old")
	rig.claim("live")
	rig.server.Advance(2 * roleMarkerPurgeAge)
	held := newRoleHold()
	rig.streams.before = func(ctx context.Context) {
		// Read 1 precedes the scan; read 2 starts the independent purge batch.
		rig.streams.mu.Lock()
		n := rig.streams.reads
		rig.streams.mu.Unlock()
		if n == 2 {
			close(held.reached)
			select {
			case <-held.released:
			case <-ctx.Done():
			}
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := rig.reg.StartRoleClaimReaper(ctx, func(string) bool { return false }, time.Second, 0, 0)
	t.Cleanup(func() { cancel(); held.let(); testwait.Receive(t, "role reaper shutdown", done) })
	rig.tick()
	testwait.Receive(t, "the held purge check", held.reached)
	rig.claim("expired")
	rig.tick()
	testwait.Until(t, "the next reap and its busy-batch report", func() (string, bool) {
		logs := rig.logs.String()
		_, err := rig.roles.Get("expired")
		return logs, errors.Is(err, natsgo.ErrKeyNotFound) && strings.Contains(logs, "role marker collection skipped")
	})
	cancel()
	held.let()
	testwait.Receive(t, "role reaper shutdown", done)
}

func TestRoleReaperShutdownWaitsForItsPurgeBatch(t *testing.T) {
	t.Parallel()
	rig := newMarkerRig(t)
	rig.marker("old")
	rig.server.Advance(2 * roleMarkerPurgeAge)
	started, cleanup := newRoleHold(), newRoleHold()
	rig.streams.before = func(ctx context.Context) {
		rig.streams.mu.Lock()
		n := rig.streams.reads
		rig.streams.mu.Unlock()
		if n == 2 {
			close(started.reached)
			<-ctx.Done()
			close(cleanup.reached)
			<-cleanup.released
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := rig.reg.StartRoleClaimReaper(ctx, func(string) bool { return true }, time.Second, 0, 0)
	t.Cleanup(func() { cancel(); cleanup.let(); testwait.Receive(t, "role reaper shutdown", done) })
	rig.tick()
	testwait.Receive(t, "the running batch", started.reached)
	cancel()
	testwait.Receive(t, "the batch's final cleanup", cleanup.reached)
	select {
	case <-done:
		t.Fatal("shutdown passed the running batch's cleanup")
	default:
	}
	cleanup.let()
	testwait.Receive(t, "shutdown after batch cleanup", done)
	rig.wantKeys("old")
	t.Run("cancellation between two subjects sends no next request", func(t *testing.T) {
		t.Parallel()
		rig := newMarkerRig(t)
		rig.claim("floor")
		rig.marker("a")
		rig.marker("b")
		read, records := rig.scan("a", "b")
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		// The cancel lands at the stream check before the second subject, after the first
		// purge's answer reached the collector: cancelling while that answer is in flight would
		// race the request's own context against the reply.
		var purged atomic.Bool
		rig.streams.before = func(context.Context) {
			if purged.Load() {
				cancel()
			}
		}
		purges := &markerPurges{after: func(int) { purged.Store(true) }}
		report, err := rig.collectWith(ctx, read, records, purges)
		if err != nil || len(purges.requests) != 1 || report.subjectPurged != 1 || report.reason != "the reaper context ended" {
			t.Fatalf("%+v, %v, %v", report, err, purges.requests)
		}
		rig.wantKeys("floor", "b")
	})
}

// Read 1 is the leader's answer, while the reaper's saved scan stands for a consumer on a peer
// that has not applied K's claim. The floor must not pass the revision that scan delivered.
func TestARoleFloorKeepsAClaimItsScansPeerHasNotApplied(t *testing.T) {
	t.Parallel()
	rig := newMarkerRig(t)
	rig.marker("below")
	marker := rig.marker("k")
	_, records := rig.scan("below", "k")
	claim := rig.claim("k")
	read, err := rig.reg.roles().ReadStreamState(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if read.LastSeq != claim || records.prefix != marker || len(records.claims) != 0 {
		t.Fatalf("the forced lag was not established: read %+v, records %+v", read, records)
	}
	report := rig.collect(read, records, nil)
	entry, err := rig.roles.Get("k")
	if err != nil || entry.Revision() != claim {
		t.Fatalf("the floor purged the unseen claim at %d: %v, %v", claim, entry, err)
	}
	if report.floor != marker+1 || report.deciding != "scan prefix plus one" {
		t.Fatalf("the floor passed the scan's prefix: %+v", report)
	}
	rig.wantKeys("k")
}

func TestAMarkerBelowTheFreshFirstSequenceCostsNoSubjectRequest(t *testing.T) {
	t.Parallel()
	for _, history := range []int64{1, 2} {
		t.Run(fmt.Sprint(history), func(t *testing.T) {
			t.Parallel()
			rig := newMarkerRig(t)
			rig.marker("a")
			rig.marker("b")
			floor := rig.claim("live")
			if history != 1 {
				info, err := rig.js.StreamInfo("KV_" + bus.RoleClaimBucket)
				if err != nil {
					t.Fatal(err)
				}
				info.Config.MaxMsgsPerSubject = history
				if _, err := rig.js.UpdateStream(&info.Config); err != nil {
					t.Fatal(err)
				}
			}
			read, records := rig.scan("a", "b")
			// Another listener removes both markers after this scan, before its fresh check.
			if err := rig.js.PurgeStream(read.Name, &natsgo.StreamPurgeRequest{Sequence: floor}); err != nil {
				t.Fatal(err)
			}
			before := rig.streams.reads
			purges := &markerPurges{}
			report := rig.collect(read, records, purges)
			if len(purges.requests) != 0 || rig.streams.reads != before+1 ||
				report.floorPurged != 0 || report.subjectPurged != 0 {
				t.Fatalf("history %d: requests %v, reads %d, report %+v", history, purges.requests, rig.streams.reads-before, report)
			}
			rig.wantKeys("live")
		})
	}
}

func TestEachRolePassLineCarriesItsPurgeError(t *testing.T) {
	t.Parallel()
	rig := newMarkerRig(t)
	rig.claim("floor")
	rig.marker("released")
	read, records := rig.scan("released")
	for _, reason := range []string{"first transport failure", "second transport failure"} {
		failure := &natsgo.APIError{Code: 503, ErrorCode: 10007, Description: reason}
		purges := &markerPurges{
			before: func(int, string, *natsgo.StreamPurgeRequest) error { return failure }}
		start := len(rig.logs.String())
		_, err := rig.collectWith(t.Context(), read, records, purges)
		var response *natsgo.APIError
		if !errors.As(err, &response) || *response != *failure || len(purges.requests) != 1 {
			t.Fatalf("purge error: %v, want %v from one request, got %v", err, failure, purges.requests)
		}
		lines := rig.logs.String()[start:]
		var result string
		for _, line := range strings.Split(lines, "\n") {
			if strings.Contains(line, `"msg":"role markers collected"`) {
				result = line
			}
		}
		if !strings.Contains(result, `"level":"INFO"`) || !strings.Contains(result, `"error":`) || !strings.Contains(result, reason) {
			t.Fatalf("this pass's line omitted its cause %q:\n%s", reason, lines)
		}
	}
	if strings.Count(rig.logs.String(), `"msg":"role marker collection could not purge the bucket"`) != 1 {
		t.Fatal(rig.logs.String())
	}
}

// The connection and its silent purge stand-in live inside the bubble. After the fake bound
// or parent ends, Wait settles every runnable goroutine without advancing bubble time.
// A purge left on nats.go's five-second fallback is still waiting and fails the immediate read.
func TestARolePurgeEndsAtItsClockBoundOrReaperContext(t *testing.T) {
	t.Parallel()
	for _, ending := range []string{"clock bound", "reaper context"} {
		t.Run(ending, func(t *testing.T) {
			t.Parallel()
			testwait.Bubble(t, func(t testing.TB) {
				sent := make(chan struct{}, 1)
				conn, err := natsgo.Connect(natsgo.DefaultURL,
					natsgo.InProcessServer(emptyKeyList{bucket: bus.RoleClaimBucket, purges: sent}),
					natsgo.NoReconnect(), natsgo.Name(t.Name()))
				if err != nil {
					t.Fatal(err)
				}
				defer conn.Close()
				kv := bus.NewKeyValue(bucketNamed{name: bus.RoleClaimBucket}, nil, emptyStreams{conn: conn})
				timers := clocktest.New(registryClockStart)
				logs := &lockedBuffer{}
				collector := &roleMarkerCollector{clock: timers, log: slog.New(slog.NewTextHandler(logs, nil))}
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				returned := make(chan error, 1)
				go func() {
					returned <- collector.purgeRoleMarkers(ctx, kv, &natsgo.StreamPurgeRequest{Sequence: 2})
				}()
				testwait.Receive(t, "the stand-in to take the purge", sent)
				want := context.Canceled
				if ending == "clock bound" {
					timers.Advance(bus.RequestTimeout)
					want = context.DeadlineExceeded
				} else {
					cancel()
				}
				synctest.Wait()
				select {
				case err := <-returned:
					if !errors.Is(err, want) {
						t.Fatalf("purge: %v, want %v", err, want)
					}
				default:
					t.Fatalf("the purge still waited after its %s ended:\n%s", ending, logs)
				}
			})
		})
	}
}
