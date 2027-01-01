package main

import (
	"context"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
)

const personsClaims = `select count(*)::text from issues where claimed_by->>'kind' in ('user', 'person')`

const claimCopyIssues = 15

func copyWithoutPersonClaims(t *testing.T) targetCopy {
	t.Helper()
	c := writeTargetCopy(t)
	for i := range claimCopyIssues - 3 {
		editTestOK(t, c.handler, http.MethodPost, "/api/v1/issues", "alice", map[string]any{"project": "ED", "title": fmt.Sprintf("Shape %d of the lane", i+1), "spec": "# Spec\n\nText.\n", "force": true})
	}
	c.exec(t, `update issues set claimed_by = null, claimed_at = null`)
	claimAsSession(t, c)
	return c
}

func claimAsSession(t *testing.T, c targetCopy) {
	t.Helper()
	c.exec(t, `update issues set claimed_at = now(), claimed_by = jsonb_build_object('kind', 'session', 'id', 'ses-writer') where key = 'ED-1'`)
}

func claimCopyRecord() copyRecord {
	return copyRecord{Multiple: 1, ProjectSpans: []copyProjectSpan{{Project: "ED", Issues: claimCopyIssues}},
		Census: copyCensus{Sizes: copySizes{Copy: copySizeDistributions{IssueBytes: copyDistribution{P50: 100, Max: 1000}}}}}
}

func claimSetup(t *testing.T, routes ...mixRoute) *mixSetup {
	t.Helper()
	s, err := planMixSetup(mixReplayOptions{rate: 1, sessions: 1, hour: mixHourDay, rngSeed: 7}, mixDocument{Schema: mixSchema, Routes: routes}, "", claimCopyRecord(), "", dryMixPools(16))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestTheTargetCheckCountsTheClaimsThatTheRunMakesAsAPerson(t *testing.T) {
	t.Parallel()
	refusedRelease := targetRoute(releaseMount, accesslog.KindSession, refused)
	for _, tc := range []struct {
		name  string
		copy  func(*testing.T) targetCopy
		route mixRoute
		made  bool
	}{
		{"no claim by a person and refused releases", copyWithoutPersonClaims, refusedRelease, true},
		{"a person's claim in the copy", func(t *testing.T) targetCopy {
			c := writeTargetCopy(t)
			claimAsSession(t, c)
			return c
		}, refusedRelease, false},
		{"no refused release", copyWithoutPersonClaims, targetRoute(claimMount, accesslog.KindSession, landing), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := tc.copy(t)
			before := c.value(t, personsClaims)
			check, err := checkMixTargets(context.Background(), c.url, claimSetup(t, tc.route), 0, 10*time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			if err := check.refusal(); err != nil {
				t.Errorf("the check refused a load whose refused releases the run prepares: %v", err)
			}
			if made := check.PersonClaims != nil; made != tc.made {
				t.Errorf("the check says that the run claims issues as a person: %t (%+v), want %t", made, check.PersonClaims, tc.made)
			}
			if after := c.value(t, personsClaims); after != before {
				t.Errorf("the check left %s claims by a person in the copy, want the %s before it", after, before)
			}
		})
	}
}

func TestTheRunClaimsIssuesAsAPersonForTheDaysRefusedReleases(t *testing.T) {
	t.Parallel()
	c := copyWithoutPersonClaims(t)
	release, claim := targetRoute(releaseMount, accesslog.KindSession, refused), targetRoute(claimMount, accesslog.KindSession, landing)
	st := newMixStep(runConfig{mixReplay: claimSetup(t, release, claim)}, newLogger("test", io.Discard), 7159)
	st.cfg.ep.pg = c.url
	if err := st.preparePersonClaims(context.Background(), newAPI(c.server.URL, mixAgentToken, 1)); err != nil {
		t.Fatal(err)
	}
	made := st.cfg.mixReplay.pools.personClaims
	if made == nil || made.Issues != mixPersonClaimSources || made.Projects != 1 {
		t.Fatalf("the run recorded the claims %+v, want %d issues of 1 project", made, mixPersonClaimSources)
	}
	if held := c.value(t, personsClaims); held != fmt.Sprint(mixPersonClaimSources) {
		t.Fatalf("the copy holds %s claims by a person, want %d", held, mixPersonClaimSources)
	}
	mr, _ := c.drawerOn(t, mixDocument{Schema: mixSchema, Routes: []mixRoute{release, claim}}, claimCopyRecord())
	r := rand.New(rand.NewPCG(5, 7))
	releasing, claiming := oneRoute(t, mr, releaseMount), oneRoute(t, mr, claimMount)
	for i := range 2 * mixPersonClaimSources {
		req, ok := releasing.draw(r)
		if !ok {
			t.Fatalf("refused release %d found no issue that a person holds", i+1)
		}
		if status := c.send(t, mr, req); status != http.StatusConflict {
			t.Fatalf("release %d, %s, was answered %d, want %d", i+1, req.path, status, http.StatusConflict)
		}
	}
	drawn := 0
	for {
		req, ok := claiming.draw(r)
		if !ok {
			break
		}
		drawn++
		key := pathID("/api/v1/issues/{key}/claim", req.path)
		if holder := c.value(t, `select coalesce(claimed_by->>'kind', '') from issues where key = $1`, key); holder == "user" || holder == "person" {
			t.Fatalf("a claim was drawn for %s, which a %s holds", key, holder)
		}
	}
	if want := claimCopyIssues - mixPersonClaimSources; drawn != want {
		t.Errorf("%d issues were left for the day's own claims, want %d", drawn, want)
	}
	if held := c.value(t, personsClaims); held != fmt.Sprint(mixPersonClaimSources) {
		t.Errorf("after the refused releases %s claims by a person stand, want %d", held, mixPersonClaimSources)
	}
}
