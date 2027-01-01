//go:build testhooks

package projects_test

import (
	"fmt"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"math/rand/v2"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/issuelistseed"
)

func TestZZTimeOfTheLabels(t *testing.T) {
	var requests *store.Store
	asBuilt := func(tb testing.TB, database *store.Store) *store.Store {
		pool, err := store.OpenRequestPool(t.Context(), database.Pool, 4)
		if err != nil {
			tb.Fatal(err)
		}
		t.Cleanup(pool.Close)
		requests = database.RequestStore(pool)
		return requests
	}
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Register: testserver.BesideRequests(t, func() *storetest.RequestRoles { return &storetest.RequestRoles{} }, asBuilt, api.RegisterForTest)})
	for index := range 40 {
		rig.Issue(t, apitest.BrokerTestProject, fmt.Sprintf("Issue %d", index), map[string]any{"labels": []string{fmt.Sprintf("label-%d", index%7)}})
	}
	corpus, err := issuelistseed.Seed(t.Context(), rig.Database.Pool, issuelistseed.Scale(5000))
	if err != nil {
		t.Fatal(err)
	}
	apitest.SeedExec(t, rig.Database, "analyze", `vacuum analyze`)
	handlers := map[string]http.Handler{}
	for _, route := range api.ServerRoutesForTest(rig.Served) {
		if route.Method == http.MethodGet && route.Pattern == "/api/v2/projects/{key}/labels" {
			now := route.Handler
			for _, moved := range []string{"before", "before again", "now, owner pool", "now, request pool"} {
				route.OnRequestPool, route.Handler = moved == "now, request pool", now
				if moved == "before" || moved == "before again" {
					route.Handler = labelsBefore(rig.Served.Server)
				}
				mux := http.NewServeMux()
				mux.Handle(route.Method+" "+route.Pattern, api.ServerRouteHandlerForTest(rig.Served, route))
				handlers[moved] = mux
			}
		}
	}
	names := []string{"before", "before again", "now, owner pool", "now, request pool"}
	random := rand.New(rand.NewPCG(3, 4))
	for _, project := range []struct {
		key            string
		blocks, rounds int
	}{{apitest.BrokerTestProject, 30, 40}, {corpus.ProjectKeys()[0], 30, 12}} {
		path := "/api/v2/projects/" + project.key + "/labels"
		ask := func(moved string) time.Duration {
			from := time.Now()
			answer := apitest.DispatchRequest(t, handlers[moved], http.MethodGet, path, nil, apitest.BrokerTestPerson)
			took := time.Since(from)
			if answer.Code != http.StatusOK {
				t.Fatalf("%d %s", answer.Code, answer.Body)
			}
			return took
		}
		all, medians := map[string][]time.Duration{}, map[string][]time.Duration{}
		for range project.blocks {
			for _, at := range random.Perm(len(names)) {
				moved := names[at]
				if moved == "now, request pool" {
					requests.Pool.Reset()
				} else {
					rig.Database.Pool.Reset()
				}
				for range 7 {
					ask(moved)
				}
				var block []time.Duration
				for range project.rounds {
					block = append(block, ask(moved))
				}
				slices.Sort(block)
				all[moved] = append(all[moved], block...)
				medians[moved] = append(medians[moved], block[len(block)/2])
			}
		}
		for _, moved := range names {
			slices.Sort(all[moved])
			slices.Sort(medians[moved])
			a, m := all[moved], medians[moved]
			t.Logf("%s, %s: p25 %s, median %s, p75 %s, n %d; medians of %d connections: least %s, middle %s, most %s", project.key, moved, a[len(a)/4], a[len(a)/2], a[len(a)*3/4], len(a), len(m), m[0], m[len(m)/2], m[len(m)-1])
		}
	}
	t.Error("the numbers are above")
}

func labelsBefore(s *core.Server) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		key := r.PathValue("key")
		if _, err := s.LoadProject(r.Context(), s.Deps.Store.Pool, key); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		rows, err := s.Deps.Store.Pool.Query(r.Context(), `
		select i.label
		from (
			select distinct on (item.label collate "C")
			       item.label, i.status, i.rank, i.created_at, i.key, item.position
			from issues i
			cross join lateral unnest(i.labels) with ordinality as item(label, position)
			where i.project_key = $1
			order by item.label collate "C", `+issues.IssueListOrder+`, item.position
		) i
		order by `+issues.IssueListOrder+`, i.position`, key)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		labels, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		routing.WriteJSON(w, http.StatusOK, map[string][]string{"labels": labels})
	}
}
