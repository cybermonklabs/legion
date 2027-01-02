//go:build testhooks

package projects_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestRankAcrossProjects(t *testing.T) {
	t.Parallel()
	run := func(name string, check func(*testing.T)) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			check(t)
		})
	}
	run("a", testCrossRankConcurrentGap)
	run("b", testCrossRankEqualRun)
	run("d", testCrossRankProjectOrders)
	run("e", testCrossRankEvents)
	run("f", testCrossRankScalePlan)
	run("g", testCrossRankOneNeighbour)
	run("h", testCrossRankRestarts)
	run("i", testCrossRankWaitsForCreate)
	run("j", testCrossRankLists)
	run("k", testCrossRankCollidingKeys)
	run("l", testCrossRankHiddenRun)
	run("m", testCrossRankEarlierProcess)
	run("n", testCrossRankContention)
	run("o", testCrossRankOwnPrivateProject)
	run("p", testCrossRankKeyCollation)
	run("equal run versus a same-project move", testCrossRankEqualVersusOrdinary)
	run("equal run stays visible to incremental reads after a lock wait", testCrossRankUpdatedSince)
	run("equal move with a parent change versus a dependency write", func(t *testing.T) {
		testCrossRankEqualVersusDependencyWrite(t, "parent")
	})
	run("equal move with a priority change versus a dependency write", func(t *testing.T) {
		testCrossRankEqualVersusDependencyWrite(t, "priority")
	})
	run("a move naming one neighbour holds the issue on its other side", testCrossRankLoneNeighbourVersusEqualRun)
	run("equal move naming an issue created after its first read", testCrossRankNamesIssueCreatedMeanwhile)
	run("a create of another project waits for a renumbering move", func(t *testing.T) {
		testCrossRankRenumberVersusRankWrite(t, "create")
	})
	run("a move of another project to its last place waits for a renumbering move", func(t *testing.T) {
		testCrossRankRenumberVersusRankWrite(t, "append")
	})
	run("a create that would share the rank of an issue made after it began", testCrossRankCreateBeforeALaterIssueOfItsRank)
	run("a create that meets an issue of its rank made after each of its tries began", testCrossRankCreateAfterEveryTry)
	run("a create's issue takes the start of the create's transaction as its created_at", testCrossRankCreatedAtIsTheCreatesStart)
	run("children of one parent with no room after it, made at once", testCrossRankChildrenAtOnce)
	run("a renumbering move waits for the renumber key without a queued request", testCrossRankRenumberWaits)
	run("a move where no rank fits renumbers two ranks of two projects", testCrossRankNoRoom)
	run("a renumbering move kept waiting past its window refuses having changed nothing", testCrossRankRenumberWindow)
	run("a move that gives no other issue a new rank waits past 5 seconds", testCrossRankPlainMovePastWindow)
}

func testCrossRankConcurrentGap(t *testing.T) {
	r := testserver.NewCrossRankRig(t, nil)
	a, b := r.Issue("TT", "A", 1), r.Issue("TT", "M", 2)
	p, q := r.Issue("PP", "z", 3), r.Issue("RR", "y", 4)
	before := r.Snapshot()
	holder := r.HoldOwners(a, b)
	ctx, cancel := crossRankContext(t)
	defer cancel()
	moveP := r.Send(ctx, "move P", http.MethodPatch, "/api/v1/issues/"+p, apitest.CrossRankPlace(a, b))
	moveR := testserver.CrossRankElsewhere(r).Send(ctx, "move R", http.MethodPatch, "/api/v1/issues/"+q, apitest.CrossRankPlace(a, b))
	r.AwaitBehind(holder, "move P", moveP)
	r.AwaitBehind(holder, "move R", moveR)
	if err := holder.Commit(context.Background()); err != nil {
		t.Fatal(err)
	}
	requireCrossRank(t, "move P", moveP, http.StatusOK)
	requireCrossRank(t, "move R", moveR, http.StatusOK)
	r.Between(p, a, b, false)
	r.Between(q, a, b, false)
	r.KeepsOthers(before, p, q)
	r.Events(before, p, q)
}

func testCrossRankEqualRun(t *testing.T) {
	for _, third := range []bool{false, true} {
		t.Run(strconv.FormatBool(third), func(t *testing.T) {
			r := testserver.NewCrossRankRig(t, nil)
			a, b := r.Issue("AA", "M", 1), r.Issue("BB", "M", 1)
			if third {
				r.Issue("CC", "M", 2)
			}
			r.Issue("DD", "N", 3)
			moved := r.Issue("PP", "z", 4)
			before := r.Snapshot()
			r.Move(moved, a, b)
			r.Between(moved, a, b, true)
			r.KeepsOthers(before, moved)
			r.Events(before, moved)
		})
	}
}

func testCrossRankProjectOrders(t *testing.T) {
	r := testserver.NewCrossRankRig(t, nil)
	projects := []string{"AA", "BB", "CC", "DD"}
	ranks := []string{"B", "F", "K", "M", "R", "W"}
	var candidates []string
	for i, project := range projects {
		for j, rank := range ranks {
			key := r.Issue(project, rank, i*len(ranks)+j)
			if j%3 != 1 {
				candidates = append(candidates, key)
			}
		}
	}
	before := r.Snapshot()
	var moved []string
	for n := range 20 {
		issue := candidates[(n*7)%len(candidates)]
		order := apitest.CrossRankKeys(r.Snapshot().Cards, issue)
		at := (n * 5) % (len(order) - 1)
		step := r.Snapshot()
		r.Move(issue, order[at], order[at+1])
		r.Between(issue, order[at], order[at+1], true)
		r.KeepsOthers(step, issue)
		r.Events(step, issue)
		moved = append(moved, issue)
	}
	after := r.Snapshot()
	for _, project := range projects {
		of := func(cards []apitest.CrossRankCard) []string {
			var out []string
			for _, card := range cards {
				if card.Project == project && !slices.Contains(moved, card.Key) {
					out = append(out, card.Key)
				}
			}
			return out
		}
		if got, want := of(after.Cards), of(before.Cards); !slices.Equal(got, want) {
			t.Fatalf("project %s's order apart from the moved issues: got %v, want %v", project, got, want)
		}
	}
}

func testCrossRankEvents(t *testing.T) {
	r := testserver.NewCrossRankRig(t, nil)
	a, b, c := r.Issue("AA", "M", 1), r.Issue("BB", "M", 2), r.Issue("CC", "M", 3)
	top, middle := r.Issue("CC", "a", 5), r.Issue("CC", "b", 6)
	for _, link := range [][2]string{{middle, top}, {c, middle}} {
		if response := apitest.DispatchRequest(t, r.H, http.MethodPatch, "/api/v1/issues/"+link[0], map[string]any{"parent": link[1]}, "alice"); response.Code != http.StatusOK {
			t.Fatalf("put %s under %s: %d %s", link[0], link[1], response.Code, response.Body)
		}
	}
	apitest.SeedExec(t, r.Db, "the run issue's rank after its reparent", `update issues set rank = 'M' where key = $1`, c)
	if chain := r.Chain(c); !slices.Equal(chain, []string{middle, top}) {
		t.Fatalf("the fixture's chain above %s: %v, want [%s %s]", c, chain, middle, top)
	}
	moved := r.Issue("PP", "z", 4)
	before := r.Snapshot()
	response := apitest.DispatchRequest(t, r.H, http.MethodPatch, "/api/v1/issues/"+moved,
		map[string]any{"title": "Moved with a new title", "rank": map[string]string{"after": a, "before": b}}, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("move with a title: %d %s", response.Code, response.Body)
	}
	r.Between(moved, a, b, true)
	r.Events(before, moved)
	for _, key := range []string{b, c} {
		var title string
		if err := r.Db.Pool.QueryRow(context.Background(), `select payload->>'title' from events where issue_key = $1 and id > $2`, key, before.Cursor).Scan(&title); err != nil {
			t.Fatal(err)
		}
		if title == "Moved with a new title" {
			t.Fatalf("the rewrite of %s carries the moved issue's title", key)
		}
	}
}

func testCrossRankOneNeighbour(t *testing.T) {
	for _, row := range []struct {
		name             string
		after, equal, at bool
	}{
		{name: "after", after: true}, {name: "before"},
		{name: "after-equal", after: true, equal: true}, {name: "before-equal", equal: true},
		{name: "after-the-last", after: true, at: true}, {name: "before-the-first", at: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := testserver.NewCrossRankRig(t, nil)
			lower, upper := "F", "R"
			if row.equal {
				upper = lower
			}
			first := r.Issue("AA", lower, 1)
			second := r.Issue("BB", upper, 2)
			moved := r.Issue("PP", "z", 3)
			if !row.at {
				r.Issue("CC", "A", 0)
				apitest.SeedExec(t, r.Db, "an issue after the pair", `update issues set rank = 'x' where key = $1`, moved)
				r.Issue("DD", "w", 5)
			}
			before := r.Snapshot()
			switch {
			case row.after && row.at:
				r.Move(moved, second, "")
				r.Between(moved, second, "", true)
			case row.at:
				r.Move(moved, "", first)
				r.Between(moved, "", first, true)
			case row.after:
				r.Move(moved, first, "")
				r.Between(moved, first, second, true)
			default:
				r.Move(moved, "", second)
				r.Between(moved, first, second, true)
			}
			r.KeepsOthers(before, moved)
			r.Events(before, moved)
		})
	}
}

func testCrossRankHiddenRun(t *testing.T) {
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Settle: time.Hour})
	apitest.CreateTestProject(t, rig.Handler, "VISIBLE")
	a := rig.Issue(t, apitest.BrokerTestProject, "Visible after", nil)
	b := rig.Issue(t, "VISIBLE", "Visible before", nil)
	hidden := rig.Issue(t, apitest.PrivateTestProject, "Hidden run issue", nil)
	moved := rig.Issue(t, apitest.BrokerTestProject, "The writer's issue", nil)
	rig.MakePrivate(t)
	r := &apitest.CrossRankRig{T: t, H: rig.Handler, Db: rig.Database}
	for i, key := range []string{a, b, hidden} {
		apitest.SeedExec(t, r.Db, "visible and hidden equal run", `update issues set rank = 'M', created_at = $2 where key = $1`, key, time.Date(2026, 1, 1, 0, 0, i+1, 0, time.UTC))
	}
	apitest.SeedExec(t, r.Db, "the move's issue outside the run", `update issues set rank = 'z' where key = $1`, moved)
	if denied := rig.Send(t, apitest.ScopedToken, http.MethodPatch, "/api/v1/issues/"+hidden, map[string]any{"title": "Forbidden"}); denied.Code < 400 {
		t.Fatalf("the writer writes C: %d %s", denied.Code, denied.Body)
	}
	unseen := rig.Send(t, apitest.ScopedToken, http.MethodPatch, "/api/v1/issues/"+moved, apitest.CrossRankPlace(hidden, ""))
	missing := rig.Send(t, apitest.ScopedToken, http.MethodPatch, "/api/v1/issues/"+moved, apitest.CrossRankPlace(apitest.MissingIssue, ""))
	if unseen.Code != http.StatusBadRequest || unseen.Body.String() != missing.Body.String() {
		t.Fatalf("a neighbour of C answers %d %s, a missing one %d %s", unseen.Code, unseen.Body, missing.Code, missing.Body)
	}
	before := r.Snapshot()
	answer := rig.Send(t, apitest.ScopedToken, http.MethodPatch, "/api/v1/issues/"+moved, apitest.CrossRankPlace(a, b))
	if answer.Code != http.StatusOK {
		t.Fatalf("move through a hidden run: %d %s", answer.Code, answer.Body)
	}
	if strings.Contains(answer.Body.String(), hidden) {
		t.Fatalf("the answer names %s: %s", hidden, answer.Body)
	}
	r.Between(moved, a, b, true)
	r.KeepsOthers(before, moved)
	r.Events(before, moved)
	var writer model.Actor
	if err := r.Db.Pool.QueryRow(context.Background(), `select actor from events where id > $1 and type = 'issue.updated' and issue_key = $2`,
		before.Cursor, moved).Scan(&writer); err != nil {
		t.Fatalf("read the move's own event: %v", err)
	}
	if writer.Kind != "session" || writer.ID != apitest.BrokerTestSession {
		t.Fatalf("the move's own event names actor %+v, want the scoped token's session", writer)
	}
	rows, err := r.Db.Pool.Query(context.Background(), `select issue_key, actor, payload::text from events where id > $1 and type = 'issue.updated'`, before.Cursor)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	sawHidden := false
	for rows.Next() {
		var key, raw string
		var actor model.Actor
		if err := rows.Scan(&key, &actor, &raw); err != nil {
			t.Fatal(err)
		}
		if key == hidden {
			sawHidden = true
			if actor.Kind != writer.Kind || actor.ID != writer.ID || !strings.Contains(raw, `"issue": "`+moved+`"`) && !strings.Contains(raw, `"issue":"`+moved+`"`) {
				t.Fatalf("the hidden issue's event names actor %+v and payload %s", actor, raw)
			}
		} else if strings.Contains(raw, hidden) {
			t.Fatalf("the event of %s names %s: %s", key, hidden, raw)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if !sawHidden {
		t.Fatal("the hidden issue got no event")
	}
}

func testCrossRankEarlierProcess(t *testing.T) {
	for _, registered := range []bool{false, true} {
		t.Run(fmt.Sprintf("rank lock order registered %t", registered), func(t *testing.T) {
			testCrossRankEarlierProcessRegistered(t, registered)
		})
	}
	t.Run("a live process of this rank lock order", testCrossRankProcessOfThisOrder)
}

func testCrossRankEarlierProcessRegistered(t *testing.T, registered bool) {
	r := testserver.NewCrossRankRig(t, nil)
	a, b, moved := r.Issue("AA", "M", 1), r.Issue("BB", "M", 2), r.Issue("PP", "z", 3)
	low, high, other := r.Issue("TT", "A", 4), r.Issue("TT", "G", 5), r.Issue("QQ", "y", 6)
	var earlier string
	if err := r.Db.Pool.QueryRow(context.Background(), `insert into server_processes
		(instance, commit, dashboard_build, signing_keys, owner_lock_protocol, heartbeat_at)
		values (gen_random_uuid(), 'earlier-build', '', '{}', $1, now() + interval '1 hour') returning instance::text`, store.OwnerLockProtocol).Scan(&earlier); err != nil {
		t.Fatal(err)
	}
	if registered {
		apitest.SeedExec(t, r.Db, "the earlier process's rank lock order", `insert into server_process_rank_lock_order (instance, rank_lock_order) values ($1::uuid, $2)`,
			earlier, processes.RankLockOrder-1)
	}
	untouched := r.Written()
	keyed := func() *httptest.ResponseRecorder {
		return apitest.KeyedRequest(t, r.H, http.MethodPatch, "/api/v1/issues/"+moved, apitest.CrossRankPlace(a, b), "alice", "earlier-release-"+moved)
	}
	refused := keyed()
	if code, _ := testserver.RefusalOf(t, refused); refused.Code != http.StatusConflict || code != "RANK_CONTENDED" || apitest.Replayed(refused) {
		t.Fatalf("equal move beside an earlier release: %d replayed=%v %s, want 409 RANK_CONTENDED", refused.Code, apitest.Replayed(refused), refused.Body)
	}
	if now := r.Written(); now != untouched {
		t.Fatal("the refused move changed issues or events")
	}
	r.Move(other, low, high)
	apitest.SeedExec(t, r.Db, "the earlier process's heartbeat lapses", `update server_processes set heartbeat_at = now() - make_interval(secs => $2) where instance = $1::uuid`,
		earlier, (processes.LiveWindow + time.Second).Seconds())
	before := r.Snapshot()
	if retried := keyed(); retried.Code != http.StatusOK || apitest.Replayed(retried) {
		t.Fatalf("the move again under its key once the earlier release stopped: %d replayed=%v %s, want it run again", retried.Code, apitest.Replayed(retried), retried.Body)
	}
	r.Between(moved, a, b, true)
	r.KeepsOthers(before, moved)
}

func testCrossRankOwnPrivateProject(t *testing.T) {
	const sealed, listed, unlisted = "SEALED", "a-token-naming-the-private-project", "a-token-naming-no-project"
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Settle: time.Hour})
	answer := apitest.LiveNamedToken(rig.Caller.Jkt)
	answer.Projects = []string{apitest.PrivateTestProject}
	rig.Broker.Says(listed, answer)
	answerNone := apitest.LiveNamedToken(rig.Caller.Jkt)
	answerNone.Projects = nil
	rig.Broker.Says(unlisted, answerNone)
	apitest.CreateTestProject(t, rig.Handler, sealed)
	first := rig.Issue(t, apitest.PrivateTestProject, "Own neighbour", nil)
	moved := rig.Issue(t, apitest.PrivateTestProject, "Own move", nil)
	rig.Issue(t, apitest.PrivateTestProject, "Own later issue", nil)
	hidden := rig.Issue(t, sealed, "Another private project's issue", nil)
	rig.MakePrivate(t)
	apitest.SeedExec(t, rig.Database, "make another project private", `update projects set owner = $2, visibility = 'private' where key = $1`, sealed, apitest.BrokerTestPerson)
	r := &apitest.CrossRankRig{T: t, H: rig.Handler, Db: rig.Database}
	for _, version := range []string{"v1", "v2"} {
		apitest.SeedExec(t, r.Db, "the move from the end", `update issues set rank = 'y' where key = $1`, moved)
		untouched := r.Written()
		refused := rig.Send(t, unlisted, http.MethodPatch, "/api/"+version+"/issues/"+moved, apitest.CrossRankPlace(first, ""))
		nobody := rig.Send(t, unlisted, http.MethodPatch, "/api/"+version+"/issues/"+apitest.MissingIssue, apitest.CrossRankPlace(first, ""))
		if code, _ := testserver.RefusalOf(t, refused); refused.Code != http.StatusNotFound || code != "ISSUE_NOT_FOUND" || refused.Body.String() != nobody.Body.String() {
			t.Fatalf("%s: a writer that does not see the project moves its issue: %d %s, and an issue nobody holds %d %s; want one 404 ISSUE_NOT_FOUND",
				version, refused.Code, refused.Body, nobody.Code, nobody.Body)
		}
		if now := r.Written(); now != untouched {
			t.Fatalf("%s: the refused move changed issues or events", version)
		}
		before := r.Snapshot()
		if response := rig.Send(t, listed, http.MethodPatch, "/api/"+version+"/issues/"+moved, apitest.CrossRankPlace(first, "")); response.Code != http.StatusOK {
			t.Fatalf("%s: move after an issue of its own private project: %d %s", version, response.Code, response.Body)
		}
		r.Between(moved, first, "", true)
		r.KeepsOthers(before, moved)
		self := rig.Send(t, listed, http.MethodPatch, "/api/"+version+"/issues/"+moved, apitest.CrossRankPlace(moved, ""))
		if code, _ := testserver.RefusalOf(t, self); self.Code != http.StatusBadRequest || code != "RANK_INPUT" {
			t.Fatalf("%s: naming itself: %d %s", version, self.Code, self.Body)
		}
		unseen := rig.Send(t, listed, http.MethodPatch, "/api/"+version+"/issues/"+moved, apitest.CrossRankPlace(hidden, ""))
		missing := rig.Send(t, listed, http.MethodPatch, "/api/"+version+"/issues/"+moved, apitest.CrossRankPlace(apitest.MissingIssue, ""))
		if code, _ := testserver.RefusalOf(t, missing); missing.Code != http.StatusBadRequest || code != "RANK_INPUT" || unseen.Body.String() != missing.Body.String() {
			t.Fatalf("%s: another private project's issue %d %s, a missing key %d %s", version, unseen.Code, unseen.Body, missing.Code, missing.Body)
		}
	}
}
