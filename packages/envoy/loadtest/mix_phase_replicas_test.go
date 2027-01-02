package main

import (
	"context"
	"io"
	"log"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func planPhaseAsTheRunDoes(t *testing.T, database *store.Store, doc mixDocument, rec copyRecord, copies int) *mixSetup {
	t.Helper()
	ctx := context.Background()
	doc.Routes = slices.Clone(doc.Routes)
	for i := range doc.Routes {
		route := &doc.Routes[i]
		if route.CallerKinds[accesslog.KindSession] > 0 && len(route.Peers.Credentials) == 0 {
			route.Peers.Credentials = map[string]mixCount{accesslog.KindSharedToken: {Requests: route.CallerKinds[accesslog.KindSession]}}
		}
	}
	first, err := planMixSetup(mixReplayOptions{rate: 1, sessions: 1, hour: mixHourDay, rngSeed: 7, phaseCopies: copies}, doc, "", rec, "", mixPools{})
	if err != nil {
		t.Fatal(err)
	}
	first.credentials = mixCredentials{accesslog.KindSharedToken: nil}
	st := &step{cfg: runConfig{mixReplay: first}, lg: log.New(io.Discard, "", 0)}
	st.cfg.ep.pg = isolatedTestDatabaseURL(t, ctx, database)
	if err := st.prepareMix(ctx); err != nil {
		t.Fatal(err)
	}
	return st.mix.setup
}

// TestThePhasesCopiesWriteTheReplicasOfOneItem: on a copy of the seed at multiple 10, whose items
// none of the day's recorded IDs name, the copies of one arrival of the phase write the replicas
// of one item: at 10 copies, copy k names replica k of the item whose replica 0 copy 1 names; at 1
// copy, every write names an item of replica 0. A plan and a step name their issue's replica, a
// claim its issue, an approval request the replica of its document, and an Inbox dismissal, whose
// body names its thread, the replica of its thread. A refused plan, drawn for the day's share of
// refusals, is one item's replica too.
func TestThePhasesCopiesWriteTheReplicasOfOneItem(t *testing.T) {
	t.Parallel()
	database, _, start, end := seedTestDatabase(t)
	ctx := context.Background()
	rec, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{Multiple: 10, PrivateProjects: []string{}, SkipMigrate: true,
		RecoveryPoint: start, WriteTargetsFrom: time.Unix(0, 0).UTC(), WriteTargetsTo: end.Add(time.Second)})
	if err != nil {
		t.Fatal(err)
	}
	const approvals, dismissals = "/api/v1/artifacts/{id}/approval-requests", "/api/v1/me/inbox/dismiss"
	issues := spreadOf("key", []string{"INFRA-101", "INFRA-202"})
	ids := spreadOf("id", []string{"5b1f6c1e-2a3d-4e5f-8a9b-0c1d2e3f4a5b"})
	write := func(mount string, keys ...mixKeySpread) mixRoute {
		method, pattern, _ := strings.Cut(mount, " ")
		r := readRoute(method, pattern, 2*mixRefuseAbove, keys...)
		r.Kind = kindWrite
		return r
	}
	plans := write("PUT /api/v1/issues/{key}/plans/{id}", issues, ids)
	plans.Statuses = map[string]float64{"2xx": 1, "4xx": 1}
	dismiss := write("POST " + dismissals)
	dismiss.CallerKinds = map[string]float64{mixPersonKind: dismiss.RequestsPerDay}
	doc := mixDocument{Schema: mixSchema, FamiliesVersion: familiesVersion, Routes: []mixRoute{
		plans, write("PUT /api/v1/issues/{key}/steps/{id}", issues, ids),
		write("POST /api/v1/issues/{key}/claim", issues), write("POST "+approvals, ids), dismiss}}
	spans := rec.projectSpans()
	sourceOf := func(key string) (string, int) {
		project, number, err := splitIssueKey(key)
		if err != nil || spans[project] == 0 {
			t.Fatalf("%q names no issue of the copy's projects %v", key, spans)
		}
		replica := (number - 1) / spans[project]
		return project + "-" + strconv.Itoa(number-replica*spans[project]), replica
	}
	for _, copies := range []int{1, 10} {
		s := planPhaseAsTheRunDoes(t, database, doc, *rec, copies)
		d := newMixDrawer(s, s.sessionIDs(), 1, func() int64 { return 1 })
		checked := map[string][]int{}
		check := func(name string, k int) {
			if checked[name] == nil {
				checked[name] = make([]int, copies)
			}
			checked[name][k]++
		}
		for seed := uint64(1); seed <= 60; seed++ {
			var item, document, thread string
			reqs, held := d.drawCopies(seed)
			if len(reqs) != copies || len(held) != copies {
				t.Fatalf("at %d copies, arrival %d drew %d copies (%d held flags)", copies, seed, len(reqs), len(held))
			}
			if !held[0] {
				continue
			}
			for k, req := range reqs {
				if !held[k] {
					t.Fatalf("at %d copies, copy %d of arrival %d (%s) holds no item, though copy 1 does", copies, k+1, seed, req.entry.Name)
				}
				if req.entry.Route == dismissals {
					threads, _ := req.body.(map[string]any)["threads"].([]string)
					if len(threads) != 1 {
						t.Fatalf("at %d copies, copy %d of arrival %d dismisses %v, want one thread", copies, k+1, seed, req.body)
					}
					named := strings.TrimPrefix(threads[0], "reply:")
					if k == 0 {
						thread = named
						var twins int
						if err := database.Pool.QueryRow(ctx, `select count(*) from user_threads where thread_id = $1::uuid`, copyReplicaID(thread, 1)).Scan(&twins); err != nil || twins == 0 {
							t.Fatalf("at %d copies, copy 1 of arrival %d dismisses the thread %s, which is no thread of replica 0 (%d rows of its replica 1, %v)", copies, seed, thread, twins, err)
						}
					} else if want := copyReplicaID(thread, k); named != want {
						t.Fatalf("at %d copies, copy %d of arrival %d dismisses the thread %s, want replica %d of copy 1's %s, %s", copies, k+1, seed, named, k, thread, want)
					}
					check(req.entry.Name, k)
					continue
				}
				key := strings.Split(req.path, "/")[4]
				if req.entry.Route == approvals {
					if k == 0 {
						document = key
					} else if want := copyReplicaID(document, k); key != want {
						t.Fatalf("at %d copies, copy %d of arrival %d names the document %s, want replica %d of copy 1's %s, %s", copies, k+1, seed, key, k, document, want)
					}
					if err := database.Pool.QueryRow(ctx, `select issue_key from artifacts where id = $1::uuid`, key).Scan(&key); err != nil {
						t.Fatalf("the document %s of %s: %v", key, req.path, err)
					}
				}
				source, replica := sourceOf(key)
				if k == 0 {
					item = source
				}
				if replica != k || source != item {
					t.Fatalf("at %d copies, copy %d of arrival %d (%s %v) names %s, replica %d of %s, want replica %d of %s", copies, k+1, seed, req.entry.Name, req.body, req.path, replica, source, k, item)
				}
				check(req.entry.Name, k)
				if body, _ := req.body.(map[string]any); req.entry.Route == plans.Route && body["generation"] == 0 {
					check("a refused plan", k)
				}
			}
		}
		names := []string{"a refused plan"}
		for _, e := range s.entries {
			names = append(names, e.Name)
		}
		for _, name := range names {
			for k := range copies {
				if checked[name] == nil || checked[name][k] == 0 {
					t.Errorf("at %d copies, no arrival's copy %d wrote %s", copies, k+1, name)
				}
			}
		}
		t.Logf("at %d copies each copy wrote %v", copies, checked)
	}
}
