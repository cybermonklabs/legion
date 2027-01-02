//go:build testhooks

package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/events"
)

var zzProjects = []string{"ALFA", "BETA", "CETA"}

const zzEach = 7

func zzNumber(name string, otherwise int) int {
	if n, err := strconv.Atoi(os.Getenv(name)); err == nil {
		return n
	}
	return otherwise
}

func zzSeed(t *testing.T, rig *orderRig, draw *rand.Rand) {
	statuses := []string{"todo", "in_progress", "todo", "in_progress", "backlog", "triage", "testing", "done"}
	for _, project := range zzProjects {
		storedSQL(fmt.Sprintf(`insert into projects (key, name, default_assignee, next_number) values ('%s', '%s', 'alice', %d)`, project, project, zzEach+1))(t, rig, strings.NewReplacer())
		for n := 1; n <= zzEach; n++ {
			status := statuses[draw.IntN(len(statuses))]
			storedSQL(fmt.Sprintf(`insert into issues (key, project_key, number, title, created_by, rank, status, closed_at) values ('%s-%d', '%s', %d, 'Issue', '{"kind":"user","id":"alice"}', '%c', '%s', case when '%s' = 'done' then now() end)`,
				project, n, project, n, rune('b'+2*draw.IntN(3)), status, status))(t, rig, strings.NewReplacer())
		}
	}
}

// zzDeliver gives about a third of the issues a merged task and a task that passed without a commit: with
// planned delivery on, such an issue counts as delivered only while it has no blocker.
func zzDeliver(t *testing.T, rig *orderRig, draw *rand.Rand) int {
	delivered := 0
	for p, project := range zzProjects {
		for n := 1; n <= zzEach; n++ {
			if draw.IntN(3) != 0 {
				continue
			}
			key, id := fmt.Sprintf("%s-%d", project, n), 100*(p+1)+n
			delivered++
			storedSQL(plannedMerge, boundPull, mergedPull, finalizedMerge, secondMergeTaken, unplacedRun, reportWithNoCommit, passedWithNoCommit)(t, rig, strings.NewReplacer(
				"FAR-3", key, "'FAR'", "'"+project+"'", "acme/pair", "acme/"+strings.ToLower(key), "31, 3107", fmt.Sprintf("%d, %d", id, 1000+id),
				"@alice", `{"kind":"user","id":"alice"}`, "@run", fmt.Sprintf("00000000-0000-4000-8000-%012d", id)))
		}
	}
	return delivered
}

func zzKey(draw *rand.Rand) string {
	return fmt.Sprintf("%s-%d", zzProjects[draw.IntN(len(zzProjects))], 1+draw.IntN(zzEach))
}

func zzWrite(draw *rand.Rand) (string, string, string, string) {
	status := func() string {
		return []string{"backlog", "todo", "in_progress", "testing", "done", "icebox", "triage", "done", "todo"}[draw.IntN(9)]
	}
	key := zzKey(draw)
	v1, v2 := "/api/v1/issues/"+key, "/api/v2/issues/"+key
	project := key[:4]
	peer := fmt.Sprintf("%s-%d", project, 1+draw.IntN(zzEach))
	switch draw.IntN(36) {
	case 0, 1:
		return "status v1", http.MethodPatch, v1, fmt.Sprintf(`{"status":%q}`, status())
	case 2:
		return "status v2", http.MethodPatch, v2, fmt.Sprintf(`{"status":%q}`, status())
	case 3, 20, 21, 22:
		return "state", http.MethodPut, v2 + "/state", fmt.Sprintf(`{"state":%q}`, status())
	case 4, 23, 24:
		return "state with children", http.MethodPut, v2 + "/state", fmt.Sprintf(`{"state":%q,"include_children":true}`, status())
	case 26, 27, 28, 29, 30, 31:
		return "state that frees its children", http.MethodPut, v2 + "/state", fmt.Sprintf(`{"state":%q,"unlink_children":true}`, status())
	case 32, 33:
		return zzReasonedClose, http.MethodPost, v2 + "/close", ""
	case 34, 35:
		return zzVerifiedClose, http.MethodPost, v2 + "/close", ""
	case 5, 6:
		return "rank", http.MethodPatch, v1, fmt.Sprintf(`{"rank":{%q:%q}}`, []string{"before", "after"}[draw.IntN(2)], peer)
	case 7:
		return "parent", http.MethodPatch, v1, fmt.Sprintf(`{"parent":%q}`, zzKey(draw))
	case 8:
		return "no parent", http.MethodPatch, v1, `{"parent":null}`
	case 9:
		return "needs_add", http.MethodPatch, v1, fmt.Sprintf(`{"needs_add":[%q]}`, zzKey(draw))
	case 10:
		return "needs_remove", http.MethodPatch, v1, fmt.Sprintf(`{"needs_remove":[%q]}`, zzKey(draw))
	case 11:
		return "blocked_by", http.MethodPatch, v1, fmt.Sprintf(`{"blocked_by":[%q,%q]}`, zzKey(draw), zzKey(draw))
	case 12:
		return "status and blocker", http.MethodPatch, v1, fmt.Sprintf(`{"status":%q,"blocked_by":[%q]}`, status(), zzKey(draw))
	case 15:
		return "needs", http.MethodPatch, v1, fmt.Sprintf(`{"needs":[%q]}`, zzKey(draw))
	case 16:
		return "no blockers", http.MethodPatch, v1, `{"blocked_by":[]}`
	case 17, 18:
		return zzSameList, http.MethodPatch, v1, ""
	case 13:
		return "priority", http.MethodPatch, v1, fmt.Sprintf(`{"priority":%d}`, 1+draw.IntN(4))
	case 14:
		return "priority and blocker", http.MethodPatch, v1, fmt.Sprintf(`{"priority":%d,"needs_add":[%q]}`, 1+draw.IntN(4), zzKey(draw))
	default:
		return "create", http.MethodPost, "/api/v1/issues", fmt.Sprintf(`{"project":%q,"title":"New %d","force":true,"blocked_by":[%q]}`, project, draw.Int64(), zzKey(draw))
	}
}

const (
	zzSameList      = "the same blockers"
	zzReasonedClose = "close with a reason"
	zzVerifiedClose = "verified close with a comment"
)

func zzCloseBody(t *testing.T, rig *orderRig, target, kind string) string {
	t.Helper()
	key := strings.TrimSuffix(strings.TrimPrefix(target, "/api/v2/issues/"), "/close")
	body := map[string]any{"request_id": uuid.NewString(), "expected_revision": apitest.IssueLastSeq(t, rig.db, key)}
	if kind == zzReasonedClose {
		body["reason"] = "No longer needed."
	} else {
		body["comment"] = "Every check passed."
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

func zzBlockersOf(t *testing.T, rig *orderRig, target string) string {
	t.Helper()
	var keys []string
	if err := rig.db.Pool.QueryRow(t.Context(), `select coalesce(array_agg(target_key order by target_key), '{}') from issue_links where kind = 'blocked_by' and issue_key = $1`,
		target[strings.LastIndex(target, "/")+1:]).Scan(&keys); err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(map[string][]string{"blocked_by": append([]string{}, keys...)})
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func zzPublish(t *testing.T, rig *orderRig) {
	t.Helper()
	if err := api.ServerPublishRankOrdersForTest(testserver.DirectServer(core.Deps{Store: rig.db, Events: events.NewBroker()}), t.Context()); err != nil {
		t.Fatalf("publish: %v", err)
	}
}

func zzRead(t *testing.T, rig *orderRig, project string) deliveryrank.ProjectOrder {
	t.Helper()
	tx, err := rig.db.Pool.BeginTx(t.Context(), pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	order, err := deliveryrank.ReadProjectOrder(t.Context(), tx, project)
	if err != nil {
		t.Fatal(err)
	}
	return order
}

func zzCheckEvents(t *testing.T, rig *orderRig, what, project string, from int) int {
	t.Helper()
	got := apitest.RankOrderPublications(t, rig.db, project)
	for i := max(from, 1); i < len(got); i++ {
		if got[i].Payload.RankOrder.Revision <= got[i-1].Payload.RankOrder.Revision {
			t.Errorf("%s: %s event %d has revision %d after %d", what, project, i, got[i].Payload.RankOrder.Revision, got[i-1].Payload.RankOrder.Revision)
		}
		if got[i].Actor.Kind != "system" || got[i].Actor.ID != "dispatch" {
			t.Errorf("%s: %s event %d is signed %+v", what, project, i, got[i].Actor)
		}
	}
	if len(got) == 0 {
		t.Fatalf("%s: %s has no event", what, project)
	}
	if want := zzRead(t, rig, project); want.Unread == nil && !slices.Equal(got[len(got)-1].Payload.RankOrder.Keys, want.Keys) {
		t.Errorf("%s: %s newest event %v, the order is %v", what, project, got[len(got)-1].Payload.RankOrder.Keys, want.Keys)
	}
	return len(got)
}

func TestZZEachSaveBringsItsOrder(t *testing.T) {
	t.Parallel()
	for seed := range zzNumber("ZZ_SEEDS", 20) {
		t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) {
			t.Parallel()
			draw := rand.New(rand.NewPCG(uint64(seed), 77))
			rig := newOrderRig(t, seed%2 == 1)
			zzSeed(t, rig, draw)
			if seed%2 == 1 {
				fmt.Printf("ZZDELIVERED seed %d: %d issues\n", seed, zzDeliver(t, rig, draw))
			}
			storedSQL(`insert into delivery_rank_order_wakes (project_key) select unnest(array['ALFA','BETA','CETA'])`)(t, rig, strings.NewReplacer())
			zzPublish(t, rig)
			counts, orders := map[string]int{}, map[string][]string{}
			for _, project := range zzProjects {
				counts[project] = zzCheckEvents(t, rig, "the seed", project, 0)
				orders[project] = zzRead(t, rig, project).Keys
			}
			type tally struct{ taken, moved, told, same, refused, elsewhere int }
			seen := map[string]*tally{}
			codes := map[string]int{}
			for step := range zzNumber("ZZ_STEPS", 120) {
				kind, method, target, body := zzWrite(draw)
				if kind == zzSameList {
					body = zzBlockersOf(t, rig, target)
				}
				if kind == zzReasonedClose || kind == zzVerifiedClose {
					body = zzCloseBody(t, rig, target, kind)
				}
				response := send(t, rig.handler, method, target, json.RawMessage(body), false)
				name := fmt.Sprintf("seed %d step %d %s: %s %s %s -> %d", seed, step, kind, method, target, body, response.Code)
				if seen[kind] == nil {
					seen[kind] = &tally{}
				}
				row := seen[kind]
				if response.Code >= 500 {
					t.Errorf("%s %s", name, response.Body.String())
				}
				waiting := apitest.CountRows(t, rig.db, `select count(*) from delivery_rank_order_wakes`)
				if response.Code >= 400 {
					var refusal struct{ Code string }
					_ = json.Unmarshal(response.Body.Bytes(), &refusal)
					codes[fmt.Sprintf("%d %s", response.Code, refusal.Code)]++
					row.refused++
					if waiting != 0 {
						t.Errorf("%s: a refused write staged %d rows", name, waiting)
					}
				} else {
					row.taken++
					if waiting != 0 && (kind == zzSameList || kind == "priority") {
						t.Errorf("%s: it changes nothing that an order reads and staged %d rows", name, waiting)
					}
				}
				zzPublish(t, rig)
				for _, project := range zzProjects {
					now := zzCheckEvents(t, rig, name, project, counts[project])
					keys := zzRead(t, rig, project).Keys
					added, moved := now-counts[project], !slices.Equal(keys, orders[project])
					if added > 1 {
						t.Errorf("%s: %s got %d events", name, project, added)
					}
					if moved {
						row.moved++
						if kind != "create" && !strings.Contains(target, project+"-") {
							row.elsewhere++
						}
					}
					row.told += added
					if added == 1 && !moved {
						row.same++
					}
					if added == 1 && len(keys) == 0 && len(orders[project]) == 0 {
						t.Errorf("%s: %s holds no issue in its order, before or after, and got an event", name, project)
					}
					counts[project], orders[project] = now, keys
				}
				if t.Failed() {
					return
				}
			}
			for kind, row := range seen {
				fmt.Printf("ZZTALLY %q taken %d refused %d moved %d events %d of them same keys %d elsewhere %d\n", kind, row.taken, row.refused, row.moved, row.told, row.same, row.elsewhere)
			}
			for code, n := range codes {
				fmt.Printf("ZZCODE %q %d\n", code, n)
			}
		})
	}
}

func TestZZWritersTogether(t *testing.T) {
	t.Parallel()
	for seed := range zzNumber("ZZ_TOGETHER", 6) {
		t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) {
			rig := newOrderRig(t, false)
			zzSeed(t, rig, rand.New(rand.NewPCG(uint64(seed), 78)))
			storedSQL(`insert into delivery_rank_order_wakes (project_key) select unnest(array['ALFA','BETA','CETA'])`)(t, rig, strings.NewReplacer())
			ctx, cancel := context.WithCancel(t.Context())
			var publishers sync.WaitGroup
			for range 2 {
				wake := make(chan struct{}, 1)
				run := api.ServerRunRankOrdersFuncForTest(testserver.DirectServer(core.Deps{Store: rig.db, Events: events.NewBroker()}))
				publishers.Go(func() { run(ctx, wake) })
				publishers.Go(func() {
					for ctx.Err() == nil {
						select {
						case wake <- struct{}{}:
						default:
						}
						time.Sleep(15 * time.Millisecond)
					}
				})
			}
			var lock sync.Mutex
			codes := map[string]int{}
			var writers sync.WaitGroup
			for w := range 8 {
				writers.Go(func() {
					draw := rand.New(rand.NewPCG(uint64(seed), uint64(100+w)))
					for range zzNumber("ZZ_STEPS", 120) / 3 {
						kind, method, target, body := zzWrite(draw)
						if kind == zzSameList {
							body = `{"blocked_by":[]}`
						}
						if kind == zzReasonedClose || kind == zzVerifiedClose {
							body = zzCloseBody(t, rig, target, kind)
						}
						response := send(t, rig.handler, method, target, json.RawMessage(body), false)
						var refusal struct{ Code string }
						_ = json.Unmarshal(response.Body.Bytes(), &refusal)
						lock.Lock()
						codes[fmt.Sprintf("%d %s", response.Code, refusal.Code)]++
						lock.Unlock()
						if response.Code >= 500 && refusal.Code != "WRITE_CONFLICT" && refusal.Code != "PARENT_CONTENDED" {
							t.Errorf("%s %s %s: %d %s", method, target, body, response.Code, response.Body.String())
						}
					}
				})
			}
			writers.Wait()
			for end := time.Now().Add(20 * time.Second); apitest.CountRows(t, rig.db, `select count(*) from delivery_rank_order_wakes`) != 0 && time.Now().Before(end); {
				time.Sleep(50 * time.Millisecond)
			}
			cancel()
			publishers.Wait()
			if left := apitest.CountRows(t, rig.db, `select count(*) from delivery_rank_order_wakes`); left != 0 {
				t.Errorf("%d rows still wait 20 s after the last save", left)
			}
			for _, project := range zzProjects {
				n := zzCheckEvents(t, rig, "writers together", project, 0)
				fmt.Printf("ZZTOGETHER seed %d %s events %d\n", seed, project, n)
			}
			fmt.Printf("ZZCODES together %v\n", codes)
		})
	}
}

// An issue takes its place from one that waits for it through a second issue. Each of the three stands in a project of its own.
func TestZZAPlaceThroughTwoLinksReachesTheThirdProject(t *testing.T) {
	t.Parallel()
	for name, save := range map[string]func(status string) (string, string, string){
		"PATCH": func(status string) (string, string, string) {
			return http.MethodPatch, "/api/v1/issues/ALFA-1", fmt.Sprintf(`{"status":%q}`, status)
		},
		"PUT state": func(status string) (string, string, string) {
			return http.MethodPut, "/api/v2/issues/ALFA-1/state", fmt.Sprintf(`{"state":%q}`, status)
		},
		"PUT state of its parent": func(status string) (string, string, string) {
			if status != "done" {
				return http.MethodPut, "/api/v2/issues/ALFA-1/state", fmt.Sprintf(`{"state":%q}`, status)
			}
			return http.MethodPut, "/api/v2/issues/ALFA-2/state", fmt.Sprintf(`{"state":%q,"include_children":true}`, status)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newOrderRig(t, false)
			for _, row := range [][3]string{{"ALFA", "1", "a"}, {"ALFA", "2", "z"}, {"BETA", "1", "w"}, {"CETA", "1", "x"}, {"CETA", "2", "m"}} {
				storedSQL(fmt.Sprintf(`insert into projects (key, name, default_assignee, next_number) values ('%s', '%s', 'alice', 9) on conflict do nothing`, row[0], row[0]))(t, rig, strings.NewReplacer())
				storedSQL(fmt.Sprintf(`insert into issues (key, project_key, number, title, created_by, rank, status) values ('%s-%s', '%s', %s, 'Issue', '{"kind":"user","id":"alice"}', '%s', 'todo')`, row[0], row[1], row[0], row[1], row[2]))(t, rig, strings.NewReplacer())
			}
			for target, body := range map[string]string{"BETA-1": `{"needs_add":["CETA-1"]}`, "ALFA-1": `{"needs_add":["BETA-1"],"parent":"ALFA-2"}`} {
				if got := send(t, rig.handler, http.MethodPatch, "/api/v1/issues/"+target, json.RawMessage(body), false); got.Code != http.StatusOK {
					t.Fatalf("link %s %s: %d %s", target, body, got.Code, got.Body.String())
				}
			}
			zzPublish(t, rig)
			before := zzRead(t, rig, "CETA").Keys
			from := zzCheckEvents(t, rig, "both links", "CETA", 0)
			for _, status := range []string{"done", "in_progress"} {
				method, target, body := save(status)
				if got := send(t, rig.handler, method, target, json.RawMessage(body), false); got.Code != http.StatusOK {
					t.Fatalf("%s %s %s: %d %s", method, target, body, got.Code, got.Body.String())
				}
				zzPublish(t, rig)
				keys := zzRead(t, rig, "CETA").Keys
				fmt.Printf("ZZCHAIN %s, %s %s %s moved the order of CETA from %v to %v\n", name, method, target, body, before, keys)
				if slices.Equal(keys, before) {
					t.Fatalf("%s %s left the order of CETA at %v: this scene proves nothing", target, body, keys)
				}
				from = zzCheckEvents(t, rig, target+" to "+status, "CETA", from)
				before = keys
			}
		})
	}
}
