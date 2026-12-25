package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math/rand/v2"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var issueKeyIn = regexp.MustCompile(`\b(FIXT2?)-([0-9]+)\b`)

func TestThePhaseSendsEachWriteToEachReplicaWithItsOwnMarker(t *testing.T) {
	t.Parallel()
	window := mixTestSetup(t, mixReplayOptions{})
	copies := window.copy.Multiple
	if copies < 2 {
		t.Fatalf("the fixture copy is at multiple %d; the test needs at least 2 replicas", copies)
	}
	s := mixTestSetup(t, mixReplayOptions{phaseCopies: copies})
	if s.drawnPerSecond() >= window.drawnPerSecond() || s.drawnPerSecond() <= 0 {
		t.Errorf("the phase draws %g requests a second and a window %g: the phase draws the writes alone", s.drawnPerSecond(), window.drawnPerSecond())
	}
	spans := s.copy.projectSpans()
	var marker int64
	d := newMixDrawer(s, []string{"session-1"}, 9, func() int64 { marker++; return marker })
	keyed, markers := 0, map[int64]bool{}
	for seed := uint64(1); seed <= 400; seed++ {
		reqs := d.drawCopies(seed)
		if len(reqs) != copies {
			t.Fatalf("an arrival of the phase drew %d requests, want %d copies", len(reqs), copies)
		}
		var sources []string
		for k, req := range reqs {
			if req.entry.Kind != kindWrite {
				t.Fatalf("the phase drew the read %s", req.entry.Name)
			}
			if req.entry != reqs[0].entry {
				t.Fatalf("an arrival's copies are %s and %s, not one write", reqs[0].entry.Name, req.entry.Name)
			}
			if req.marker != 0 {
				if markers[req.marker] {
					t.Fatalf("two copies share the marker %d", req.marker)
				}
				markers[req.marker] = true
			}
			text := req.path + fmt.Sprint(req.body)
			match := issueKeyIn.FindStringSubmatch(text)
			if match == nil {
				continue
			}
			n, _ := strconv.Atoi(match[2])
			span := spans[match[1]]
			if replica := (n - 1) / span; replica != k {
				t.Errorf("copy %d of %s names %s, of replica %d", k, req.entry.Name, match[0], replica)
			}
			sources = append(sources, match[1]+"-"+strconv.Itoa(n-k*span))
		}
		if len(sources) == copies {
			keyed++
			if strings.Join(sources, ",") != strings.Repeat(sources[0]+",", copies-1)+sources[0] {
				t.Errorf("an arrival's copies name the source issues %v, not one", sources)
			}
		}
	}
	if keyed == 0 {
		t.Fatal("no arrival of the phase named an issue in every copy: the test checked no replica")
	}
	if len(markers) == 0 {
		t.Fatal("no copy of the phase carried a marker")
	}
	if s.pin != 0 {
		t.Errorf("the replica pin is left at %d after the phase's draws", s.pin)
	}
}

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

func TestMixPlanCountsPhaseCopiesAndTheirReplicaTargets(t *testing.T) {
	t.Parallel()
	doc, _, err := readMixFile(mixFixtureFile)
	if err != nil {
		t.Fatal(err)
	}
	rec, _, err := readCopyRecordPath(copyFixtureFile)
	if err != nil {
		t.Fatal(err)
	}
	doc.Sessions.Day = mixSessionStat{Peak: 21, AnswersPollsPerSecond: 1}
	doc.Sockets = []mixSocket{{Route: "/ws/live", MeanConcurrent: 2}, {Route: mixDocSocketRoute, MeanConcurrent: 1}}
	var routes []mixRoute
	for _, route := range doc.Routes {
		switch route.Method + " " + route.Route {
		case "GET /api/v1/issues/{key}", "POST /api/v1/issues/{key}/comments", "POST /api/v1/issues",
			"GET /api/v1/agents/{session_id}/answers", "GET /ws/live", "GET /ws/doc/{room}":
			route.RequestsPerDay = 86400
			route.CallerKinds = map[string]float64{"shared-token": 86400}
			if route.Route == "/api/v1/issues/{key}" || route.Route == "/api/v1/issues/{key}/comments" {
				route.Keys = []mixKeySpread{{Hole: "key", Top: []mixKeyWeight{{Key: "FIXT-1", Weight: 1}}, Distinct: 1}}
			}
			routes = append(routes, route)
		}
	}
	doc.Routes = routes
	const duration = time.Minute
	const comments = "POST /api/v1/issues/{key}/comments"
	const creates = "POST /api/v1/issues"
	const read = "GET /api/v1/issues/{key}"
	const poll = "GET /api/v1/agents/{session_id}/answers"
	const live = "GET /ws/live"
	r := rand.New(rand.NewPCG(7, requestStream))
	arrivals := 0
	for elapsed := time.Duration(0); ; {
		elapsed += time.Duration(r.ExpFloat64() / 2 * float64(time.Second))
		if elapsed >= duration {
			break
		}
		arrivals++
		_ = r.Uint64()
	}
	plans := map[int]mixPlanCounts{}
	for _, copies := range []int{0, 1, 2} {
		t.Run(fmt.Sprint(copies), func(t *testing.T) {
			s, err := planMixSetup(mixReplayOptions{rate: 1, sessions: 1, hour: mixHourDay, rngSeed: 7, phaseCopies: copies},
				doc, "", rec, "", dryMixPools(16))
			if err != nil {
				t.Fatal(err)
			}
			encoded, err := json.Marshal(planMix(s, duration, requestStream))
			if err != nil {
				t.Fatal(err)
			}
			var p mixPlanCounts
			if err := json.Unmarshal(encoded, &p); err != nil {
				t.Fatal(err)
			}
			plans[copies] = p
			wantEntries := 4
			if copies == 0 {
				wantEntries++
			}
			if len(p.Entries) != wantEntries {
				t.Fatalf("plan has %d entries, want %d request routes", len(p.Entries), wantEntries)
			}
			var offered, polls int
			for _, entry := range p.Entries {
				wantRate := 1.0
				if copies > 0 {
					wantRate = 0
					if entry.Name == comments || entry.Name == creates {
						wantRate = float64(copies)
					} else if entry.Offered != 0 {
						t.Errorf("phase offers %d requests to %s", entry.Offered, entry.Name)
					}
				}
				if entry.PerSecond != wantRate {
					t.Errorf("%s rate = %g, want %g", entry.Name, entry.PerSecond, wantRate)
				}
				if entry.Name == poll {
					polls += entry.Offered
				} else {
					offered += entry.Offered
				}
			}
			if p.Offered != offered || p.Polls != polls {
				t.Errorf("totals = %d offered, %d polls; entries count %d, %d", p.Offered, p.Polls, offered, polls)
			}
			shared := p.Offered + p.Polls
			if copies == 0 {
				shared -= planEntry(t, p, live).Offered
			}
			if p.Presented["shared-token"] != shared {
				t.Errorf("presented = %v, want %d shared-token requests", p.Presented, shared)
			}
			if copies == 0 {
				if p.Sessions != 21 || p.PollsPerSecond != 1 || p.LiveSockets != 2 || p.DocSockets != 1 || p.Messages != 2 {
					t.Errorf("window populations = %d sessions, %g polls/s, %d live, %d docs, %d messages",
						p.Sessions, p.PollsPerSecond, p.LiveSockets, p.DocSockets, p.Messages)
				}
				if p.Polls == 0 || planEntry(t, p, read).Offered == 0 || planEntry(t, p, live).Offered == 0 {
					t.Errorf("window offered no polls, issue reads or live opens: %+v", p.Entries)
				}
				if len(p.Targets) != 1 {
					t.Errorf("window targets = %v, want only body-selected projects", p.Targets)
				}
				if again, err := json.Marshal(planMix(s, duration, requestStream)); err != nil || string(again) != string(encoded) {
					t.Errorf("window plan changed for the same seed: %s, %v", again, err)
				}
				return
			}
			if p.Offered != copies*arrivals {
				t.Errorf("phase offers %d writes, want %d copies of %d write arrivals", p.Offered, copies, arrivals)
			}
			if p.Sessions != 0 || p.PollsPerSecond != 0 || p.Polls != 0 || p.LiveSockets != 0 || p.DocSockets != 0 || p.Messages != 0 ||
				p.PollsPerSessionMin != 0 || p.PollsPerSessionMax != 0 {
				t.Errorf("phase populations = %d sessions, %g polls/s, %d polls, %d live, %d docs, %d messages",
					p.Sessions, p.PollsPerSecond, p.Polls, p.LiveSockets, p.DocSockets, p.Messages)
			}
			commentCount := planEntry(t, p, comments).Offered
			if commentCount == 0 {
				t.Fatal("phase offered no comments")
			}
			wantTargets := map[string]int{"/api/v1/issues/FIXT-1/comments": commentCount / copies}
			if copies == 2 {
				wantTargets["/api/v1/issues/FIXT-401/comments"] = commentCount / copies
			}
			if !reflect.DeepEqual(p.Targets[comments], wantTargets) {
				t.Errorf("comment targets = %v, want %v", p.Targets[comments], wantTargets)
			}
			projectCounts := p.Targets[creates]
			if projectCounts["FIXT"]+projectCounts["FIXT2"] != planEntry(t, p, creates).Offered || len(projectCounts) != 2 {
				t.Errorf("create targets = %v, want all creates distributed over FIXT and FIXT2", projectCounts)
			}
			for _, hole := range p.Holes {
				wantDraws := 0
				if hole.Entry == comments {
					wantDraws = commentCount
				}
				if hole.Draws != wantDraws {
					t.Errorf("%s %s draws = %d, want %d", hole.Entry, hole.Hole, hole.Draws, wantDraws)
				}
			}
		})
	}
	for _, name := range []string{comments, creates} {
		if one, two := planEntry(t, plans[1], name), planEntry(t, plans[2], name); two.Offered != 2*one.Offered {
			t.Errorf("%s phase copies: %d at 1, %d at 2; want exact doubling", name, one.Offered, two.Offered)
		}
	}
	for project, one := range plans[1].Targets[creates] {
		if two := plans[2].Targets[creates][project]; two != 2*one {
			t.Errorf("%s creates: %d at 1, %d at 2; want exact doubling", project, one, two)
		}
	}
}
