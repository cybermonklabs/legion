//go:build testhooks

package api

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

const xidProject = "XID"

const (
	xidAnchoredComments = 12
	xidAnchoredAsks     = 8
)

const xidFixtureSettlesNothing = 24 * time.Hour

func xidFixtureKey(spec string, seeding testServerOptions) string {
	sum := sha256.Sum256([]byte(spec))
	return fmt.Sprintf("api xid fixture: spec %x, settle %s, parent status projects %q", sum[:8], seeding.settle, seeding.parentStatusRuleProjects)
}

type xidSeed struct {
	issueKey, specID string
	comments, asks   []string
	spare            []string
}

var xidSeeds = struct {
	sync.Mutex
	byKey map[string]xidSeed
}{byKey: map[string]xidSeed{}}

func xidSeedOf(t *testing.T, key string) xidSeed {
	t.Helper()
	xidSeeds.Lock()
	defer xidSeeds.Unlock()
	seed, seeded := xidSeeds.byKey[key]
	if !seeded {
		t.Fatalf("XID RIG PROBLEM (not a finding about the code): template %q was cloned, but no seed of this test binary wrote it", key)
	}
	return seed
}

func seedXidTemplate(t *testing.T, key string, database *store.Store, seeding testServerOptions, spec string, quotes []string) {
	t.Helper()
	started := time.Now()
	seeding.store = database
	handler, deps, _, stop := newStoppableTestServer(t, seeding)
	defer stop()
	issue := createInteractionIssue(t, handler, xidProject, "Large spec under review", spec)
	seed := xidSeed{issueKey: issue.Key, specID: issue.PrimaryArtifactID}

	anchors := xidAnchoredComments + xidAnchoredAsks
	step := len(quotes) / (anchors + 4)
	anchored := map[int]bool{}
	for i := range anchors {
		index := i * step
		anchored[index] = true
		quote := quotes[index]
		if i < xidAnchoredComments {
			created := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+seed.issueKey+"/comments", map[string]any{
				"body":   fmt.Sprintf("Seed comment %d: does %q still hold after the migration?", i, quote),
				"anchor": map[string]any{"artifact": "spec", "quote": quote}, "actor": sessionActor(),
			})
			if created.Code != http.StatusCreated {
				t.Fatalf("seed anchored comment %d: status=%d body=%s", i, created.Code, created.Body.String())
			}
			seed.comments = append(seed.comments, decodeBody[model.Comment](t, created).ID)
			continue
		}
		created := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+seed.issueKey+"/asks", map[string]any{
			"question": fmt.Sprintf("Seed ask %d: who owns %q?", i, quote),
			"options":  []map[string]string{{"label": "Platform"}, {"label": "Product"}},
			"anchor":   map[string]any{"artifact": "spec", "quote": quote}, "actor": sessionActor(),
		})
		if created.Code != http.StatusCreated {
			t.Fatalf("seed anchored ask %d: status=%d body=%s", i, created.Code, created.Body.String())
		}
		seed.asks = append(seed.asks, decodeBody[model.Ask](t, created).ID)
	}
	for index := len(quotes) - 1; index >= 0 && len(seed.spare) < 8; index-- {
		if !anchored[index] {
			seed.spare = append(seed.spare, quotes[index])
		}
	}
	awaitQuietDatabase(t, database, seeding.settle < xidFixtureSettlesNothing)
	owed := xidSettlementsOwed(t, database)
	if err := deps.Docs.(*docs.Service).Evict(testwait.Context(t), seed.specID); err != nil {
		t.Fatalf("XID RIG PROBLEM (not a finding about the code): let go of the seeded spec's room before the seed's server stops: %v", err)
	}
	stop()
	if left := xidSettlementsOwed(t, database); left != owed {
		t.Fatalf("XID RIG PROBLEM (not a finding about the code): the template owed %d settlements once its seeding's work had ended and %d once the seed's server stopped; the stop must leave it as the seeding did", owed, left)
	}
	xidSeeds.Lock()
	xidSeeds.byKey[key] = seed
	xidSeeds.Unlock()
	t.Logf("xid fixture: seeding template %q took %s", key, time.Since(started).Round(time.Millisecond))
}

func xidSettlementsOwed(t *testing.T, database *store.Store) int {
	t.Helper()
	var owed int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from doc_settlements_pending`).Scan(&owed); err != nil {
		t.Fatalf("XID RIG PROBLEM (not a finding about the code): count the documents that owe a settlement: %v", err)
	}
	return owed
}

type xidSuggestion struct {
	model.Comment
	quote, replaceWith string
}
