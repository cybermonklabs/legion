//go:build natslive && unix

package slice

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/copyrules"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/fanouttest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/route"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/state"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/topology"
)

func (r *rig) publishThrough(last uint64) {
	r.t.Helper()
	answers := make([]nats.PubAckFuture, 0, 1000)
	settle := func() {
		r.t.Helper()
		for _, answer := range answers {
			select {
			case <-answer.Ok():
			case err := <-answer.Err():
				r.t.Fatal(err)
			case <-r.ctx.Done():
				r.t.Fatal(r.ctx.Err())
			}
		}
		answers = answers[:0]
	}
	for seq := r.lastOf(bus.Stream); seq < last; seq++ {
		if len(answers) == cap(answers) {
			settle()
		}
		answer, err := r.raw.PublishAsync(contracts.AgentTopicPrefix+r.foreign(), nil)
		if err != nil {
			r.t.Fatal(err)
		}
		answers = append(answers, answer)
	}
	settle()
}

func TestEverySliceBeginsAlikeAtAFirstStart(t *testing.T) {
	rig := newRig(t)
	for slice := range native.FanoutSlices {
		if slice != rig.slice {
			rig.rowsReader(slice)
		}
	}
	first := func(slice int) native.FanoutPlace {
		t.Helper()
		start, err := Take(rig.ctx, Config{Slice: slice}, rig.takeover("first"))
		if err != nil {
			t.Fatal(err)
		}
		if answer, err := rig.states.WritePlace(rig.ctx, slice, start.Place, start.Owner); err != nil || answer.Outcome != state.Stored {
			t.Fatalf("the first place of slice %d: %+v %v", slice, answer, err)
		}
		return start.Place
	}
	note := native.FanoutRow{LogID: rig.logID, SubagentBeforeList: &native.FanoutSubagentBeforeList{LogSeq: 1, StoredAt: time.Now().UnixNano()}}
	for _, c := range []struct{ last, want uint64 }{{10, 0}, {20010, 10}} {
		rig.publishThrough(c.last)
		if err := rig.raw.PurgeStream("KV_"+native.FanoutBucket, nats.Context(rig.ctx)); err != nil {
			t.Fatal(err)
		}
		for slice := range native.FanoutSlices {
			if place := first(slice); place.LogSeq != c.want || place.Began.LogSeq != c.want {
				t.Fatalf("at the first start of a log that ends at message %d slice %d begins above message %d, want %d for all eight", c.last, slice, place.LogSeq, c.want)
			}
			if slice == rig.slice {
				rig.put(rig.rowKey(rig.name(0)), note)
			}
		}
	}
	other, err := native.FanoutRowKey(topology.FanoutSliceOf(rig.foreign()), rig.foreign())
	if err != nil {
		t.Fatal(err)
	}
	rig.put(other, native.FanoutRow{LogID: rig.logID, List: &native.FanoutListEntry{
		LogSeq: 1, WriteID: writeID(1), FirstSeq: 1, StoredAt: time.Now().UnixNano(), LogID: rig.logID, RecordsID: fanouttest.FixtureRecordsID,
	}})
	rig.put(rig.rowKey(rig.name(0)), note)
	for _, left := range []string{"a row with a list below one without", "a list"} {
		rig.forget(rig.placeKey())
		if place := first(rig.slice); place.LogSeq != 0 {
			t.Fatalf("a slice that lost its place, of which %s is left, begins above message %d, want the log's first one", left, place.LogSeq)
		}
		rig.forget(other)
		rig.list(rig.foreign())
	}
}

func TestEachOwnerLogsWhereItBeginsAndWhenItHasReadToTheEnd(t *testing.T) {
	rig := newRig(t)
	rig.publishThrough(3)
	var logged logtest.Buffer
	logtest.SetDefault(t, slog.NewJSONHandler(&logged, nil))
	first := rig.take("first")
	if _, err := rig.states.WritePlace(rig.ctx, rig.slice, first.Place, first.Owner); err != nil {
		t.Fatal(err)
	}
	second := rig.runner(rig.take("second"), nil)
	second.begin()
	rig.passed(3)
	rig.passed(rig.mail(rig.foreign(), "after the end"))

	var lines []string
	for line := range strings.Lines(logged.String()) {
		var fields map[string]any
		if err := json.Unmarshal([]byte(line), &fields); err != nil {
			t.Fatal(err)
		}
		seq, numbered := fields["log_seq"]
		if fields["level"] != "INFO" || !numbered {
			continue
		}
		lines = append(lines, fmt.Sprintf("slice %v, number %v, last %v", fields["slice"], seq, fields["log_last"]))
	}
	want := []string{"slice 3, number 0, last 3", "slice 3, number 0, last 3", "slice 3, number 3, last <nil>"}
	if !slices.Equal(lines, want) {
		t.Fatalf("a first owner that stopped early and the one after it logged %q, want each one's start and then the end that the second one reached, %q", lines, want)
	}
}

type brokenLists struct {
	rigLists
	broken *atomic.Bool
}

func (l brokenLists) DecodeList(subject string, header map[string][]string, body []byte) (route.ListEntry, error) {
	if l.broken.Load() {
		return route.ListEntry{}, errors.New("the entry has no form")
	}
	return l.rigLists.DecodeList(subject, header, body)
}

func TestASliceThatWaitsAtAnUnreadableListSaysSo(t *testing.T) {
	rig := newRig(t)
	rig.begun()
	session := rig.name(0)
	rig.list(session)
	var broken atomic.Bool
	run := rig.runner(rig.take("first"), func(_ *Config, d *Dependencies) { d.Lists = brokenLists{broken: &broken} })
	run.begin()
	rig.passed(rig.mail(session, "before the entry"))
	broken.Store(true)
	list := rig.list(session)
	after := rig.mail(session, "behind the entry")
	run.looksOn()
	stopped := testwait.Until(t, "the slice to stand for some looks", func() (native.FanoutPlace, bool) {
		place := rig.place()
		return place, place.Stopped != nil || run.Counts().Looks > 200
	})
	if stopped.Stopped == nil || stopped.Stopped.Cause != native.FanoutStopLossLook || stopped.LogSeq != list-1 {
		t.Fatalf("the slice waits at the entry %d that it cannot read, and its place is at %d and says %+v, want %s", list, stopped.LogSeq, stopped.Stopped, native.FanoutStopLossLook)
	}
	broken.Store(false)
	if place := rig.passed(after); place.Stopped != nil {
		t.Errorf("the entry can be read again, and the place still says %+v", place.Stopped)
	}
}

func TestANumberThatTheLeaderMissesForAWhileEndsNoReading(t *testing.T) {
	rig := newRig(t)
	rig.begun()
	rig.carryNotices()
	session := rig.name(0)
	rig.list(session)
	const none = `{"error":{"code":404,"err_code":10037,"description":"no message found"}}`
	var missed atomic.Uint64
	var answers atomic.Pointer[[]string]
	log := rig.intercepted("misses", func(target string, req *nats.Msg) bool {
		if seq := missed.Load(); seq == 0 || target != "$JS.API.STREAM.MSG.GET."+bus.Stream || string(req.Data) != fmt.Sprintf(`{"seq":%d}`, seq) {
			return false
		}
		of := *answers.Load()
		_ = req.Respond([]byte(of[0]))
		if len(of) > 1 {
			of = of[1:]
			answers.Store(&of)
		}
		return true
	})
	run := rig.runner(rig.take("first"), func(_ *Config, d *Dependencies) { d.Log = log })
	run.begin()
	var mails []uint64
	for _, miss := range [][]string{{none}, {none, `{"error":{"code":500,"err_code":10051,"description":"the message block does not open"}}`}} {
		mails = append(mails, rig.mail(session, "before"))
		rig.passed(mails[len(mails)-1])
		answers.Store(&miss)
		missed.Store(mails[len(mails)-1] + 1)
		if lane := rig.publish(native.NoticePrefix+"project.session", "on the lane"); lane != missed.Load() {
			t.Fatalf("the lane message got number %d, want %d", lane, missed.Load())
		}
		mails = append(mails, rig.mail(session, "after"))
		rig.stoppedFor(native.FanoutStopLossLook)
		missed.Store(0)
		looks, after := run.Counts().Looks, mails[len(mails)-1]
		testwait.Until(t, "the slice to go on, or to look a hundred times", func() (int64, bool) {
			now := run.Counts().Looks
			return now, rig.place().LogSeq >= after || now >= looks+100
		})
		if place := rig.place(); place.LogSeq < after || place.Stopped != nil {
			t.Fatalf("the leader has given message %d again after %s, and the slice still stands at %d: %+v", after-1, miss, place.LogSeq, place.Stopped)
		}
	}
	if got := sourcesOf(rig.copies(session)); !slices.Equal(got, mails) {
		t.Fatalf("the session has copies of %v, want %v in order", got, mails)
	}
}

func TestEachForgedMessageCountsInOneSliceAndIsLoggedOnceAMinute(t *testing.T) {
	rig := newRig(t)
	rig.carryNotices()
	rig.begun()
	var logged logtest.Buffer
	logtest.SetDefault(t, slog.NewJSONHandler(&logged, nil))
	run := rig.runner(rig.take("second"), nil)
	var ahead atomic.Int64
	run.core.clock = func() moment { return clockNow().ago(-time.Duration(ahead.Load())) }
	run.begin()
	forged := func(subject string) uint64 {
		for {
			seq := rig.send(&nats.Msg{Subject: subject, Header: nats.Header{"Test-Header": {"a secret header"}}, Data: []byte("a secret text")})
			if seq%native.FanoutSlices == uint64(rig.slice) {
				return seq
			}
		}
	}
	first := forged("notifications.team.build")
	forged(native.NoticePrefix + "project.session")
	last := forged("notifications.team.build")
	rig.passed(last)
	if got, want := run.Counts().Forged, map[string]int64{copyrules.ForgedTopic: 2, copyrules.LaneRefusedMessageID: 1}; !maps.Equal(got, want) {
		t.Fatalf("slice %d counts %v as forged of messages up to %d, want those of its own numbers: %v", rig.slice, got, last, want)
	}
	lines := func() []string { return strings.Split(strings.TrimSpace(logged.Lines("refused as forged")), "\n") }
	if got := lines(); len(got) != 1 || !strings.Contains(got[0], fmt.Sprintf(`"log_seq":%d,`, first)) || !strings.Contains(got[0], `"since_last_line":1`) {
		t.Fatalf("within a minute the log says %q, want one line for message %d", got, first)
	}
	ahead.Store(int64(time.Minute))
	got := testwait.Until(t, "the next line about forged messages", func() ([]string, bool) { return lines(), len(lines()) > 1 })
	if len(got) != 2 || !strings.Contains(got[1], fmt.Sprintf(`"log_seq":%d,`, last)) || !strings.Contains(got[1], `"since_last_line":2`) {
		t.Fatalf("after a minute the log says %q, want a second line for the two later messages, up to %d", got, last)
	}
	if strings.Contains(logged.String(), "a secret") {
		t.Fatalf("the log tells what a forged message holds: %q", lines())
	}
}
