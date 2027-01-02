//go:build testhooks

package issues_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/prioritystore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const firstRankWrite = "the first rank write"

type rankWrite struct {
	name, method, target string
	body                 any
	status               int
}

func rankMove(list, moved, after, before string) rankWrite {
	return rankWrite{"move " + moved + " after " + after + " before " + before, http.MethodPatch, list + "/" + moved, apitest.CrossRankPlace(after, before), http.StatusOK}
}

func requireStrictRanks(t *testing.T, r *apitest.CrossRankRig, want int, query string) map[string]string {
	t.Helper()
	rows, err := r.Db.Pool.Query(t.Context(), query)
	if err != nil {
		t.Fatal(err)
	}
	placed, err := pgx.CollectRows(rows, pgx.RowToStructByPos[struct{ ID, Rank string }])
	if err != nil {
		t.Fatal(err)
	}
	slices.SortFunc(placed, func(a, b struct{ ID, Rank string }) int { return strings.Compare(a.Rank, b.Rank) })
	if len(placed) != want {
		t.Errorf("the list holds %d ranks, want %d: %v", len(placed), want, placed)
	}
	ranks := map[string]string{}
	for i, row := range placed {
		ranks[row.ID] = row.Rank
		if i > 0 && placed[i-1].Rank == row.Rank {
			t.Errorf("%s and %s both hold the rank %q: %v", placed[i-1].ID, row.ID, row.Rank, placed)
		}
	}
	return ranks
}

func TestRanksTakenAtOnceAreAllDifferent(t *testing.T) {
	t.Parallel()
	for _, list := range []struct {
		name, target, lastRank, ranks string
		create                        func(id string) map[string]any
	}{
		{"board", "/api/v1/issues", "from issues", `select key, rank from issues where project_key = 'TEST'`, func(id string) map[string]any {
			return map[string]any{"project": "TEST", "title": "The card " + id, "force": true}
		}},
		{"priority list", "/api/v2/priorities", "from priority_nodes", `select id, attributes->>'rank' from priority_nodes where kind = 'priority'`, func(id string) map[string]any {
			return map[string]any{"id": id, "title": "The priority " + id}
		}},
	} {
		t.Run(list.name, func(t *testing.T) {
			t.Parallel()
			trace := apitest.NewCrossRankTrace(func(s apitest.CrossRankStatement) bool {
				return s.Request == firstRankWrite && strings.Contains(s.SQL, list.lastRank) && strings.Contains(s.SQL, " desc") && strings.Contains(s.SQL, "limit 1")
			})
			t.Cleanup(trace.Release)
			r := testserver.NewCrossRankRig(t, trace)
			apitest.CreateTestProject(t, r.H, "TEST")
			beside := *r
			beside.Db = storetest.Reopened(t, r.Db, func(*pgxpool.Config) {})
			beside.H, _, _ = testserver.NewTestServer(t, testserver.TestServerOptions{Store: beside.Db, Settle: time.Hour})
			servers := []*apitest.CrossRankRig{r, &beside}
			var ids []string
			for _, id := range []string{"left", "right", "one", "two", "three", "last", "behind"} {
				created := apitest.DispatchRequest(t, r.H, http.MethodPost, list.target, list.create(id), "alice")
				if created.Code != http.StatusCreated {
					t.Fatalf("create %s: %d %s", id, created.Code, created.Body)
				}
				made := apitest.DecodeBody[struct{ Key, ID string }](t, created)
				if list.name == "board" {
					made.ID = made.Key
				}
				ids = append(ids, made.ID)
			}
			left, right, one, two, three, last, behind := ids[0], ids[1], ids[2], ids[3], ids[4], ids[5], ids[6]

			writes := []rankWrite{
				{firstRankWrite, http.MethodPost, list.target, list.create("new-1"), http.StatusCreated},
				{"the second create", http.MethodPost, list.target, list.create("new-2"), http.StatusCreated},
				rankMove(list.target, one, last, behind),
				rankMove(list.target, two, last, behind),
				rankMove(list.target, three, last, behind),
				rankMove(list.target, left, right, ""),
				rankMove(list.target, right, left, ""),
			}
			answers := make([]<-chan *httptest.ResponseRecorder, len(writes))
			for i, write := range writes {
				answers[i] = servers[i%len(servers)].Send(testwait.Context(t), write.name, write.method, write.target, write.body)
				if i == 0 {
					testwait.Receive(t, "the first rank write to read the end of the list", trace.Arrived)
					continue
				}
				testwait.Until(t, write.name+" to wait or to answer", func() (int, bool) {
					settled, err := storetest.CountLockWaits(t.Context(), r.Db, "%")
					if err != nil {
						t.Fatal(err)
					}
					for _, server := range servers {
						settled += server.Db.Pool.WritersInMemoryForTest()
					}
					for _, answer := range answers[1 : i+1] {
						settled += len(answer)
					}
					return settled, settled >= i
				})
			}
			trace.Release()
			for i, write := range writes {
				if answer := apitest.AwaitResponse(t, answers[i]); answer.Code != write.status {
					t.Errorf("%s answered %d %s, want %d", write.name, answer.Code, answer.Body, write.status)
				}
			}
			ranks := requireStrictRanks(t, r, len(ids)+2, list.ranks)
			for _, id := range []string{one, two, three} {
				if ranks[id] <= ranks[last] || ranks[id] >= ranks[behind] {
					t.Errorf("%s has the rank %q, want it between %s's %q and %s's %q", id, ranks[id], last, ranks[last], behind, ranks[behind])
				}
			}
		})
	}
}

func seedRankedPriorities(t *testing.T, r *apitest.CrossRankRig, ids ...string) {
	t.Helper()
	for _, id := range ids {
		apitest.CreateTestPriority(t, r.H, map[string]any{"id": id, "title": "Priority " + id}, "alice")
	}
}

const priorityRanks = `select id, attributes->>'rank' from priority_nodes where kind = 'priority'`

func TestAPriorityMoveTakesTheRankLockBeforeItsRow(t *testing.T) {
	t.Parallel()
	r := testserver.NewCrossRankRig(t, nil)
	seedRankedPriorities(t, r, "first", "second", "moved")
	holder := beginFeed(t, r.Db)
	if _, err := prioritystore.LockRanks(t.Context(), holder); err != nil {
		t.Fatal(err)
	}

	answer := r.Send(testwait.Context(t), "the edit", http.MethodPatch, "/api/v1/priorities/moved",
		map[string]any{"title": "Renamed", "expected": map[string]any{"title": "Priority moved"}, "rank": map[string]string{"after": "first"}})
	r.AwaitBehind(holder, "the edit", answer)
	if _, err := holder.Exec(t.Context(), `select 1 from priority_nodes where kind = 'priority' and id = 'moved' for update nowait`); err != nil {
		t.Fatalf("lock the row of the priority that waits for the list's rank lock: %v", err)
	}
	if err := holder.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := apitest.AwaitResponse(t, answer); got.Code != http.StatusOK {
		t.Fatalf("the edit answered %d %s, want %d", got.Code, got.Body, http.StatusOK)
	}
	ranks := requireStrictRanks(t, r, 3, priorityRanks)
	if ranks["first"] >= ranks["moved"] || ranks["moved"] >= ranks["second"] {
		t.Errorf("the moved priority's rank does not stand between its neighbours': %v", ranks)
	}
}

func TestAnEditAndAMoveOfOnePriorityBothCommit(t *testing.T) {
	t.Parallel()
	const edit, move = "the change of title and place", "the move"
	for _, held := range []string{edit, move} {
		t.Run(held+" holds its first lock", func(t *testing.T) {
			t.Parallel()
			trace := apitest.NewCrossRankTrace(func(s apitest.CrossRankStatement) bool {
				return s.Request == held && (strings.Contains(fmt.Sprint(s.SQL, s.Args), "priority-rank") ||
					strings.Contains(s.SQL, "priority_nodes") && strings.Contains(s.SQL, "update"))
			})
			t.Cleanup(trace.Release)
			r := testserver.NewCrossRankRig(t, trace)
			seedRankedPriorities(t, r, "left", "moved", "right")
			writes := map[string]map[string]any{
				edit: {"title": "Renamed", "rank": map[string]string{"before": "left"}},
				move: {"rank": map[string]string{"after": "right"}},
			}
			other := edit
			if held == edit {
				other = move
			}
			send := func(server *apitest.CrossRankRig, name string) <-chan *httptest.ResponseRecorder {
				return server.Send(testwait.Context(t), name, http.MethodPatch, "/api/v1/priorities/moved", writes[name])
			}
			elsewhere := testserver.CrossRankElsewhere(r)
			first := send(r, held)
			testwait.Receive(t, held+" to take its first lock", trace.Arrived)
			second := send(elsewhere, other)
			r.AwaitBlockedBy(other, held, second)
			trace.Release()
			for name, answer := range map[string]<-chan *httptest.ResponseRecorder{held: first, other: second} {
				if got := apitest.AwaitResponse(t, answer); got.Code != http.StatusOK {
					t.Errorf("%s answered %d %s, want %d", name, got.Code, got.Body, http.StatusOK)
				}
			}
			ranks := requireStrictRanks(t, r, 3, priorityRanks)
			if other == move && ranks["moved"] <= ranks["right"] || other == edit && ranks["moved"] >= ranks["left"] {
				t.Errorf("the ranks are %v, want the priority where %s, the later write, put it", ranks, other)
			}
			if renamed := apitest.CountRows(t, r.Db, `select count(*) from priority_nodes where id = 'moved' and attributes->>'title' = 'Renamed'`); renamed != 1 {
				t.Errorf("the priority lost its new title")
			}
		})
	}
}

func TestACreateAMoveAndAReadMarkOfOneProjectAllCommit(t *testing.T) {
	t.Parallel()
	r := testserver.NewCrossRankRig(t, nil)
	first, second, moved := r.Issue("TEST", "M", 1), r.Issue("TEST", "R", 2), r.Issue("TEST", "z", 3)
	comments := "/api/v1/issues/" + moved + "/comments"
	question := apitest.DispatchRequest(t, r.H, http.MethodPost, comments, map[string]any{"body": "Is it ready?"}, "alice")
	if question.Code != http.StatusCreated {
		t.Fatalf("ask on %s: %d %s", moved, question.Code, question.Body)
	}
	thread := apitest.DecodeBody[struct{ ID string }](t, question).ID
	if reply := apitest.DispatchRequest(t, r.H, http.MethodPost, comments, map[string]any{"body": "Yes.", "reply_to": thread}, "bob"); reply.Code != http.StatusCreated {
		t.Fatalf("reply on %s: %d %s", moved, reply.Code, reply.Body)
	}
	holder := beginFeed(t, r.Db)
	if err := store.LockOwners(t.Context(), holder, store.ProjectOwner("TEST"), store.IssueOwner(moved)); err != nil {
		t.Fatal(err)
	}

	writes := []rankWrite{
		{"the create", http.MethodPost, "/api/v1/issues", map[string]any{"project": "TEST", "title": "A new card", "force": true}, http.StatusCreated},
		rankMove("/api/v1/issues", moved, first, second),
		{"the read mark", http.MethodPut, "/api/v1/me/threads/" + thread + "/read", map[string]any{"read_through": time.Now().UTC().Format(time.RFC3339Nano)}, http.StatusNoContent},
	}
	answers := make([]<-chan *httptest.ResponseRecorder, len(writes))
	for i, write := range writes {
		answers[i] = r.Send(testwait.Context(t), write.name, write.method, write.target, write.body)
		awaitWaiting(t, r.Db, write.name+" to wait behind the held locks", i+1)
	}
	if err := holder.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	for i, write := range writes {
		if answer := apitest.AwaitResponse(t, answers[i]); answer.Code != write.status {
			t.Errorf("%s answered %d %s, want %d", write.name, answer.Code, answer.Body, write.status)
		}
	}
	r.Between(moved, first, second, true)
	requireStrictRanks(t, r, 4, `select key, rank from issues where project_key = 'TEST'`)
}
