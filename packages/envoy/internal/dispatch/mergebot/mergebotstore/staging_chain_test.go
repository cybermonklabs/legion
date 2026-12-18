package mergebotstore_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const chainRepo = "acme/widgets"

// chainLink is a staging of members first and first+1, built on base, after the staging ahead
// (uuid.Nil for none).
func chainLink(t *testing.T, ahead uuid.UUID, base string, first int) mergebot.Staging {
	t.Helper()
	return mergebot.Staging{Repo: chainRepo, ID: newID(t), Group: newID(t), Ahead: ahead, BaseSHA: base,
		Members: []mergebot.Member{{Number: first, Head: fmt.Sprintf("head-%d", first)}, {Number: first + 1, Head: fmt.Sprintf("head-%d", first+1)}}}
}

// startBuilt starts link under depth and records its build at sha, failing the test unless both hold.
func startBuilt(t *testing.T, s *mergebotstore.Store, link mergebot.Staging, depth int, sha string) {
	t.Helper()
	if ok, err := s.StartStaging(t.Context(), link, depth); !ok || err != nil {
		t.Fatalf("start %s at depth %d = %v, %v", link.ID, depth, ok, err)
	}
	if ok, err := s.RecordStagingBuild(t.Context(), link.Repo, link.ID, sha, "tree-"+sha, []string{"c-" + sha, sha}); !ok || err != nil {
		t.Fatalf("build %s = %v, %v", link.ID, ok, err)
	}
}

func refused(t *testing.T, s *mergebotstore.Store, link mergebot.Staging, depth int, why string) {
	t.Helper()
	if ok, err := s.StartStaging(t.Context(), link, depth); ok || err != nil {
		t.Fatalf("%s: start at depth %d = %v, %v; want refused", why, depth, ok, err)
	}
}

// The chain depth bounds the repository's unended stagings: at depth 1 a second staging is refused
// whatever it names, and at depth 2 a follower built on the staging commit of the staging ahead
// starts beside it while a third is refused.
func TestMergeBotStagingStartsUpToTheRepositorysDepth(t *testing.T) {
	t.Parallel()
	t.Run("depth 1 refuses a second", func(t *testing.T) {
		t.Parallel()
		s, _ := openStore(t)
		first := chainLink(t, uuid.Nil, "main", 1)
		startBuilt(t, s, first, 1, "sha-1")
		refused(t, s, chainLink(t, first.ID, "sha-1", 3), 1, "a follower at depth 1")
		refused(t, s, chainLink(t, uuid.Nil, "main", 3), 1, "a second group on main at depth 1")
	})
	t.Run("depth 2 holds two and refuses a third", func(t *testing.T) {
		t.Parallel()
		s, _ := openStore(t)
		first := chainLink(t, uuid.Nil, "main", 1)
		startBuilt(t, s, first, 2, "sha-1")
		second := chainLink(t, first.ID, "sha-1", 3)
		startBuilt(t, s, second, 2, "sha-2")
		refused(t, s, chainLink(t, second.ID, "sha-2", 5), 2, "a third at depth 2")
		chain, _, err := s.InFlightStagings(t.Context(), chainRepo)
		if err != nil || len(chain) != 2 || chain[0].ID != first.ID || chain[1].ID != second.ID ||
			chain[0].Ahead != uuid.Nil || chain[1].Ahead != first.ID || chain[1].BaseSHA != "sha-1" {
			t.Fatalf("in flight = %+v, %v; want %s then its follower %s on sha-1", chain, err, first.ID, second.ID)
		}
		if head, _, found, err := s.InFlightStaging(t.Context(), chainRepo); err != nil || !found || head.ID != first.ID {
			t.Fatalf("head of the chain = %s, %t, %v; want %s", head.ID, found, err, first.ID)
		}
	})
	t.Run("a follower names the newest live staging and its staging commit", func(t *testing.T) {
		t.Parallel()
		s, _ := openStore(t)
		first := chainLink(t, uuid.Nil, "main", 1)
		if ok, err := s.StartStaging(t.Context(), first, 2); !ok || err != nil {
			t.Fatal(ok, err)
		}
		refused(t, s, chainLink(t, first.ID, "sha-1", 3), 2, "a follower of an unbuilt staging")
		if ok, err := s.RecordStagingBuild(t.Context(), chainRepo, first.ID, "sha-1", "tree-sha-1", []string{"sha-1"}); !ok || err != nil {
			t.Fatal(ok, err)
		}
		refused(t, s, chainLink(t, first.ID, "main", 3), 2, "a follower on main instead of its predecessor's commit")
		refused(t, s, chainLink(t, newID(t), "sha-1", 3), 2, "a follower of a staging that is not in flight")
		refused(t, s, chainLink(t, uuid.Nil, "main", 3), 2, "a second group on main while one is in flight")
		startBuilt(t, s, chainLink(t, first.ID, "sha-1", 3), 2, "sha-2") // control: the same follower, rightly named
	})
}

// A group ahead does not reset a cooldown: a follower discarded with its group ahead ends
// discarded, and that ending is no step of its members' cooldown chain, so their next third cancel
// cools them down twice as long as the one before.
func TestMergeBotStagingADiscardedFollowerKeepsItsMembersCooldownChain(t *testing.T) {
	t.Parallel()
	s, p := openStore(t)
	unit := chainLink(t, uuid.Nil, "main", 1)
	cancelledThrice := func(st mergebot.Staging) int {
		t.Helper()
		if ok, err := s.StartStaging(t.Context(), st, 2); !ok || err != nil {
			t.Fatalf("start %s = %v, %v", st.ID, ok, err)
		}
		if ok, err := s.EndStaging(t.Context(), chainRepo, st.ID, 0, 0, mergebot.StagingCancelledThrice, nil, nil, mergebot.ModeStage); !ok || err != nil {
			t.Fatalf("end %s = %v, %v", st.ID, ok, err)
		}
		var count int
		if err := p.QueryRow(t.Context(), `select cooldown_count from merge_bot_stagings where repo=$1 and id=$2`, chainRepo, st.ID).Scan(&count); err != nil {
			t.Fatal(err)
		}
		if _, err := p.Exec(t.Context(), `update merge_bot_stagings set ended_at=ended_at-interval '5 hours' where repo=$1 and id=$2`, chainRepo, st.ID); err != nil {
			t.Fatal(err)
		}
		return count
	}
	if count := cancelledThrice(unit); count != 1 {
		t.Fatalf("first cooldown count = %d, want 1", count)
	}
	ahead := chainLink(t, uuid.Nil, "main", 3)
	startBuilt(t, s, ahead, 2, "sha-ahead")
	follower := unit
	follower.ID, follower.Ahead, follower.BaseSHA = newID(t), ahead.ID, "sha-ahead"
	startBuilt(t, s, follower, 2, "sha-follower")
	if ok, err := s.EndStaging(t.Context(), chainRepo, ahead.ID, 0, 0, mergebot.StagingLeaves, nil, nil, mergebot.ModeStage); !ok || err != nil {
		t.Fatalf("end the group ahead = %v, %v", ok, err)
	}
	if discarded, err := s.DiscardFollowers(t.Context(), chainRepo); discarded != 1 || err != nil {
		t.Fatalf("discarded %d followers, %v", discarded, err)
	}
	if got, found, err := s.Staging(t.Context(), chainRepo, follower.ID); err != nil || !found || got.Verdict != mergebot.StagingDiscarded || got.EndedAt.IsZero() {
		t.Fatalf("the follower with no push sent = %+v, %t, %v; want ended discarded", got, found, err)
	}
	again := unit
	again.ID = newID(t)
	if count := cancelledThrice(again); count != 2 {
		t.Fatalf("cooldown count after a discarded follower = %d, want 2: the discard reset the chain", count)
	}
}

// pushedFollower starts at depth 2 group ahead A (#1, #2) on main with its run 100 bound, and
// follower B (#3, #4) on A's staging commit with its run 200 bound and unfinished. It answers both.
func pushedFollower(t *testing.T, s *mergebotstore.Store) (ahead, follower mergebot.Staging) {
	t.Helper()
	ahead = chainLink(t, uuid.Nil, "main", 1)
	startBuilt(t, s, ahead, 2, "sha-1")
	follower = chainLink(t, ahead.ID, "sha-1", 3)
	startBuilt(t, s, follower, 2, "sha-2")
	for _, st := range []struct {
		id  uuid.UUID
		run int64
	}{{ahead.ID, 100}, {follower.ID, 200}} {
		push := mergebot.StagingPush{N: 1, Ref: fmt.Sprintf("automation/merge-bot/%s/1", st.id), Reason: mergebot.PushFirst}
		if ok, err := s.IntendPush(t.Context(), chainRepo, st.id, 0, 0, push); !ok || err != nil {
			t.Fatalf("intend the push of %s = %v, %v", st.id, ok, err)
		}
		if ok, err := s.MarkPushSent(t.Context(), chainRepo, st.id, 1); !ok || err != nil {
			t.Fatalf("send the push of %s = %v, %v", st.id, ok, err)
		}
		if ok, err := s.RecordStagingRun(t.Context(), chainRepo, st.id, 1, st.run); !ok || err != nil {
			t.Fatalf("bind run %d to %s = %v, %v", st.run, st.id, ok, err)
		}
	}
	return ahead, follower
}

// Each way the group ahead ends decides its follower at depth 2. A group ahead that runs, or passed
// in land mode and lands or landed, keeps the follower. Every other ending, a pass that ended in
// stage or drain without landing included, discards it: before the discard no stale writer can
// judge, count or push it, the discard tells each member with the group ahead and its run and blames
// none, and after it the follower whose run goes on takes no write until its run ends discarded.
func TestMergeBotStagingEveryEndingOfTheGroupAheadDecidesItsFollower(t *testing.T) {
	t.Parallel()
	type ending struct {
		name, verdict, mode string
		ended, discarded    bool
		falls               bool
	}
	endings := []ending{
		{name: "running"},
		{name: "passed and landing", verdict: "passed", mode: mergebot.ModeLand},
		{name: "lands and landing", verdict: "lands", mode: mergebot.ModeLand},
		{name: "passed and landed", verdict: "passed", mode: mergebot.ModeLand, ended: true},
		{name: "lands and landed", verdict: "lands", mode: mergebot.ModeLand, ended: true},
		{name: "discarded while running", discarded: true, falls: true},
		{name: "landing failed", verdict: "passed", mode: mergebot.ModeLand, discarded: true, falls: true},
		{name: "passed in stage", verdict: "passed", mode: mergebot.ModeStage, ended: true, falls: true},
		{name: "lands in stage", verdict: "lands", mode: mergebot.ModeStage, ended: true, falls: true},
		{name: "passed in drain", verdict: "passed", mode: mergebot.ModeDrain, ended: true, falls: true},
	}
	for _, verdict := range []mergebot.StagingVerdict{mergebot.StagingLeaves, mergebot.StagingSplits, mergebot.StagingCancelledThrice,
		mergebot.StagingConflict, mergebot.StagingBuildChanged, mergebot.StagingUnknown, mergebot.StagingNotReady,
		mergebot.StagingStalled, mergebot.StagingRetryUnproven, mergebot.StagingDiscarded} {
		endings = append(endings, ending{name: string(verdict), verdict: string(verdict), mode: mergebot.ModeLand,
			ended: true, discarded: verdict == mergebot.StagingDiscarded, falls: true})
	}
	for _, e := range endings {
		t.Run(e.name, func(t *testing.T) {
			t.Parallel()
			s, p := openStore(t)
			ahead, follower := pushedFollower(t, s)
			if _, err := p.Exec(t.Context(), `update merge_bot_stagings set verdict=nullif($3,''),ended_mode=nullif($4,''),
 ended_at=case when $5 then clock_timestamp() end,discarded_at=case when $6 then clock_timestamp() end,
 tested_at=case when $3 in ('passed','lands') then clock_timestamp() end where repo=$1 and id=$2`,
				chainRepo, ahead.ID, e.verdict, e.mode, e.ended, e.discarded); err != nil {
				t.Fatal(err)
			}
			// A writer that read the follower before its group ahead ended.
			if _, counted, err := s.ObserveCancels(t.Context(), chainRepo, follower.ID, 1, 200, []string{"start"}); err != nil || counted == e.falls {
				t.Fatalf("a stale cancel of the follower counted = %v, %v; want %v", counted, err, !e.falls)
			}
			discarded, err := s.DiscardFollowers(t.Context(), chainRepo)
			if err != nil || (discarded == 1) != e.falls || discarded > 1 {
				t.Fatalf("discarded %d followers, %v; want the follower discarded = %v", discarded, err, e.falls)
			}
			left := chainDepartures(t, p, follower.ID)
			if !e.falls {
				if got, _, _ := s.Staging(t.Context(), chainRepo, follower.ID); !got.DiscardedAt.IsZero() || len(left) != 0 {
					t.Fatalf("the follower of a group ahead that stands = %+v, departures %+v; want it live and untold", got, left)
				}
				return
			}
			got, _, err := s.Staging(t.Context(), chainRepo, follower.ID)
			if err != nil || got.DiscardedAt.IsZero() || !got.EndedAt.IsZero() {
				t.Fatalf("the follower with its run going = %+v, %v; want discarded and unended", got, err)
			}
			if len(left) != 2 || left[0].Number != 3 || left[1].Number != 4 {
				t.Fatalf("departures = %+v; want one for each member", left)
			}
			for _, l := range left {
				if l.Reason != mergebot.LeftDiscarded || l.Run != 100 || !strings.Contains(l.Test, ahead.ID.String()) || !strings.Contains(l.Test, "after run 100") {
					t.Fatalf("departure %+v; want a discarded notice naming group ahead %s and its run 100", l, ahead.ID)
				}
			}
			// Writers that read the follower before its discard.
			ended, endErr := s.EndStaging(t.Context(), chainRepo, follower.ID, 1, 200, mergebot.StagingPassed, nil, nil, mergebot.ModeStage)
			_, counted, cancelErr := s.ObserveCancels(t.Context(), chainRepo, follower.ID, 1, 200, []string{"start"})
			pushed, pushErr := s.IntendPush(t.Context(), chainRepo, follower.ID, 1, 200, mergebot.StagingPush{N: 2, Ref: fmt.Sprintf("automation/merge-bot/%s/2", follower.ID), Reason: mergebot.PushOutsideCancel})
			completed, completeErr := s.RecordStagingCompletion(t.Context(), chainRepo, follower.ID, 1, 200)
			unknown, unknownErr := s.EndUnknownStaging(t.Context(), chainRepo, follower.ID, 1, 200, "no member named", mergebot.ModeStage)
			if err := errors.Join(endErr, cancelErr, pushErr, completeErr, unknownErr); err != nil || ended || counted || pushed || completed || unknown {
				t.Fatalf("a discarded follower took a stale write: ended %v, cancel %v, push %v, completion %v, unknown %v; %v", ended, counted, pushed, completed, unknown, err)
			}
			if late, _, _ := s.Staging(t.Context(), chainRepo, follower.ID); late.Verdict != "" || len(late.Cancels) != 0 || len(late.Pushes) != 1 || !late.Pushes[0].CompletedAt.IsZero() {
				t.Fatalf("the discarded follower changed: %+v", late)
			}
			if ok, err := s.EndDiscardedStaging(t.Context(), chainRepo, follower.ID); !ok || err != nil {
				t.Fatalf("end the discarded follower once its run ended = %v, %v", ok, err)
			}
			if over, _, _ := s.Staging(t.Context(), chainRepo, follower.ID); over.Verdict != mergebot.StagingDiscarded || over.EndedAt.IsZero() {
				t.Fatalf("the follower after its run = %+v; want ended discarded", over)
			}
		})
	}
}

// chainDepartures is the departures recorded for staging id, by number.
func chainDepartures(t *testing.T, p *store.Pool, id uuid.UUID) []mergebot.StagingLeft {
	t.Helper()
	rows, err := p.Query(t.Context(), `select number,reason,run,test from merge_bot_staging_left where repo=$1 and staging=$2 order by number`, chainRepo, id)
	if err != nil {
		t.Fatal(err)
	}
	left, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (mergebot.StagingLeft, error) {
		var l mergebot.StagingLeft
		err := row.Scan(&l.Number, &l.Reason, &l.Run, &l.Test)
		return l, err
	})
	if err != nil {
		t.Fatal(err)
	}
	return left
}

// A landing that already failed takes no later departure: the first failure stands, and a stale read
// blames no member. The control is a departure before the failure.
func TestMergeBotStagingAFailedLandingTakesNoLaterDeparture(t *testing.T) {
	t.Parallel()
	s, p := openStore(t)
	landing := chainLink(t, uuid.Nil, "main", 1)
	startBuilt(t, s, landing, 1, "sha-1")
	if ok, err := s.EndStaging(t.Context(), chainRepo, landing.ID, 0, 0, mergebot.StagingPassed, nil, nil, mergebot.ModeLand); !ok || err != nil {
		t.Fatalf("pass the landing = %v, %v", ok, err)
	}
	depart := func(number int) {
		t.Helper()
		left := mergebot.StagingLeft{Repo: chainRepo, Staging: landing.ID, Number: number, Head: fmt.Sprintf("head-%d", number), Reason: mergebot.LeftNotReady, Test: "member head changed"}
		if err := s.RecordLandingDeparture(t.Context(), left); err != nil {
			t.Fatal(err)
		}
	}
	depart(1)
	if err := s.FailLanding(t.Context(), chainRepo, landing.ID, "a queued head changed"); err != nil {
		t.Fatal(err)
	}
	depart(2)
	if left := chainDepartures(t, p, landing.ID); len(left) != 1 || left[0].Number != 1 {
		t.Fatalf("departures = %+v; want only #1's, recorded before the landing failed", left)
	}
}

// A passed follower's head checks wait until its group ahead landed: only the first unmerged group
// stands, and a green group posts its head checks once every group ahead of it merged. The group
// ahead's own head checks are the control.
func TestMergeBotGroupCheckAFollowersHeadChecksWaitForItsGroupAheadToLand(t *testing.T) {
	t.Parallel()
	s, p := openStore(t)
	ahead := chainLink(t, uuid.Nil, "main", 1)
	startBuilt(t, s, ahead, 2, "sha-1")
	follower := chainLink(t, ahead.ID, "sha-1", 3)
	startBuilt(t, s, follower, 2, "sha-2")
	for _, st := range []mergebot.Staging{ahead, follower} {
		if ok, err := s.EndStaging(t.Context(), chainRepo, st.ID, 0, 0, mergebot.StagingPassed, nil, nil, mergebot.ModeLand); !ok || err != nil {
			t.Fatalf("pass %s = %v, %v", st.ID, ok, err)
		}
	}
	headChecks := func(id uuid.UUID) int {
		t.Helper()
		if _, err := s.NewMergeGroups(t.Context(), chainRepo, 10); err != nil {
			t.Fatal(err)
		}
		var n int
		if err := p.QueryRow(t.Context(), `select count(*) from merge_bot_tree_checks where repo=$1 and staging=$2 and kind='head'`, chainRepo, id).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if got := headChecks(ahead.ID); got != 2 {
		t.Fatalf("the landing group ahead has %d head checks, want 2", got)
	}
	if got := headChecks(follower.ID); got != 0 {
		t.Fatalf("the follower has %d head checks while its group ahead lands, want 0", got)
	}
	if _, err := p.Exec(t.Context(), `update merge_bot_stagings set ended_at=clock_timestamp() where repo=$1 and id=$2`, chainRepo, ahead.ID); err != nil {
		t.Fatal(err)
	}
	if got := headChecks(follower.ID); got != 2 {
		t.Fatalf("the follower has %d head checks once its group ahead landed, want 2", got)
	}
}
