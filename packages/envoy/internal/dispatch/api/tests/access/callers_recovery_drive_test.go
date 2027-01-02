//go:build testhooks

package access_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/cirecord"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apidelivery "github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

type failedCIReads struct {
	delivery.CIRecords
	failed chan error
}

func (r failedCIReads) Head(ctx context.Context, owner, repo, number, sha string) (cirecord.State, bool, error) {
	state, held, err := r.CIRecords.Head(ctx, owner, repo, number, sha)
	if err != nil {
		r.failed <- err
	}
	return state, held, err
}

func TestASettleWhoseCIRecordReadLostItsConnectionIsSettledAgainAtItsRetryMark(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesWithCI)
	listener := apitest.NewListenerCIRig(t)
	hold := testnats.StartReplyHold(t, listener.Uri)
	testcleanup.Add(t, hold.Restore)
	client, err := envoybustest.Connect([]string{hold.URL()}, envoybustest.Held(t, envoybustest.WithReconnectWait(10*time.Millisecond), envoybustest.WithLogger(envoybustest.Logger(t)))...)
	if err != nil {
		t.Fatalf("connect through the hold: %v", err)
	}
	testcleanup.Add(t, client.Close)
	conn := client.Connection()
	records := failedCIReads{CIRecords: listener.Open(conn), failed: make(chan error, 8)}
	served, _ := testserver.NewSettlerServerWith(t, rig.Database, apitest.SettlerServerOptions{CiRecords: records})
	leases, err := rig.Callers.For("check states retry")
	if err != nil {
		t.Fatalf("reserve a lease connection for the settler: %v", err)
	}
	schedule := testserver.CheckStatesTestSchedule
	(*core.CheckStatesScheduleRetryForTest(&schedule)) = 100 * time.Millisecond
	(*core.CheckStatesScheduleRoundsForTest(&schedule)) = 1
	settler := apidelivery.NewCheckStatesSettlerForTest((*api.ServerDepsForTest(served)), leases, schedule, core.CheckStatesHooksForTest{})
	eventsOfK3 := func(events []apitest.CheckStatesEvent) []apitest.CheckStatesEvent {
		return slices.DeleteFunc(apitest.EventsOfCheck(events, "k3", apitest.EachHeadH1), func(event apitest.CheckStatesEvent) bool {
			return event.Issue != rig.Issue || event.Payload.Repo != apitest.CiJobRepository
		})
	}
	listener.Webhook(apitest.CiSettlementOwner, apitest.CiSettlementName, 70, apitest.EachHeadH1, apitest.CheckStatesJob, 901, "completed", "failure", apitest.CiRunCompletedAt)
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
	// The reader behind the hold must still need to fetch MaxAge for the first time.
	(*apidelivery.CheckStatesSettlerCiRecordsForTest(settler)) = listener.Reader
	before := eventsOfK3(testserver.SettleOwedBy(t, rig.Database, settler))
	(*apidelivery.CheckStatesSettlerCiRecordsForTest(settler)) = records
	apitest.WantEvents(t, "the first completed CI run", before, apitest.StateWant{Check: "k3", Head: apitest.EachHeadH1, State: "no", Reason: "fail"})
	prior := before[0]
	if !slices.Equal(prior.Payload.Results, []string{"ci-run:901"}) {
		t.Fatalf("the first completed CI run published results %v, want ci-run:901", prior.Payload.Results)
	}
	expiryMarks := apitest.MarksHeld(t, rig.Database, rig.Issue)
	apitest.WantExpiryMark(t, "the first completed CI run", expiryMarks,
		listener.ExpiresAt(apitest.CiSettlementOwner, apitest.CiSettlementName, 70, apitest.EachHeadH1))
	listener.Webhook(apitest.CiSettlementOwner, apitest.CiSettlementName, 70, apitest.EachHeadH1, apitest.CheckStatesJob, 902, "completed", "success",
		apitest.CiTime(t, apitest.CiRunCompletedAt).Add(5*time.Minute).Format(time.RFC3339))
	rig.Owe(t, rig.Issue)

	after := apitest.LastEventID(t, rig.Database)
	held := hold.Hold("$JS.API.STREAM.INFO.KV_" + cievidence.BucketName)
	began := testserver.DatabaseNow(t, rig.Database.Pool)
	settled := make(chan [3]bool, 1)
	go func() {
		ran, failed, owed := apidelivery.CheckStatesSettlerSettleForTest(settler, poolguard.WithTransactionTracking(t.Context()), rig.Issue)
		settled <- [3]bool{ran, failed, owed}
	}()
	testwait.Receive(t, "the hold to withhold the reply of the settle's MaxAge read", held.Withheld())
	hold.Cut()
	outcome := testwait.Receive(t, "the settle whose MaxAge read the drop lost to end while every reconnect is refused", settled)
	ended := testserver.DatabaseNow(t, rig.Database.Pool)
	hold.Restore()
	if !outcome[0] || outcome[1] {
		t.Fatalf("the settle whose MaxAge read the drop lost answered ran, failed, owed = %v, want a settle that ran and did not fail", outcome)
	}
	if err := testwait.Receive(t, "the error of the settle's read of the CI record", records.failed); !errors.Is(err, envoybustest.ErrRequestLostWithConnection) {
		t.Fatalf("the settle's read of the CI record whose MaxAge read the drop lost answered %v, want bus.ErrRequestLostWithConnection", err)
	}
	retryMarks := slices.DeleteFunc(apitest.MarksHeld(t, rig.Database, rig.Issue), func(mark apitest.CheckStateMark) bool { return mark.Id == expiryMarks[0].Id })
	apitest.WantRetryDuring(t, retryMarks, began, ended, (*core.CheckStatesScheduleRetryForTest(&schedule)))
	retryMark := retryMarks[0].Id
	apitest.WantEvents(t, "the settle whose MaxAge read the drop lost", eventsOfK3(apitest.CheckStateEventsAfter(t, rig.Database, after)))
	wantStoredEvent := func(when string, want apitest.CheckStatesEvent) {
		t.Helper()
		var state, reason string
		var seq int64
		var refs []string
		err := rig.Database.Pool.QueryRow(t.Context(), `
			select s.state, s.reason, s.event_seq, e.payload->'results'
			from check_states s
			join events e on e.issue_key = s.issue_key and e.seq = s.event_seq and e.type = 'check.state_changed'
			where s.issue_key = $1 and s.repo = $2 and s.head_sha = $3 and s.check_block_id = 'k3'`,
			rig.Issue, apitest.CiJobRepository, apitest.EachHeadH1).Scan(&state, &reason, &seq, &refs)
		if err != nil || state != want.State() || reason != want.Payload.Reason || seq != want.Seq || !slices.Equal(refs, want.Payload.Results) {
			t.Fatalf("%s, k3 at H1 is %s/%s at event %d with results %v (%v), want %s/%s at event %d with results %v",
				when, state, reason, seq, refs, err, want.State(), want.Payload.Reason, want.Seq, want.Payload.Results)
		}
	}
	wantStoredEvent("after the lost read", prior)
	testwait.Until(t, "the client to reconnect once the hold was restored", func() (string, bool) {
		return conn.Status().String(), conn.IsConnected()
	})

	retried := apitest.LastEventID(t, rig.Database)
	apitest.RunCheckStatesLoop(t, apidelivery.CheckStatesSettlerRunFuncForTest(settler), make(chan struct{}))
	recovered := testwait.Until(t, "the settler's loop to settle the retry mark and publish k3 at H1 yes", func() ([]apitest.CheckStatesEvent, bool) {
		events := eventsOfK3(apitest.CheckStateEventsAfter(t, rig.Database, retried))
		return events, len(events) == 1 && events[0].State() == "yes"
	})
	if refs := recovered[0].Payload.Results; !slices.Equal(refs, []string{"ci-run:902"}) {
		t.Fatalf("the recovered CI read published results %v, want ci-run:902", refs)
	}
	for _, mark := range apitest.MarksHeld(t, rig.Database, rig.Issue) {
		if mark.Id == retryMark {
			t.Fatalf("the successful retry left its original mark %+v, want it consumed", mark)
		}
		if mark.Failures != 0 {
			t.Fatalf("the settle of the retry mark left the mark %+v, which counts a failed read, want none", mark)
		}
	}
	wantStoredEvent("after the retry", recovered[0])
}
