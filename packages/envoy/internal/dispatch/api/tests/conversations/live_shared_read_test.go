//go:build testhooks

package conversations_test

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/horizontest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func readerReads(statements []apitest.DrivenStatement) (ofOneReader, shared int) {
	for _, statement := range statements {
		switch {
		case readsReader(statement.Sql):
			ofOneReader++
		case strings.Contains(statement.Sql, access.Marker+"Restrictions"):
			shared++
		}
	}
	return ofOneReader, shared
}

func (rig *privacyRig) comment(t *testing.T, issue string) int64 {
	t.Helper()
	return rig.append(t, model.Event{IssueKey: &issue, Type: "comment.created", Payload: commentPayload("The quay is dry.")})
}

func (rig *privacyRig) putUnderVault(t *testing.T) int64 {
	t.Helper()
	return rig.append(t, model.Event{IssueKey: &rig.public, Type: "issue.updated", Payload: model.IssueEventPayload{Issue: model.Issue{Key: rig.public, Parent: &rig.vault}}})
}

// Fault: a read of each page's own reader for each event (ofOneReader), or none at all (shared).
func TestNoPageReadsItsOwnReaderForAnEventWhileEverythingIsPublic(t *testing.T) {
	t.Parallel()
	statements := &apitest.PoolStatements{}
	rig := newPublicRig(t, statements, true)
	var pages []*feedPage
	for range 3 {
		for _, login := range []string{"alice", bob, carol, dave} {
			page := rig.open(t, login)
			page.subscribe(t, nil)
			pages = append(pages, page)
		}
	}
	from := statements.Count()
	event := rig.comment(t, rig.public)
	for _, page := range pages {
		if got := page.through(t, event); !slices.Equal(got, []int64{event}) || page.ends != 0 {
			t.Errorf("a page got the events %v and %d ends, want %d and none", got, page.ends, event)
		}
	}
	if ofOneReader, shared := readerReads(statements.Since(from)); ofOneReader != 0 || shared == 0 {
		t.Errorf("one event on %d pages took %d reads of one page's reader and %d that the pages share, want none and at least one",
			len(pages), ofOneReader, shared)
	}
}

// Fault: a page that goes by its reader as the last notice left it, or by an answer that leaves out private projects (the first
// case) or limited members (the second).
func TestAnEventIsCutForAReaderWhoLostSightOfAProjectBeforeAnyNotice(t *testing.T) {
	t.Parallel()
	const title = "quarry survey"
	for name, tc := range map[string]struct {
		login string
		lose  func(*testing.T, *privacyRig)
	}{
		"a project turned private": {carol, func(t *testing.T, rig *privacyRig) {
			rig.write(t, "make VAULT private with no event", func(tx pgx.Tx, _ *events.Broker, _ model.Actor) error {
				_, err := tx.Exec(t.Context(), `update projects set visibility = 'private' where key = 'VAULT'`)
				return err
			})
		}},
		"the reader became a limited member": {dave, func(t *testing.T, rig *privacyRig) { rig.setMemberKind(t, dave, model.MemberRestricted) }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newPublicRig(t, nil, true)
			page := rig.open(t, tc.login)
			page.subscribe(t, nil)
			for _, lost := range []bool{false, true} {
				page.forget()
				if lost {
					tc.lose(t, rig)
				}
				comment := commentPayload("The quay is dry.")
				comment.Comment.Author = model.Actor{Kind: "session", ID: vaultAgent, Origin: &model.ActorOrigin{SessionTitle: title}}
				want := []int64{rig.putUnderVault(t), rig.append(t, model.Event{IssueKey: &rig.public, Type: "comment.created", Payload: comment})}
				if got := page.through(t, want[1]); !slices.Equal(got, want) || page.ends != 0 {
					t.Errorf("lost %t: the page got the events %v and %d ends, want %v and none", lost, got, page.ends, want)
				}
				if parent, origin := page.names(rig.vault), page.names(title); parent == lost || origin == lost {
					t.Errorf("lost %t: the page got the parent in VAULT: %t, and the title of VAULT's agent: %t, want both until the loss alone", lost, parent, origin)
				}
			}
		})
	}
}

// Fault: a page that takes its reader for one who sees every row because no project is private.
func TestALimitedMembersPageGetsNoEventOfAnotherProjectWhileEveryProjectIsPublic(t *testing.T) {
	t.Parallel()
	rig := newPublicRig(t, nil, false)
	rig.changeAccess(t, func(t *testing.T, rig *privacyRig) { rig.setMemberKind(t, dave, model.MemberRestricted) })
	page := rig.open(t, dave)
	page.subscribe(t, nil)
	rig.comment(t, rig.vault)
	own := rig.putUnderVault(t)
	if got := page.through(t, own); !slices.Equal(got, []int64{own}) || page.names(rig.vault) || page.ends != 0 {
		t.Errorf("the limited member got the events %v, VAULT's issue in them: %t, and %d ends, want %d alone, without that issue, and none",
			got, page.names(rig.vault), page.ends, own)
	}
}

// joinBehind has page subscribe and holds it, joined to the relay, until every event through the one that write returns waits for it.
func (rig *privacyRig) joinBehind(t *testing.T, gate *storetest.StatementGate, page *feedPage, write func() (last int64)) {
	t.Helper()
	relay := *api.ServerEventRelayForTest(rig.Served)
	joined, resume := make(chan struct{}), make(chan struct{})
	letGo := sync.OnceFunc(func() { close(resume) })
	testcleanup.Add(t, letGo)
	gate.Arm(func(query pgx.TraceQueryStartData) bool {
		return strings.Contains(query.SQL, "case when $2::bigint is null")
	}, func(ctx context.Context, _ *pgx.Conn) {
		close(joined)
		select {
		case <-resume:
		case <-ctx.Done():
		}
	})
	testserver.SendEventsSubscribe(t, page.client, "events", nil)
	testwait.Receive(t, "the page's subscription to join the relay", joined)
	last := write()
	horizontest.PollInProcess(t, "the relay to hand the page every event that waits", rig.Database, func() bool {
		return testserver.RelayPublished(relay) >= last
	})
	letGo()
}

// Fault: one read for each event that waits.
func TestEventsThatWaitForAReaderOfEverythingTakeOneReadAndKeepTheirOrder(t *testing.T) {
	t.Parallel()
	statements, gate := &apitest.PoolStatements{}, storetest.NewStatementGate()
	rig := newPublicRig(t, multitracer.New(statements, gate), true)
	page := rig.open(t, carol)
	var from int
	var want []int64
	rig.joinBehind(t, gate, page, func() int64 {
		from = statements.Count()
		for range 5 {
			want = append(want, rig.comment(t, rig.public))
		}
		return want[len(want)-1]
	})
	if got := page.through(t, want[len(want)-1]); !slices.Equal(got, want) || page.ends != 0 {
		t.Errorf("the page got the events %v and %d ends, want %v and none", got, page.ends, want)
	}
	if ofOneReader, shared := readerReads(statements.Since(from)); ofOneReader != 0 || shared != 1 {
		t.Errorf("%d events that waited took %d reads of the page's reader and %d shared ones, want none and one", len(want), ofOneReader, shared)
	}
}

// Fault: a page that judges all its events by what its reader saw at the first, so that VAULT's event goes out. The one end is
// the view's own: it ends at the switch, since its reader loses a project, and the page subscribes again from the comment. Both
// starts tell the page to read again: the first names no event to go on from, and the second follows the loss.
func TestAProjectThatTurnsPrivateAmongTheEventsThatWaitStaysHidden(t *testing.T) {
	t.Parallel()
	gate := storetest.NewStatementGate()
	rig := newPublicRig(t, gate, true)
	page := rig.open(t, carol)
	var before, last int64
	rig.joinBehind(t, gate, page, func() int64 {
		before = rig.comment(t, rig.public)
		rig.hideVault(t)
		rig.comment(t, rig.vault)
		last = rig.putUnderVault(t)
		return last
	})
	if got, want := page.through(t, last), []int64{before, last}; !slices.Equal(got, want) || page.names("VAULT") {
		t.Errorf("the page got the events %v, VAULT in its frames: %t, want %v without VAULT", got, page.names("VAULT"), want)
	}
	if page.ends != 1 || page.rereads != 2 {
		t.Errorf("the view ended %d times and told the page %d times to read again, want one end and two times", page.ends, page.rereads)
	}
}

func readsTheSharedRestrictions(query pgx.TraceQueryStartData) bool {
	return strings.Contains(query.SQL, access.Marker+"Restrictions")
}

// Faults: a page that ends because the read that all pages share failed, and a warning from each page that waited, or none.
func TestAFailedSharedReadEndsNoPage(t *testing.T) {
	t.Parallel()
	statements, gate, logs := &apitest.PoolStatements{}, storetest.NewStatementGate(), &logtest.Recorder{}
	rig := newPublicRigWith(t, multitracer.New(statements, gate), true, testserver.TestServerOptions{Logger: slog.New(logs)})
	var pages []*feedPage
	for range 3 {
		page := rig.open(t, carol)
		page.subscribe(t, nil)
		pages = append(pages, page)
	}
	resume := make(chan struct{})
	letGo := sync.OnceFunc(func() { close(resume) })
	testcleanup.Add(t, letGo)
	var fail func(context.Context, *pgx.Conn)
	fail = func(ctx context.Context, conn *pgx.Conn) {
		gate.Arm(readsTheSharedRestrictions, fail)
		select {
		case <-resume:
		case <-ctx.Done():
		}
		_ = conn.Close(ctx)
	}
	gate.Arm(readsTheSharedRestrictions, fail)
	from := statements.Count()
	event := rig.comment(t, rig.public)
	testwait.Until(t, "every page to wait for a shared read", func() (int, bool) {
		waiting := len(goroutinetest.ParkedIn("select", "core.(*LaterRead[", "]).Get("))
		return waiting, waiting >= len(pages)
	})
	letGo()
	for _, page := range pages {
		if got := page.through(t, event); !slices.Equal(got, []int64{event}) || page.ends != 0 {
			t.Errorf("a page got the events %v and %d ends, want %d and none", got, page.ends, event)
		}
	}
	ofOneReader, shared := readerReads(statements.Since(from))
	if ofOneReader != len(pages) || shared == 0 {
		t.Errorf("the event took %d reads of one page's reader and %d shared ones, want one for each of %d pages and at least one that failed", ofOneReader, shared, len(pages))
	}
	warned := 0
	for _, record := range logs.Records() {
		if record.Level == slog.LevelWarn && strings.HasPrefix(record.Message, "dispatch: could not read the restrictions that open views share") {
			warned++
		}
	}
	if warned != shared {
		t.Errorf("%d shared reads that failed left %d warnings for %d pages, want one for each read", shared, warned, len(pages))
	}
}

// Faults: a shared read that no limit ends, one that the page waits for past it, and one on a goroutine that no shutdown joins.
func TestASharedReadThatHangsHoldsNoPagePastItsLimit(t *testing.T) {
	t.Parallel()
	statements, gate := &apitest.PoolStatements{}, storetest.NewStatementGate()
	rig := newPublicRig(t, multitracer.New(statements, gate), true)
	page := rig.open(t, carol)
	page.subscribe(t, nil)
	gate.Arm(readsTheSharedRestrictions, func(ctx context.Context, _ *pgx.Conn) { <-ctx.Done() })
	from, due := statements.Count(), rig.fake.Now().Add(apiaccess.RestrictionsReadLimitForTest)
	event := rig.comment(t, rig.public)
	rig.fake.AwaitArmedAt(t, "the limit of the shared read", due)
	if !apitest.WorkRunning(api.ServerReadWorkersForTest(rig.Served)) {
		t.Error("the shared read is no part of the work that a shutdown waits for")
	}
	rig.fake.Set(due)
	if got := page.through(t, event); !slices.Equal(got, []int64{event}) || page.ends != 0 {
		t.Errorf("the page got the events %v and %d ends, want %d and none", got, page.ends, event)
	}
	if ofOneReader, shared := readerReads(statements.Since(from)); ofOneReader != 1 || shared != 1 {
		t.Errorf("the event took %d reads of the page's reader and %d shared ones, want the shared one that hung and one of its own", ofOneReader, shared)
	}
}
