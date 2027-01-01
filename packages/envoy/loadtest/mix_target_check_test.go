package main

import (
	"context"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
)

const createCommentMount = "POST /api/v1/issues/{key}/comments"

func noMoreRows(*mixTargetPool) (int, error) { return 0, nil }

func onBrokerToken(mount string) mixRoute {
	route := targetRoute(mount, accesslog.KindSession, landing)
	route.Peers.Credentials = map[string]mixCount{accesslog.KindBrokerToken: {Requests: 1000}}
	return route
}

func targetCheckSetup(t *testing.T, routes ...mixRoute) *mixSetup {
	t.Helper()
	rec := copyRecord{Multiple: 1, ProjectSpans: []copyProjectSpan{{Project: "ED", Issues: 3}},
		Census: copyCensus{Sizes: copySizes{Copy: copySizeDistributions{IssueBytes: copyDistribution{P50: 100, Max: 1000}}}}}
	s, err := planMixSetup(mixReplayOptions{rate: 1, sessions: 1, hour: mixHourDay, rngSeed: 7}, mixDocument{Schema: mixSchema, Routes: routes}, "", rec, "", dryMixPools(16))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// TestEachCallerOfATargetRouteFindsAnItem: on a copy that holds an item of each target route, each kind of caller
// may write one. The list names the callers that find none there. Those two routes write a person's own Inbox,
// and production's day sends them as a person alone.
func TestEachCallerOfATargetRouteFindsAnItem(t *testing.T) {
	t.Parallel()
	c := writeDaemonCopy(t)
	writeResultCopy(t, c)
	mounts := sortedKeys(mixTargetSpecs)
	var routes []mixRoute
	for _, mount := range mounts {
		routes = append(routes, targetRoute(mount, accesslog.KindSession, landing))
	}
	s := targetCheckSetup(t, routes...)
	pools, err := loadMixPools(context.Background(), c.url, s)
	if err != nil {
		t.Fatal(err)
	}
	pools.personalOwner = "alice"
	s.pools = pools
	findsNone := map[string]bool{}
	for _, mount := range []string{"POST /api/v1/me/inbox/dismiss", "PUT /api/v1/me/threads/{id}/read"} {
		findsNone[mount+" by session shared-token"] = true
		findsNone[mount+" by session broker-token"] = true
	}
	var none []string
	for _, mount := range mounts {
		pool := s.pools.targets[mount]
		if pool == nil {
			t.Errorf("the copy holds no item of %s", mount)
			continue
		}
		for _, by := range [][2]string{{accesslog.KindSession, accesslog.KindSharedToken}, {accesslog.KindSession, accesslog.KindBrokerToken},
			{accesslog.KindToken, accesslog.KindToken}, {mixPersonKind, ""}} {
			spec, person := s.callerSpec(mixTargetSpecs[mount], by[0], by[1])
			if _, usable := pool.heldFor(spec, person); usable == 0 {
				none = append(none, strings.TrimSpace(mount+" by "+by[0]+" "+by[1]))
			}
		}
	}
	for _, name := range none {
		if !findsNone[name] {
			t.Errorf("%s finds no item", name)
		}
	}
	for _, name := range sortedKeys(findsNone) {
		if !slices.Contains(none, name) {
			t.Errorf("%s finds an item, and the list says that it finds none", name)
		}
	}
}

// TestTheTargetCheckEndsARunWhoseWritesFindNoItem: a pool that a caller may not write, and one of too few items
// that serve one request each, are refused with the route, the caller and the counts. Items that the load's own
// writes make count, and an entry with enough is not named.
func TestTheTargetCheckEndsARunWhoseWritesFindNoItem(t *testing.T) {
	t.Parallel()
	const window = 10 * time.Hour
	for _, tc := range []struct {
		name, without string
		mounts        []string
		short         string
	}{
		{"enough comments of sessions", "", []string{editCommentMount}, ""},
		{"no comment of a session", accesslog.KindSession, []string{editCommentMount}, editCommentMount + " by session under broker-token"},
		{"the load writes such comments itself", accesslog.KindSession, []string{createCommentMount, editCommentMount}, ""},
		{"two results, each retracted once", "", []string{retractResultMount}, "this caller may write 2 of them, each for one request"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := writeTargetCopy(t)
			if tc.without != "" {
				c.exec(t, `update comments set deleted_at = now() where author->>'kind' = $1`, tc.without)
			}
			var routes []mixRoute
			for _, mount := range tc.mounts {
				routes = append(routes, onBrokerToken(mount))
			}
			check, err := checkMixTargets(context.Background(), c.url, targetCheckSetup(t, routes...), time.Hour, window)
			if err != nil {
				t.Fatal(err)
			}
			for _, n := range check.Needs {
				if n.Planned < 100 {
					t.Fatalf("the plan of 11 hours sends %d requests of %s", n.Planned, n.Entry)
				}
			}
			switch err := check.refusal(); {
			case tc.short == "" && err != nil:
				t.Errorf("the check refused a load that finds its items: %v", err)
			case tc.short != "" && (err == nil || !strings.Contains(err.Error(), tc.short)):
				t.Errorf("the check said %v, want a refusal that names %q", err, tc.short)
			}
		})
	}
}

// TestTheTargetCheckDrawsAsTheRunDoes: the check's unserved requests are those for which the run's own drawer
// holds no item, request by request.
func TestTheTargetCheckDrawsAsTheRunDoes(t *testing.T) {
	t.Parallel()
	c := writeTargetCopy(t)
	mr, _ := c.drawerFor(t, onBrokerToken(retractResultMount))
	needs, err := mr.setup.targetNeeds(context.Background(), 0, 10*time.Hour, noMoreRows)
	if err != nil || len(needs) != 1 {
		t.Fatalf("one route has the needs %+v (%v)", needs, err)
	}
	_, d := c.drawerFor(t, onBrokerToken(retractResultMount))
	held := 0
	r := rand.New(rand.NewPCG(3, 9))
	for range needs[0].Planned {
		if _, ok := d.draw(r); ok {
			held++
		}
	}
	if served := needs[0].Planned - needs[0].Unserved; served != held || held != needs[0].Usable {
		t.Errorf("the check serves %d of %d requests and calls %d items usable; the run's drawer held %d", served, needs[0].Planned, needs[0].Usable, held)
	}
	for _, e := range mr.setup.entries {
		e.closes = true
	}
	if needs, err = mr.setup.targetNeeds(context.Background(), 0, 10*time.Hour, noMoreRows); err != nil || len(needs) != 0 {
		t.Errorf("the check counts closes, whose issues the run itself chooses later: %+v (%v)", needs, err)
	}
}

// TestTheTargetCheckRecordsNoItemInTheCopy: a step run that the check only counts is no row of the copy, so the run
// that follows must find no record of its family there.
func TestTheTargetCheckRecordsNoItemInTheCopy(t *testing.T) {
	t.Parallel()
	c := writeTargetCopy(t)
	writeWorkflowCopy(t, c)
	s := targetCheckSetup(t, targetRoute("PUT /api/v1/issues/{key}/steps/{id}", accesslog.KindSession, landing))
	check, err := checkMixTargets(context.Background(), c.url, s, 0, 10*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if len(check.Needs) != 1 || check.Needs[0].Planned == check.Needs[0].Unserved {
		t.Fatalf("the check served no step run: %+v", check.Needs)
	}
	if kept := c.value(t, `select count(*)::text from loadtest_copy_progress where step = 'mix-target-family'`); kept != "0" {
		t.Errorf("the check left %s families of step runs in the copy, want none", kept)
	}
}

func TestTheTargetCheckAsksForTheCopysAddress(t *testing.T) {
	t.Parallel()
	var out strings.Builder
	if err := mixTargetsCommand([]string{"-mix", "mix.json", "-copy", "copy.json"}, &out); err == nil || !strings.Contains(err.Error(), "-pg-file is required") {
		t.Errorf("mix-targets without the copy's address said %v", err)
	}
}
