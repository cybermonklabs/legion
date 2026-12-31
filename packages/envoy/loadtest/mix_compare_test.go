package main

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
)

func compareRows(t *testing.T, load string, s *mixSetup) {
	t.Helper()
	ids := make([]string, 40)
	for i := range ids {
		ids[i] = fmt.Sprintf("ses-%d", i)
	}
	t.Logf("SETUP|%s|sessions %d registered %d polls %.6f live %d docs %d", load, s.sessions, s.registered, s.pollsPerSecond, s.liveSockets, s.docSockets)
	for _, out := range s.leftOut {
		t.Logf("LEFT|%s|%s|%.1f|%s", load, out.Name, out.RequestsPerDay, out.Why)
	}
	const draws = 300
	for _, e := range s.entries {
		for _, caller := range sortedKeys(e.rates) {
			if e.rates[caller] <= 0 {
				continue
			}
			form := *e
			form.rates = map[string]float64{caller: 1}
			form.finish()
			one := *s
			one.entries = []*mixEntry{&form}
			d := newMixDrawer(&one, ids, 7159, func() int64 { return 1 })
			r := rand.New(rand.NewPCG(7159, 1))
			held, query, trees, asks, conditional := 0, 0, 0, 0, 0
			names, credentials, body := map[string]int{}, map[string]int{}, map[string]bool{}
			for range draws {
				req, ok := d.draw(r)
				if !ok {
					continue
				}
				held++
				if _, q, has := strings.Cut(req.path, "?"); has {
					query++
					values, err := url.ParseQuery(q)
					if err != nil {
						t.Fatal(err)
					}
					keys := sortedKeys(values)
					for i, k := range keys {
						if len(values[k][0]) < 12 && (k == "limit" || k == "kind" || k == "state" || k == "order" || k == "keywords_only" || k == "counts" || k == "versions" || k == "results") {
							keys[i] += "=" + values[k][0]
						}
					}
					names[strings.Join(keys, "&")]++
				}
				if req.trees {
					trees++
				}
				if req.asks {
					asks++
				}
				if req.conditional {
					conditional++
				}
				credentials[req.credential]++
				if fields, ok := req.body.(map[string]any); ok {
					for k := range fields {
						body[k] = true
					}
				}
			}
			of := func(n int) string { return fmt.Sprintf("%.3f", float64(n)/float64(max(1, held))) }
			shares := func(m map[string]int) string {
				var out []string
				for _, k := range sortedKeys(m) {
					out = append(out, k+" "+of(m[k]))
				}
				return strings.Join(out, ", ")
			}
			t.Logf("ROW|%s|%s|%s|%.5f|held %.3f|query %s|trees %s|asks %s|conditional %s|names %s|credential %s|body %s", load, e.Name, caller, 3600*e.rates[caller],
				float64(held)/draws, of(query), of(trees), of(asks), of(conditional), shares(names), shares(credentials), strings.Join(sortedKeys(body), " "))
		}
	}
}

//nolint:paralleltest // it runs mix-fetch, whose client sends on http.DefaultTransport.
func TestCompareTheRequestsOfBothPrograms(t *testing.T) {
	doc, _, err := readMixFile("testdata/mix/mix-2026-11-30-routes.json")
	if err != nil {
		t.Fatal(err)
	}
	for i := range doc.Routes {
		r := &doc.Routes[i]
		people := r.CallerKinds[mixPersonKind] + r.CallerKinds[mixAnonymousKind]
		var all float64
		for _, n := range r.CallerKinds {
			all += n
		}
		if people > 0 {
			r.UserAgents = []mixAgent{{Product: "Chrome", Version: "155", Requests: people / 2, Callers: 3}, {Product: "browser", Requests: people / 4, Callers: 1}}
		}
		r.UserAgents = append(r.UserAgents, mixAgent{Product: "pi-envoy", Version: "1.2", Requests: all - 3*people/4, Callers: 9})
		if n := r.CallerKinds[accesslog.KindSession]; n > 0 && len(r.Peers.Credentials) == 0 {
			r.Peers.Credentials = map[string]mixCount{accesslog.KindSharedToken: {Requests: n / 2, Callers: 2}, accesslog.KindBrokerToken: {Requests: n / 2, Callers: 2}}
		}
		if len(r.SearchShapes) > 0 {
			r.SearchShapes = map[string]float64{"meaning-every": 40, "meaning-scoped": 20, "meaning-joined+broadened": 15, "keyword": 20, "none": 5}
		}
	}
	b, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	day := filepath.Join(t.TempDir(), "mix.json")
	if err := os.WriteFile(day, b, 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := newMixSetup(mixReplayOptions{mixPath: day, copyPath: copyFixtureFile, rate: 10, sessions: 10, hour: mixHourDay, rngSeed: 1}, dryMixPools(16))
	if err != nil {
		t.Fatal(err)
	}
	compareRows(t, "day", s)

	schedule, err := readMixSchedule(mixScheduleFixture)
	if err != nil {
		t.Fatal(err)
	}
	for _, share := range []float64{1, 0.5} {
		s, err := newMixSetup(mixReplayOptions{mixPath: agentsMixFile(t), copyPath: copyFixtureFile, rate: agentsTestMultiple, share: share, sessions: agentsTestMultiple,
			hour: "22", rngSeed: 1, schedule: schedule}, dryMixPools(16))
		if err != nil {
			t.Fatal(err)
		}
		compareRows(t, fmt.Sprintf("agents-%g", share), s)
	}
	if !slices.Contains([]string{"never"}, "") {
		t.Fatal("the tables are above")
	}
}
