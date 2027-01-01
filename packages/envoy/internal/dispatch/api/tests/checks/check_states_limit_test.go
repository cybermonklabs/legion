//go:build testhooks

package checks_test

import (
	"fmt"
	"log/slog"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/poolguard"
)

func TestAPartThatHoldsItsIssueTooLongEndsAndTheNextSettleGoesOnAfterThePartsBeforeIt(t *testing.T) {
	var lines logtest.Recorder
	logtest.SetDefault(t, &lines)
	const states, part = 6, 2
	rig := newManyHeadsRig(t, 2, 3)
	settler := rig.NewSettler(t, "a settler with a slow part")
	(*core.CheckStatesSchedulePartForTest(delivery.CheckStatesSettlerScheduleForTest(settler))) = part
	rig.Exec(t, `
		create function store_later_parts_slowly() returns trigger language plpgsql as $$
		begin
			if exists (select 1 from check_state_serials where issue_key = new.issue_key and serial > 0) then
				perform pg_sleep(5);
			end if;
			return new;
		end $$`)
	rig.Exec(t, `create trigger store_later_parts_slowly before insert on check_states for each row execute function store_later_parts_slowly()`)
	usual := rig.Database.Pool.TurnLimits()
	short := usual
	short.Hold = 2 * time.Second
	rig.Database.Pool.SetTurnLimitsForTest(short)
	settle := func() bool {
		ran, failed, _ := delivery.CheckStatesSettlerSettleForTest(settler, poolguard.WithTransactionTracking(t.Context()), rig.Issue)
		return ran && !failed
	}

	after := apitest.LastEventID(t, rig.Database)
	release := storetest.HoldInTurn(t, rig.Database, store.IssueOwner(rig.Issue))
	settled := make(chan bool, 1)
	began := time.Now()
	go func() { settled <- settle() }()
	storetest.AwaitWriterInMemory(t, rig.Database, "the settle", settled)
	testwait.Until(t, "the settle to wait in line for longer than a part may hold the issue", func() (time.Duration, bool) {
		return time.Since(began), time.Since(began) > short.Hold
	})
	release()
	if testwait.Receive(t, "the settle to end", settled) {
		t.Error("a settle whose second part held the issue for too long ended with no failure")
	}
	if stored := apitest.CheckStateEventsAfter(t, rig.Database, after); len(stored) != part {
		t.Errorf("the settle published %v, want the %d events of its first part", apitest.EventLines(stored), part)
	}
	var stopped []string
	for _, record := range lines.Records() {
		if record.Message == "dispatch: a step kept its locks for as long as it may and was stopped" {
			named := map[string]string{}
			record.Attrs(func(attr slog.Attr) bool {
				named[attr.Key] = attr.Value.String()
				return true
			})
			stopped = append(stopped, named["step"]+" of "+named["subject"])
		}
	}
	if want := "check-states of " + rig.Issue; len(stopped) != 1 || stopped[0] != want {
		t.Errorf("the log names the stopped steps %q, want %q once", stopped, want)
	}

	rig.Database.Pool.SetTurnLimitsForTest(usual)
	rig.Exec(t, `drop trigger store_later_parts_slowly on check_states`)
	if !settle() {
		t.Error("the next settle did not run to its end")
	}
	wantEachStateOnce(t, rig, after, states)
}

func TestHeadsThatChangeWithoutAnEventAreStoredInParts(t *testing.T) {
	t.Parallel()
	const heads, partOfHeads = 25, 10
	rig := newManyHeadsRig(t, heads, 1)
	testserver.SettleOwed(t, rig)
	const version = 2
	rig.Upload(t, rig.Issue, partsBlocks(numberedChecks(1)...)+"\nA paragraph that is no check.\n")
	newly := func(when string, want int) {
		t.Helper()
		var held int
		if err := rig.Database.Pool.QueryRow(t.Context(), `
			select count(*) from check_state_sets where issue_key = $1 and (pull_checks->>'verification_version')::int = $2`, rig.Issue, version).Scan(&held); err != nil {
			t.Fatal(err)
		}
		if held != want {
			t.Errorf("%s %d heads name version %d of the Verification, want %d", when, held, version, want)
		}
	}
	newly("before the settle", 0)

	settler := rig.NewSettler(t, "a settler of many heads")
	(*core.CheckStatesSchedulePartForTest(delivery.CheckStatesSettlerScheduleForTest(settler))) = 1
	if told := settleParts(t, rig, settler, 1); len(told) != 0 {
		t.Fatalf("precondition: the settle published %v, want a change that no event tells", apitest.EventLines(told))
	}
	newly("after the first part", partOfHeads)
	removeOwedMarks(t, rig)
	rig.Exec(t, `update check_state_serials set basis_owed = null, parent_verification_owed = null where issue_key = $1`, rig.Issue)
	wantOwed(t, rig, "after a stop behind a part that told nothing", true)

	parts := 0
	(*core.CheckStatesHooksAfterPartForTest(delivery.CheckStatesSettlerHooksForTest(settler))) = func(string) { parts++ }
	if ran, failed, owed := delivery.CheckStatesSettlerSettleForTest(settler, poolguard.WithTransactionTracking(t.Context()), rig.Issue); !ran || failed || owed {
		t.Fatalf("the next settle answered ran=%v failed=%v owed=%v, want ran, no failure and nothing owed", ran, failed, owed)
	}
	newly(fmt.Sprintf("after the next settle, in %d parts before its last,", parts), heads)
	if parts != 1 {
		t.Errorf("the next settle stored the %d heads left in %d parts before its last, want 1", heads-partOfHeads, parts)
	}
	wantOwed(t, rig, "after the next settle", false)
}
