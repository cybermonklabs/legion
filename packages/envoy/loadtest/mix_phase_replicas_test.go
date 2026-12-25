package main

import (
	"context"
	"io"
	"log"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func planPhaseAsTheRunDoes(t *testing.T, database *store.Store, doc mixDocument, rec copyRecord, copies int) *mixSetup {
	t.Helper()
	ctx := context.Background()
	first, err := planMixSetup(mixReplayOptions{rate: 1, sessions: 1, hour: mixHourDay, rngSeed: 7, phaseCopies: copies}, doc, "", rec, "", mixPools{})
	if err != nil {
		t.Fatal(err)
	}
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
// claim its issue, and an approval request the replica of its document.
func TestThePhasesCopiesWriteTheReplicasOfOneItem(t *testing.T) {
	t.Parallel()
	database, _, start, end := seedTestDatabase(t)
	ctx := context.Background()
	rec, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{Multiple: 10, PrivateProjects: []string{}, SkipMigrate: true,
		RecoveryPoint: start, WriteTargetsFrom: time.Unix(0, 0).UTC(), WriteTargetsTo: end.Add(time.Second)})
	if err != nil {
		t.Fatal(err)
	}
	const approvals = "/api/v1/artifacts/{id}/approval-requests"
	issues := spreadOf("key", []string{"INFRA-101", "INFRA-202"})
	ids := spreadOf("id", []string{"5b1f6c1e-2a3d-4e5f-8a9b-0c1d2e3f4a5b"})
	write := func(mount string, keys ...mixKeySpread) mixRoute {
		method, pattern, _ := strings.Cut(mount, " ")
		r := readRoute(method, pattern, 2*mixRefuseAbove, keys...)
		r.Kind = kindWrite
		return r
	}
	doc := mixDocument{Schema: mixSchema, FamiliesVersion: familiesVersion, Routes: []mixRoute{
		write("PUT /api/v1/issues/{key}/plans/{id}", issues, ids), write("PUT /api/v1/issues/{key}/steps/{id}", issues, ids),
		write("POST /api/v1/issues/{key}/claim", issues), write("POST "+approvals, ids)}}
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
		checked := map[string]int{}
		for seed := uint64(1); seed <= 60; seed++ {
			var item, document string
			for k, req := range d.drawCopies(seed) {
				if req.idle {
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
					t.Fatalf("at %d copies, copy %d of arrival %d (%s) names %s, replica %d of %s, want replica %d of %s", copies, k+1, seed, req.entry.Name, req.path, replica, source, k, item)
				}
				checked[req.entry.Name]++
			}
		}
		for _, e := range s.entries {
			if checked[e.Name] == 0 {
				t.Errorf("at %d copies, no arrival wrote %s", copies, e.Name)
			}
		}
		t.Logf("at %d copies the copies wrote %v", copies, checked)
	}
}
