//go:build testhooks

package checks_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/poolguard"
)

var (
	sha256Head      = strings.Repeat("f6", 32)
	sha256HeadOther = strings.Repeat("e7", 32)
)

func TestAHeadOfASHA256RepositoryIsStored(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesTwoChecks)
	bare := rig.FileIssue(t, "With no Verification document")
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, sha256Head, "open", rig.Issue)
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 71, apitest.EachHeadH1, "open", rig.Issue)
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 80, sha256HeadOther, "open", bare)
	events := testserver.SettleOwed(t, rig)
	named := map[string]bool{}
	for _, event := range events {
		named[apitest.WantOf(event).Head] = true
	}
	for _, at := range []struct {
		what, issue, head string
		checks            []string
	}{
		{"the SHA-256 head", rig.Issue, sha256Head, []string{"k1", "k2"}},
		{"the SHA-1 head beside it", rig.Issue, apitest.EachHeadH1, []string{"k1", "k2"}},
		{"the SHA-256 head of the issue with no Verification document", bare, sha256HeadOther, nil},
	} {
		for _, check := range at.checks {
			if row, held := apitest.PublishedRow(t, rig.Database, at.issue, apitest.CiJobRepository, at.head, check); !held || row.State != "no" || row.Reason != "no_result" {
				t.Errorf("%s: the stored state of %s is %+v (held %v), want no/no_result", at.what, check, row, held)
			}
		}
		if !holdsPublishedSet(t, rig.Database, at.issue, apitest.CiJobRepository, at.head) {
			t.Errorf("%s: no set of checks is stored", at.what)
		}
		if !named[at.head] {
			t.Errorf("%s: no check.state_changed event names %s", at.what, at.head)
		}
		if left := apitest.MarksOf(t, rig.Database, at.issue); left != 0 {
			t.Errorf("%s: %d marks of %s are left", at.what, left, at.issue)
		}
	}
}

func TestARowRefusedForGoodDropsTheSettlesMarksAndSaysSo(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesTwoChecks)
	testserver.SettleOwed(t, rig)
	refusedHead := strings.ToUpper(apitest.EachHeadH1)
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, refusedHead, "open", rig.Issue)
	if apitest.MarksOf(t, rig.Database, rig.Issue) == 0 {
		t.Fatal("the head's write marked nothing, want the issue owed")
	}

	ran, failed, owed := delivery.CheckStatesSettlerSettleForTest(rig.Settler, poolguard.WithTransactionTracking(t.Context()), rig.Issue)
	if !ran || failed || owed {
		t.Fatalf("the refused settle answered ran=%v failed=%v owed=%v, want ran, no failure and nothing owed", ran, failed, owed)
	}
	if left := apitest.MarksOf(t, rig.Database, rig.Issue); left != 0 {
		t.Fatalf("%d marks of %s are left after the refused settle, want none", left, rig.Issue)
	}
	if _, held := apitest.PublishedRow(t, rig.Database, rig.Issue, apitest.CiJobRepository, refusedHead, "k1"); held {
		t.Fatal("the refused settle stored a state of k1, want nothing stored")
	}
	if holdsPublishedSet(t, rig.Database, rig.Issue, apitest.CiJobRepository, refusedHead) {
		t.Fatal("the refused settle stored a set of checks, want nothing stored")
	}
	delivery.CheckStatesSettlerPassForTest(rig.Settler, poolguard.WithTransactionTracking(t.Context()))
	if left := apitest.MarksOf(t, rig.Database, rig.Issue); left != 0 {
		t.Fatalf("%d marks of %s are left after the next pass, want none", left, rig.Issue)
	}

	rig.Owe(t, rig.Issue)
	wroteAfter := false
	(*core.CheckStatesHooksAfterMarksForTest(delivery.CheckStatesSettlerHooksForTest(rig.Settler))) = func(issue string) {
		if !wroteAfter {
			wroteAfter = true
			rig.Owe(t, issue)
		}
	}
	more, err := delivery.CheckStatesSettlerSettleRoundForTest(rig.Settler, poolguard.WithTransactionTracking(t.Context()), rig.Issue)
	(*core.CheckStatesHooksAfterMarksForTest(delivery.CheckStatesSettlerHooksForTest(rig.Settler))) = nil
	if err != nil || !more {
		t.Fatalf("the refused round answered more=%v, %v; want the mark written after its read left due", more, err)
	}
	if left := apitest.MarksOf(t, rig.Database, rig.Issue); left != 1 {
		t.Fatalf("%d marks of %s are left after the refused round, want the one written after its read", left, rig.Issue)
	}
}

func TestOnlyARefusalForGoodDropsTheMarks(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		code    string
		dropped bool
	}{
		{pgerrcode.CheckViolation, true},
		{pgerrcode.InvalidTextRepresentation, true},
		{pgerrcode.UniqueViolation, false},
		{pgerrcode.ExclusionViolation, false},
	} {
		t.Run(row.code, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesTwoChecks)
			bare := rig.FileIssue(t, "With no Verification document")
			testserver.SettleOwed(t, rig)
			rig.Exec(t, fmt.Sprintf(`
				create function refuse_check_state_sets() returns trigger language plpgsql as $$
				begin
					raise exception 'refused by the test' using errcode = '%s';
				end $$`, row.code))
			rig.Exec(t, `create trigger refuse_check_state_sets before insert on check_state_sets
				for each row execute function refuse_check_state_sets()`)
			apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 80, eachHeadH4, "open", bare)
			before := apitest.MarksOf(t, rig.Database, bare)
			if before == 0 {
				t.Fatal("the head's write marked nothing, want the issue owed")
			}

			ran, failed, owed := delivery.CheckStatesSettlerSettleForTest(rig.Settler, poolguard.WithTransactionTracking(t.Context()), bare)
			left := apitest.MarksOf(t, rig.Database, bare)
			switch {
			case !ran || owed:
				t.Fatalf("the settle answered ran=%v owed=%v, want one that ran and left nothing due", ran, owed)
			case row.dropped && (failed || left != 0):
				t.Fatalf("after a refusal for good the settle answered failed=%v with %d marks left, want no failure and none left", failed, left)
			case !row.dropped && (!failed || left != before):
				t.Fatalf("after a refusal a race can cause the settle answered failed=%v with %d of %d marks left, want a failure and every mark kept", failed, left, before)
			}
			if holdsPublishedSet(t, rig.Database, bare, apitest.CiJobRepository, eachHeadH4) {
				t.Fatal("the refused settle stored a set of checks, want nothing stored")
			}
		})
	}
}

func TestARefusedIssueHoldingUnpublishedStatesIsTriedOnce(t *testing.T) {
	t.Parallel()
	ctx := poolguard.WithTransactionTracking(t.Context())
	rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesTwoChecks)
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
	testserver.SettleOwed(t, rig)
	rig.Exec(t, `update check_states set state = 'yes', reason = '' where issue_key = $1 and check_block_id = 'k1'`, rig.Issue)
	rig.Exec(t, `update check_state_sets set verification_serial = null where issue_key = $1`, rig.Issue)
	rig.Exec(t, `create sequence refused_check_state_writes`)
	rig.Exec(t, `
		create function refuse_check_states() returns trigger language plpgsql as $$
		begin
			perform nextval('refused_check_state_writes');
			raise exception 'refused by the test' using errcode = '`+pgerrcode.CheckViolation+`';
		end $$`)
	rig.Exec(t, `create trigger refuse_check_states before insert or update on check_states
		for each row execute function refuse_check_states()`)
	refusals := func() int64 {
		t.Helper()
		var n int64
		if err := rig.Database.Pool.QueryRow(context.Background(),
			`select case when is_called then last_value else 0 end from refused_check_state_writes`).Scan(&n); err != nil {
			t.Fatalf("read the refusals: %v", err)
		}
		return n
	}

	for range 3 {
		delivery.CheckStatesSettlerPassForTest(rig.Settler, ctx)
	}
	if got := refusals(); got != 1 {
		t.Fatalf("three passes over an issue whose unpublished states Postgres refuses made %d refused writes, want 1", got)
	}
	owed, err := delivery.CheckStatesSettlerOwedIssuesForTest(rig.Settler, ctx)
	if err != nil {
		t.Fatalf("read the owed issues: %v", err)
	}
	if slices.Contains(owed, rig.Issue) {
		t.Fatalf("owedIssues names the refused %s with no mark of it (%v), want it left out", rig.Issue, owed)
	}
	if ran, failed, _ := delivery.CheckStatesSettlerSettleForTest(rig.Settler, ctx, rig.Issue); !ran || failed {
		t.Fatalf("a settle of the held %s with no mark answered ran=%v failed=%v, want one that ran and did not fail", rig.Issue, ran, failed)
	}
	if got := refusals(); got != 1 {
		t.Fatalf("a settle of the held %s with no mark made %d refused writes in all, want 1", rig.Issue, got)
	}

	rig.Owe(t, rig.Issue)
	delivery.CheckStatesSettlerPassForTest(rig.Settler, ctx)
	if got := refusals(); got != 2 {
		t.Fatalf("a pass after a new mark of %s made %d refused writes in all, want 2: a mark settles a refused issue again", rig.Issue, got)
	}
}

func TestASettleThatStoresReleasesARefusedIssue(t *testing.T) {
	t.Parallel()
	ctx := poolguard.WithTransactionTracking(t.Context())
	rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesTwoChecks)
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
	testserver.SettleOwed(t, rig)
	outdated := func() int64 {
		t.Helper()
		var n int64
		if err := rig.Database.Pool.QueryRow(context.Background(),
			`select count(*) from check_states where issue_key = $1 and state = 'yes'`, rig.Issue).Scan(&n); err != nil {
			t.Fatalf("count the outdated states: %v", err)
		}
		return n
	}
	rig.Exec(t, `update check_states set state = 'yes', reason = '' where issue_key = $1 and check_block_id = 'k1'`, rig.Issue)
	rig.Exec(t, `update check_state_sets set verification_serial = null where issue_key = $1`, rig.Issue)
	rig.Exec(t, `
		create function refuse_check_states() returns trigger language plpgsql as $$
		begin
			raise exception 'refused by the test' using errcode = '`+pgerrcode.CheckViolation+`';
		end $$`)
	rig.Exec(t, `create trigger refuse_check_states before insert or update on check_states
		for each row execute function refuse_check_states()`)
	delivery.CheckStatesSettlerPassForTest(rig.Settler, ctx)
	if !delivery.RefusedIssuesHoldsForTest(delivery.CheckStatesSettlerRefusedForTest(rig.Settler), rig.Issue) {
		t.Fatalf("a settle refused for good left %s unheld, want it held as refused", rig.Issue)
	}

	rig.Exec(t, `drop trigger refuse_check_states on check_states`)
	rig.Owe(t, rig.Issue)
	delivery.CheckStatesSettlerPassForTest(rig.Settler, ctx)
	if n := outdated(); n != 0 {
		t.Fatalf("a marked settle once Postgres takes the rows left %d outdated states of %s, want 0", n, rig.Issue)
	}

	rig.Exec(t, `update check_states set state = 'yes', reason = '' where issue_key = $1 and check_block_id = 'k1'`, rig.Issue)
	rig.Exec(t, `update check_state_sets set verification_serial = null where issue_key = $1`, rig.Issue)
	delivery.CheckStatesSettlerPassForTest(rig.Settler, ctx)
	if n := outdated(); n != 0 {
		t.Fatalf("a pass with no mark after %s's settle stored left %d outdated states, want 0: the store did not release it", rig.Issue, n)
	}
}
