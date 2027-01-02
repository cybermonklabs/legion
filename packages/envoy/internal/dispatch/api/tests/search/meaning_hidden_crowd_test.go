//go:build testhooks

package search_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const meaningHiddenCrowd = searchkit.SearchWindowCandidatesForTest + 5

type meaningHiddenAnswer struct {
	names            []string
	total, reachable int
	capped           bool
	degraded         string
	rounds, dropped  int
}

func (a meaningHiddenAnswer) same(b meaningHiddenAnswer) bool {
	return slices.Equal(a.names, b.names) && a.total == b.total && a.reachable == b.reachable && a.capped == b.capped && a.degraded == b.degraded
}

func newMeaningHiddenWorld(t *testing.T, filled bool) *meaningOwnerWorld {
	t.Helper()
	f := testserver.SeedProjectAccessBesideRequests(t, true)
	testserver.SeedMember(t, f.Database, f.Served.Deps, meaningOwnerLimited, "restricted", "OPEN")
	w := &meaningOwnerWorld{f: f, viewers: map[string]model.Viewer{}}
	viewer, err := access.Resolve(t.Context(), f.Database.Pool, model.BrowserActor(meaningOwnerLimited))
	if err != nil {
		t.Fatalf("resolve what %s may read: %v", meaningOwnerLimited, err)
	}
	w.viewers[meaningOwnerLimited] = viewer
	f.Served.Hooks.SearchSeenUnlimited = true
	f.Served.Hooks.MeaningVectorExactWindows = 100 * meaningHiddenCrowd
	vault := f.Items["VAULT"]
	for _, owner := range []struct{ kind, key string }{
		{"comment_block", "comment/" + strings.TrimPrefix(vault[4], "comment ")},
		{"document_block", strings.TrimPrefix(vault[5], "document ")},
		{"ask_part", "ask/" + strings.TrimPrefix(vault[2], "ask ")},
	} {
		apitest.SeedExec(t, f.Database, "a crowd of windows of VAULT's "+owner.key+", nearer to the query than any other", `
			insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at, covers, project_key)
			select e.kind, split_part(e.id, '#', 1) || '#crowd' || n, e.text_snapshot, e.content_hash, e.embedded_hash, e.model, $3::vector,
			       e.embedded_at, e.covers, e.project_key
			  from (select * from embeddings where kind = $1 and split_part(id, '#', 1) = $2 and embedding is not null limit 1) e,
			       generate_series(1, $4) n`,
			owner.kind, owner.key, embed.Literal(apitest.QueryVector()), meaningHiddenCrowd)
	}
	var planted int
	if err := f.Database.Pool.QueryRow(t.Context(), `select count(*) from embeddings where id like '%#crowd%'`).Scan(&planted); err != nil || planted != 3*meaningHiddenCrowd {
		t.Fatalf("control: the crowd holds %d windows (%v), want %d", planted, err, 3*meaningHiddenCrowd)
	}
	if filled {
		apitest.FillMeaningVectors(t, t.Context(), f.Database)
		if err := f.Database.Pool.QueryRow(t.Context(), `select count(*) from meaning_vectors where id like '%#crowd%'`).Scan(&planted); err != nil || planted != 3*meaningHiddenCrowd {
			t.Fatalf("control: the crowd has %d vector copies (%v), want %d", planted, err, 3*meaningHiddenCrowd)
		}
	}
	return w
}

func (w *meaningOwnerWorld) removeCrowd(t *testing.T) {
	t.Helper()
	apitest.SeedExec(t, w.f.Database, "the crowd's vector copies gone", `delete from meaning_vectors where id like '%#crowd%'`)
	apitest.SeedExec(t, w.f.Database, "the crowd's windows gone", `delete from embeddings where id like '%#crowd%'`)
}

func (w *meaningOwnerWorld) hiddenSearch(t *testing.T) meaningHiddenAnswer {
	t.Helper()
	viewer := w.viewers[meaningOwnerLimited]
	viewer.All, viewer.Restricted, viewer.Open = true, false, true
	parameters := *searchkit.NewSearchParametersForTest(searchkit.SearchParametersFieldsForTest{
		Text: meaningOwnerProbe, Limit: 100, Viewer: viewer, Who: model.BrowserActor(meaningOwnerLimited),
	})
	var answer meaningHiddenAnswer
	w.asRequest(t, meaningOwnerLimited, func(ctx context.Context) {
		trace := searchkit.NewSearchTrace()
		page, err := api.ServerRunMeaningSearchForTest(w.f.Served, searchkit.WithSearchTrace(core.WithHeldViewer(ctx, viewer), trace), parameters,
			searchkit.ReadyEmbeddingForTest(apitest.QueryVector()))
		if err != nil {
			t.Errorf("carol's meaning search on the request pool: %v", err)
			return
		}
		response := page.SearchResponse
		for _, result := range response.Results {
			answer.names = append(answer.names, result.Kind+" "+result.ID)
		}
		answer.total, answer.reachable, answer.capped, answer.degraded = response.Total, response.Reachable, response.TotalCapped, response.Degraded
		answer.rounds, answer.dropped = trace.CallerScreenRounds["meaning"], trace.CallerScreenDropped["meaning"]
	})
	return answer
}

// TestMeaningHitsHiddenFromTheCallerTakeNoPlaceOfHitsSheSees: with the server's own checks taken out, the meaning pick
// of carol's search reads VAULT, whose rows the row policies hide from her. A crowd of more windows than an arm's
// window of candidates, each nearer to the query than any hit, belongs to one hidden comment, one hidden document and
// one hidden question of VAULT. Her page on the request pool, its order, total and reach equal those of the same search
// once the crowd is gone, both when the arms read the vector copies and when the statement's own arms find the hits;
// the trace counts the rounds of the pick and the caller's read the crowd costs.
func TestMeaningHitsHiddenFromTheCallerTakeNoPlaceOfHitsSheSees(t *testing.T) {
	t.Parallel()
	for name, filled := range map[string]bool{"vector copies": true, "statement arms": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newMeaningHiddenWorld(t, filled)
			crowded := w.hiddenSearch(t)
			w.removeCrowd(t)
			plain := w.hiddenSearch(t)
			open := w.f.Items["OPEN"]
			seen := []string{open[2], open[7]}
			if filled {
				seen = append(seen, open[4], open[5], open[6])
			}
			for _, name := range seen {
				if !slices.Contains(plain.names, name) {
					t.Fatalf("control: without the crowd carol's page %v lacks %s", plain.names, name)
				}
			}
			for _, name := range w.f.Items["VAULT"] {
				if slices.Contains(crowded.names, name) || slices.Contains(plain.names, name) {
					t.Errorf("carol's page shows %s of VAULT: with the crowd %v, without it %v", name, crowded.names, plain.names)
				}
			}
			if !crowded.same(plain) {
				t.Errorf("with the hidden crowd carol's page is %+v, without it %+v; want the same page, order, total and reach", crowded, plain)
			}
			t.Logf("meaning screen: with the crowd %d rounds, %d keys dropped; without it %d rounds, %d keys dropped",
				crowded.rounds, crowded.dropped, plain.rounds, plain.dropped)
			if crowded.rounds < 2 || crowded.dropped == 0 {
				t.Errorf("with the crowd the meaning screen took %d rounds and dropped %d keys (without it %d rounds, %d keys); want a round past the first",
					crowded.rounds, crowded.dropped, plain.rounds, plain.dropped)
			}
		})
	}
}
