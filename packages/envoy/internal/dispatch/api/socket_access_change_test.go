package api

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/privacyanswer"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// accessReads counts the reads of what a caller sees. While down is set, each of them fails, and so does each read of
// whether anything is restricted.
type accessReads struct {
	viewers atomic.Int32
	down    atomic.Bool
}

func (r *accessReads) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	viewer := data.SQL == access.VisibleProjectsSQL
	if viewer {
		r.viewers.Add(1)
	}
	if r.down.Load() && (viewer || strings.Contains(data.SQL, privacyanswer.RequiredSQL)) {
		_ = conn.Close(ctx)
	}
	return ctx
}

func (*accessReads) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func newPrivacyAnswer(t *testing.T, fake *clocktest.Fake) *privacyanswer.Guard {
	t.Helper()
	return &privacyanswer.Guard{Clock: clocktest.TimeoutsAtGiveUp(t, fake)}
}

func requireHeldOpen(t *testing.T, answer *privacyanswer.Guard, database *store.Store) {
	t.Helper()
	if err := answer.Check(t.Context(), database); err != nil || !answer.HeldOpen() {
		t.Fatalf("the check with nothing restricted: held open=%t, %v", answer.HeldOpen(), err)
	}
}

func passAccessRefresh(t *testing.T, fake *clocktest.Fake) {
	t.Helper()
	due := fake.Now().Add(socketAccessRefreshInterval)
	awaitArmedAt(t, fake, "the socket access refresh", due)
	fake.Set(due)
	awaitArmedAt(t, fake, "the socket access refresh after this one", due.Add(socketAccessRefreshInterval))
}

// accessRig is a live socket server with the public projects OPEN and VAULT, on a clock that the test moves.
type accessRig struct {
	*liveSocketRig
	reads  *accessReads
	fake   *clocktest.Fake
	answer *privacyanswer.Guard
	issue  string
}

// newAccessRig is an accessRig whose process checks whether anything is restricted, or does not where checked is false.
func newAccessRig(t *testing.T, checked bool) *accessRig {
	t.Helper()
	reads, fake := &accessReads{}, clocktest.New(time.Now())
	options := testServerOptions{
		store: tracePublicSocketStore(t, storetest.Open(t), reads), clock: fake,
		liveSocketPingClock: clocktest.Held(), liveSocketClock: clocktest.Held(), socketAccessClock: fake,
	}
	if checked {
		options.privacyAnswer = newPrivacyAnswer(t, fake)
	}
	rig := &accessRig{liveSocketRig: newLiveSocketRig(t, options, nil), reads: reads, fake: fake, answer: options.privacyAnswer}
	rig.issue = createPlainIssue(t, rig.handler, "OPEN")
	createTestProject(t, rig.handler, "VAULT")
	if checked {
		requireHeldOpen(t, rig.answer, rig.database)
	}
	return rig
}

func (rig *accessRig) watchEvents(t *testing.T) *socketClient {
	t.Helper()
	client := rig.dialBuild(t, "dev", asUser("bob"))
	subscribeEvents(t, client, "events", nil)
	rig.requireNextEvent(t, client, "with every read answered")
	return client
}

func (rig *accessRig) requireNextEvent(t *testing.T, client *socketClient, when string) {
	t.Helper()
	want := seedEvents(t, rig.database, rig.issue, 1, 0)
	if got := nextEventID(t, client, "events"); got != want {
		t.Fatalf("the event %s = %d, want %d", when, got, want)
	}
}

// outlastTheAnswer moves the clock 40 seconds on, past the 30 for which an open answer stands, and fails each check.
func (rig *accessRig) outlastTheAnswer(t *testing.T) {
	t.Helper()
	rig.reads.down.Store(true)
	for range 8 {
		if err := rig.answer.Check(t.Context(), rig.database); err == nil {
			t.Fatal("the check answered while its reads fail")
		}
		passAccessRefresh(t, rig.fake)
	}
	if rig.answer.HeldOpen() {
		t.Fatal("the open answer still stands after 40 seconds of failed checks")
	}
}

func (rig *accessRig) viewer(t *testing.T) model.Viewer {
	t.Helper()
	reader, _, err := rig.served.liveSocketReader(t.Context(), rig.sockets(t, 1)[0])
	if err != nil {
		t.Fatalf("read what the open socket sees: %v", err)
	}
	return *reader.Viewer
}

func (rig *accessRig) hideVault(t *testing.T) {
	t.Helper()
	seedExec(t, rig.database, "make VAULT private with no event and no notice", `update projects set visibility = 'private' where key = 'VAULT'`)
}

func (rig *accessRig) requireVaultHidden(t *testing.T) {
	t.Helper()
	if viewer := rig.viewer(t); !viewer.AnyPrivate || slices.Contains(viewer.Sees, "VAULT") || !slices.Contains(viewer.Sees, "OPEN") {
		t.Fatalf("the open socket sees %v (any private: %t), want OPEN alone beside the private VAULT", viewer.Sees, viewer.AnyPrivate)
	}
}

func TestAnOpenSocketReadsNoAccessWhileNothingIsRestricted(t *testing.T) {
	t.Parallel()
	for _, process := range []struct {
		name    string
		checked bool
	}{{"a process that checks", true}, {"control: a process that does not", false}} {
		t.Run(process.name, func(t *testing.T) {
			t.Parallel()
			rig := newAccessRig(t, process.checked)
			client := rig.watchEvents(t)
			epoch, before := rig.served.socketAccess.Epoch(), rig.reads.viewers.Load()
			for range 4 {
				passAccessRefresh(t, rig.fake)
				rig.requireNextEvent(t, client, "after a refresh fell due")
			}
			reads, ended := rig.reads.viewers.Load()-before, epochEnded(epoch)
			if process.checked && (reads != 0 || ended) {
				t.Errorf("20 seconds of one open socket read its access %d times (kept access ended: %t), want none", reads, ended)
			}
			if !process.checked && (reads == 0 || !ended) {
				t.Errorf("the control read its access %d times (kept access ended: %t), so the counter shows nothing", reads, ended)
			}
		})
	}
}

func TestAnOpenSocketOutlivesFailedAccessReads(t *testing.T) {
	t.Parallel()
	t.Run("longer than an open answer stands", func(t *testing.T) {
		t.Parallel()
		rig := newAccessRig(t, true)
		client := rig.watchEvents(t)
		epoch := rig.served.socketAccess.Epoch()
		rig.outlastTheAnswer(t)
		if epochEnded(epoch) {
			t.Error("the refresh ended the kept access though no read of whether anything is restricted answered")
		}
		rig.requireNextEvent(t, client, "after 40 seconds of failed reads")
		rig.served.socketAccess.Invalidate()
		rig.requireNextEvent(t, client, "after the kept access ended and its read failed")

		rig.reads.down.Store(false)
		rig.hideVault(t)
		epoch = rig.served.socketAccess.Epoch()
		if err := rig.answer.Check(t.Context(), rig.database); err != nil {
			t.Fatal(err)
		}
		testwait.Receive(t, "the first check that answers to end the kept access", epoch)
		rig.requireVaultHidden(t)

		rig.reads.down.Store(true)
		rig.served.socketAccess.Invalidate()
		if reason := client.endedAs(t, "events"); reason != "behind" {
			t.Errorf("a failed read once VAULT is private ended the view as %q, want behind", reason)
		}
	})
	t.Run("control: with no check, the first failed read ends the view", func(t *testing.T) {
		t.Parallel()
		rig := newAccessRig(t, false)
		client := rig.watchEvents(t)
		rig.reads.down.Store(true)
		passAccessRefresh(t, rig.fake)
		if reason := client.endedAs(t, "events"); reason != "behind" {
			t.Errorf("the view ended as %q, want behind", reason)
		}
	})
}

func TestADeliveryFrameOutlivesAFailedAccessRead(t *testing.T) {
	t.Parallel()
	for _, process := range []struct {
		name    string
		checked bool
	}{{"a process that checks", true}, {"control: a process that does not", false}} {
		t.Run(process.name, func(t *testing.T) {
			t.Parallel()
			rig := newAccessRig(t, process.checked)
			seedHubSettings(t, rig.database)
			writer := newIdleWriterHold(t)
			rig.served.liveWriterBeforePick = writer.beforePick
			writer.holdNext()
			client := rig.dialBuild(t, "dev", asUser("bob"))
			writer.waitHeld(t)
			socket := rig.sockets(t, 1)[0]
			now := rig.fake.Now()
			client.send(t, deliverySubscribe("timeline", timelineRange(now.Add(-48*time.Hour), now, "")))
			waitUntil(t, "the timeline's snapshot to queue behind the held writer", func() bool { return len(socket.queue) > 0 })
			rig.reads.down.Store(true)
			rig.served.socketAccess.Invalidate()
			writer.release()
			if process.checked {
				client.snapshot(t, "timeline")
				return
			}
			if code, _ := client.closeCode(t); code != gws.CloseTryAgainLater {
				t.Errorf("the control closed its socket with %d, want %d", code, gws.CloseTryAgainLater)
			}
		})
	}
}

// A restriction commits only after every open answer has ended, so the notice that finds one ended can be the
// restriction's own.
func TestANoticeMustBeReadOnceTheOpenAnswerHasEnded(t *testing.T) {
	t.Parallel()
	t.Run("ended", func(t *testing.T) {
		t.Parallel()
		rig := newAccessRig(t, true)
		client := rig.watchEvents(t)
		rig.outlastTheAnswer(t)
		rig.served.hearAccessChange("")
		if reason := client.endedAs(t, "events"); reason != "behind" {
			t.Errorf("the view ended as %q, want behind", reason)
		}
	})
	t.Run("control: standing", func(t *testing.T) {
		t.Parallel()
		rig := newAccessRig(t, true)
		client := rig.watchEvents(t)
		rig.reads.down.Store(true)
		epoch := rig.served.socketAccess.Epoch()
		rig.served.hearAccessChange("")
		testwait.Receive(t, "the notice to end the kept access", epoch)
		rig.requireNextEvent(t, client, "after a notice whose read failed")
	})
}

func TestTheRefreshReadsAgainOnceTheOpenAnswerHasEnded(t *testing.T) {
	t.Parallel()
	rig := newAccessRig(t, true)
	rig.watchEvents(t)
	epoch := rig.served.socketAccess.Epoch()
	for range 5 {
		passAccessRefresh(t, rig.fake)
	}
	if epochEnded(epoch) {
		t.Fatal("a refresh ended the kept access while the open answer stood")
	}
	passAccessRefresh(t, rig.fake)
	if !epochEnded(epoch) {
		t.Fatal("the refresh after 30 seconds with no check left the kept access alone")
	}
	rig.hideVault(t)
	passAccessRefresh(t, rig.fake)
	rig.requireVaultHidden(t)
}

func TestAProjectMadeBesideAnOpenSocketIsServedOnIt(t *testing.T) {
	t.Parallel()
	t.Run("its board, with no notice heard", newProjectsBoardIsServed)
	t.Run("its first issue in timeline and measures", newProjectsFirstIssueIsServed)
	t.Run("a project that the release before makes, which gives no notice", silentProjectRenewsTheViewer)
}

func newProjectsBoardIsServed(t *testing.T) {
	t.Parallel()
	rig := newAccessRig(t, true)
	client := rig.dialBuild(t, "dev", asUser("bob"))
	createTestProject(t, rig.handler, "NEXT")
	nameLegionDaemon(t, rig.handler, "NEXT", "http://legion-next.internal:13370")
	if sees := rig.viewer(t).Sees; slices.Contains(sees, "NEXT") {
		t.Fatalf("the kept access sees %v, so the board does not show that its subscription reads afresh", sees)
	}
	client.send(t, deliverySubscribe("board", legionView("NEXT")))
	if project := legionBodyProject(t, client.snapshot(t, "board").Body); project != "NEXT" {
		t.Errorf("the board is of %q, want NEXT", project)
	}
}

func newProjectsFirstIssueIsServed(t *testing.T) {
	t.Parallel()
	const title = "The first issue of a new project"
	database := storetest.Open(t)
	notices := newNoticeHub(database)
	fake := clocktest.New(noonToday())
	answer := newPrivacyAnswer(t, fake)
	rig := newLiveSocketRig(t, testServerOptions{
		store: database, notices: notices.hub, clock: fake, privacyAnswer: answer,
		liveSocketPingClock: clocktest.Held(), liveSocketClock: clocktest.Held(), socketAccessClock: fake,
	}, nil)
	hub := rig.hubOnClock(fake)
	createPlainIssue(t, rig.handler, "OPEN")
	seedHubSettings(t, database)
	now := fake.Now()
	upsertPR(t, database, hubPR(1, now.Add(-3*time.Hour)))
	notices.run(t)
	requireHeldOpen(t, answer, database)

	client := rig.dialBuild(t, "dev", asUser("bob"))
	from, to := now.Add(-48*time.Hour), now.Add(time.Hour)
	client.send(t, deliverySubscribe(deliveryLiveTimeline, timelineRange(from, to, "")))
	client.send(t, deliverySubscribe(deliveryLiveMeasures, measuresRange(from, to, "")))
	held := map[string]json.RawMessage{}
	takeUntil := func(what string, arrived func() bool) {
		t.Helper()
		for !arrived() {
			switch frame := client.next(t, what).(type) {
			case DeliveryLiveSnapshot:
				held[frame.Sub] = frame.Body
			case DeliveryLiveDelta:
				held[frame.Sub] = applyLiveDelta(t, frame.Sub, held[frame.Sub], frame)
			case DeliveryLiveFreshness:
			default:
				t.Fatalf("frame %+v while waiting for %s", frame, what)
			}
		}
	}
	requireAsRead := func(kind string) {
		t.Helper()
		got := liveComparable(t, mustEncodeLive(t, kind, held[kind]))
		want := liveComparable(t, mustEncodeLive(t, kind, freshViewBody(t, rig.handler, database, kind, held[kind], "")))
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("the %s view on the open socket differs from its route:\nsocket: %v\nroute:  %v", kind, got, want)
		}
	}
	shows := func(kind, text string) bool { return strings.Contains(string(held[kind]), text) }
	takeUntil("both first snapshots", func() bool { return len(held) == 2 })
	hub.settleConnected(t)
	hub.settlePastQuiet(t)

	epoch := rig.served.socketAccess.Epoch()
	createTestProject(t, rig.handler, "NEXT")
	issue := createdIssue(t, "file the new project's first issue", dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "NEXT", "title": title, "priority": 0}, "alice")).Key
	testwait.Receive(t, "the new project's notice to end the kept access", epoch)
	hub.passQuiet(t)
	takeUntil("the first issue among the unowned P0 issues of both views", func() bool {
		return shows(deliveryLiveTimeline, title) && shows(deliveryLiveMeasures, title)
	})
	requireAsRead(deliveryLiveTimeline)
	requireAsRead(deliveryLiveMeasures)

	pr := hubPR(2, now.Add(-time.Hour))
	pr.IssueKey = &issue
	upsertPR(t, database, pr)
	hub.passQuiet(t)
	takeUntil("the title and priority on the first issue's pull request", func() bool {
		return shows(deliveryLiveTimeline, `"issue_title":"`+title+`"`) && shows(deliveryLiveTimeline, `"priority":"P0"`)
	})
	requireAsRead(deliveryLiveTimeline)
}

func silentProjectRenewsTheViewer(t *testing.T) {
	t.Parallel()
	rig := newAccessRig(t, true)
	client := rig.watchEvents(t)
	if sees := rig.viewer(t).Sees; slices.Contains(sees, "NEXT") {
		t.Fatalf("the socket sees %v before NEXT is made", sees)
	}
	createTestProject(t, rig.handler, "NEXT")
	if _, event := nextEvent(t, client, "events"); event.Type != "project.created" {
		t.Fatalf("the event after NEXT is made = %+v, want its project.created", event)
	}
	if sees := rig.viewer(t).Sees; !slices.Contains(sees, "NEXT") {
		t.Errorf("the socket sees %v once it was sent NEXT's project.created, want NEXT there", sees)
	}
}
