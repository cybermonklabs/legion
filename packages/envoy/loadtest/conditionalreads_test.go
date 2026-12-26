package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestConditionalRouteSendsItsLastETag(t *testing.T) {
	type sent struct{ uri, person, ifNoneMatch, agent string }
	var mu sync.Mutex
	var got []sent
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s := sent{r.URL.RequestURI(), r.Header.Get("X-Dispatch-User"), r.Header.Get("If-None-Match"), r.UserAgent()}
		mu.Lock()
		got = append(got, s)
		mu.Unlock()
		etag := fmt.Sprintf(`"%s %s"`, s.person, s.uri)
		if s.ifNoneMatch == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", etag)
		_, _ = fmt.Fprint(w, `{}`)
	}))
	defer srv.Close()
	last := func(t *testing.T) sent {
		t.Helper()
		mu.Lock()
		defer mu.Unlock()
		if len(got) == 0 {
			t.Fatal("the server saw no request")
		}
		return got[len(got)-1]
	}

	mix, err := parseRouteMix("test", "1 browser person GET-IF /api/v1/issues/{key}/events?after=0\n1 browser person GET /api/v1/issues/{key}/events?after=0\n")
	if err != nil {
		t.Fatal(err)
	}
	conditional, plain := &mix.Routes[0], &mix.Routes[1]
	if conditional.Name != "browser GET-IF /api/v1/issues/{key}/events?after=0" || !conditional.Conditional ||
		plain.Name != "browser GET /api/v1/issues/{key}/events?after=0" || plain.Conditional {
		t.Fatalf("parsed %+v and %+v, want a GET-IF route and a GET route of one template, named by method", *conditional, *plain)
	}
	a := newAPI(srv.URL, "synthetic-token", 4)
	defer a.client.CloseIdleConnections()
	ctx := context.Background()
	const path = "/api/v1/issues/LGA-1/events?after=0"
	alice, bob := who{person: "person-1"}, who{person: "person-2"}

	t.Run("first read carries no If-None-Match", func(t *testing.T) {
		res, validated := a.sendRoute(ctx, conditional, path, alice)
		s := last(t)
		if res.err != nil || res.status != http.StatusOK || validated || s.ifNoneMatch != "" || s.agent != conditionalUnvalidatedAgent {
			t.Fatalf("first read: status %d err %v validated %t sent %+v; want 200 with no If-None-Match and %q", res.status, res.err, validated, s, conditionalUnvalidatedAgent)
		}
	})
	t.Run("next read carries the first answer's ETag and its 304 is an answer", func(t *testing.T) {
		for range 2 {
			res, validated := a.sendRoute(ctx, conditional, path, alice)
			s := last(t)
			if want := `"person-1 ` + path + `"`; res.status != http.StatusNotModified || !validated || s.ifNoneMatch != want || s.agent != "dispatch-loadgen-conditional" {
				t.Fatalf("next read: status %d validated %t sent %+v; want 304 for If-None-Match %s and User-Agent dispatch-loadgen-conditional", res.status, validated, s, want)
			}
			sum := summarizeRequests([]reqRec{routeRecord(conditional, res)}, 0, nil, 0, 1)
			if rs := sum.Routes[conditional.Name]; sum.Answered != 1 || rs.Failures != 0 || rs.Tolerated != 1 || rs.Status["304"] != 1 {
				t.Fatalf("the 304 of a GET-IF route is summarized %+v (answered %d), want an answer and no failure", rs, sum.Answered)
			}
		}
	})
	t.Run("another reader of the URL starts with no ETag", func(t *testing.T) {
		if _, validated := a.sendRoute(ctx, conditional, path, bob); validated || last(t).ifNoneMatch != "" {
			t.Fatalf("person-2 was sent person-1's ETag: %+v", last(t))
		}
	})
	t.Run("a plain GET route never sends the header", func(t *testing.T) {
		res, validated := a.sendRoute(ctx, plain, path, alice)
		s := last(t)
		if res.status != http.StatusOK || validated || s.ifNoneMatch != "" || strings.Contains(s.agent, "dispatch-loadgen-conditional") {
			t.Fatalf("plain GET of a URL the GET-IF route holds an ETag for: status %d sent %+v", res.status, s)
		}
		if rec := routeRecord(plain, callResult{status: http.StatusNotModified}); rec.tolerated {
			t.Fatal("a plain GET route's 304 is tolerated")
		}
	})

	t.Run("parse", func(t *testing.T) {
		if _, err := parseRouteMix("test", "1 cli agent GET-IF /api/v1/projects\n1 cli agent GET-IF /api/v1/projects\n"); err == nil {
			t.Error("a repeated GET-IF route is accepted")
		}
		var lineErr *routeMixError
		if _, err := parseRouteMix("test", "1 cli agent HEAD /api/v1/projects\n"); !errors.As(err, &lineErr) || !strings.Contains(lineErr.Reason, "GET-IF") {
			t.Errorf("a method other than GET and GET-IF: %v", err)
		}
		def, err := loadRouteMix("")
		if err != nil {
			t.Fatal(err)
		}
		mix, err := loadRouteMix("routes-conditional.txt")
		if err != nil {
			t.Fatal(err)
		}
		weights := map[string]float64{}
		for _, r := range mix.Routes {
			weights[r.Name] = r.Weight
		}
		for _, r := range def.Routes {
			if weights[r.Name] != r.Weight {
				t.Errorf("routes-conditional.txt has %s at weight %g, want the default mix's %g", r.Name, weights[r.Name], r.Weight)
			}
		}
		for name, w := range map[string]float64{
			"browser GET-IF /api/v1/issues/{key}/events?after=0&limit=200": 2,
			"pod GET-IF /api/v1/issues/{key}/comments":                     3,
		} {
			plainName := strings.Replace(name, " GET-IF ", " GET ", 1)
			if weights[name] != w || weights[plainName] == 0 {
				t.Errorf("routes-conditional.txt: %s at weight %g beside %s at %g, want %g beside the plain route", name, weights[name], plainName, weights[plainName], w)
			}
		}
		if len(mix.Routes) != len(def.Routes)+2 {
			t.Errorf("routes-conditional.txt has %d routes, want the default mix's %d plus the two GET-IF routes", len(mix.Routes), len(def.Routes))
		}
		for _, r := range refetchRoutes(mix) {
			if r.Conditional {
				t.Errorf("the dashboard refetch reads the GET-IF route %s", r.Name)
			}
		}
	})

	t.Run("priming reads each key twice and records each failure", func(t *testing.T) {
		var mu sync.Mutex
		reads := map[string][]sent{}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			s := sent{r.URL.RequestURI(), r.Header.Get("X-Dispatch-User"), r.Header.Get("If-None-Match"), r.UserAgent()}
			mu.Lock()
			reads[s.person+" "+s.uri] = append(reads[s.person+" "+s.uri], s)
			mu.Unlock()
			switch {
			case strings.HasSuffix(r.URL.Path, "/comments"):
				w.WriteHeader(http.StatusServiceUnavailable)
			case s.ifNoneMatch == `"synthetic"`:
				w.WriteHeader(http.StatusNotModified)
			default:
				w.Header().Set("ETag", `"synthetic"`)
				_, _ = fmt.Fprint(w, `{}`)
			}
		}))
		defer srv.Close()
		a := newAPI(srv.URL, "synthetic-token", 8)
		defer a.client.CloseIdleConnections()
		routes, err := parseRouteMix("test", "1 browser person GET-IF /api/v1/issues/{key}/events?after=0\n1 pod agent GET-IF /api/v1/issues/{key}/comments\n1 cli agent GET /api/v1/projects\n")
		if err != nil {
			t.Fatal(err)
		}
		cfg := runConfig{out: t.TempDir(), sessions: 4, requests: 100, warmup: time.Second, duration: time.Second, rngSeed: 1, routes: routes}
		st := newStep(cfg, conditionalFixtureSeed(), log.New(io.Discard, "", 0), 1)
		if err := a.primeConditionalRoutes(context.Background(), st); err != nil {
			t.Fatal(err)
		}
		var report conditionalPrime
		if err := readJSONFile(filepath.Join(cfg.out, "conditional-prime.json"), &report); err != nil {
			t.Fatal(err)
		}
		events, comments := 0, 0
		for _, rec := range report.Reads {
			if strings.Contains(rec.Route, "/events") {
				events++
				if rec.Status != [2]int{200, 304} || rec.SentValidator != [2]bool{false, true} || !rec.Retained {
					t.Errorf("events key %+v, want 200 then 304 with the retained ETag", rec)
				}
			} else {
				comments++
				if rec.Status != [2]int{503, 503} || rec.SentValidator != [2]bool{false, false} || rec.Retained {
					t.Errorf("comments key %+v, want two unvalidated 503s and no ETag", rec)
				}
			}
		}
		if events == 0 || comments == 0 || report.Keys != events+comments || report.MissingValidators != comments ||
			report.Passes[1].WithValidator != events || report.Passes[1].Statuses["304"] != events || report.Passes[0].Statuses["503"] != comments {
			t.Fatalf("priming report %+v does not count %d events and %d comments keys", report, events, comments)
		}
		if !report.Passes[0].Ended.After(report.Passes[0].Started) || report.Passes[1].Started.Before(report.Passes[0].Ended) {
			t.Errorf("priming passes overlap or have no times: %+v", report.Passes)
		}
		if len(reads) != report.Keys {
			t.Errorf("priming read %d keys, its report names %d", len(reads), report.Keys)
		}
		for key, rs := range reads {
			if strings.Contains(key, "/projects") {
				t.Errorf("priming read the plain route: %s", key)
			}
			if len(rs) != 2 || rs[0].ifNoneMatch != "" || rs[0].agent != conditionalUnvalidatedAgent {
				t.Errorf("%s was read %d times, first %+v; want two reads, the first with no ETag", key, len(rs), rs)
			}
		}
		if !st.start.IsZero() {
			t.Errorf("priming started the load's clock (%s)", st.start)
		}
	})
}

func TestConditionalTokenReadersKeepTheirOwnPrimedETags(t *testing.T) {
	t.Parallel()
	type sent struct{ person, ifNoneMatch, agent string }
	tokens := personTokens{}
	etags := map[string]string{}
	for n := range routePeople {
		token := fmt.Sprintf("synthetic-person-token-%d", n)
		tokens[fmt.Sprintf("person-%d", n)] = token
		etags["Bearer "+token] = fmt.Sprintf(`"reader-%d-primed"`, n)
	}
	var mu sync.Mutex
	reads := map[string][]sent{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		auth := r.Header.Get("Authorization")
		reads[auth] = append(reads[auth], sent{r.Header.Get("X-Dispatch-User"), r.Header.Get("If-None-Match"), r.UserAgent()})
		etag, ok := etags[auth]
		if !ok {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.Header.Get("If-None-Match") == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", etag)
		_, _ = fmt.Fprint(w, `{}`)
	}))
	defer srv.Close()
	a := newAPI(srv.URL, "synthetic-shared-token", 8)
	defer a.client.CloseIdleConnections()
	routes, err := parseRouteMix("test", "1 cli token GET-IF /api/v1/projects\n")
	if err != nil {
		t.Fatal(err)
	}
	cfg := runConfig{out: t.TempDir(), sessions: 4, requests: 1000, warmup: time.Second, duration: time.Second, rngSeed: 1, routes: routes, tokens: tokens}
	st := newStep(cfg, conditionalFixtureSeed(), log.New(io.Discard, "", 0), 1)
	if err := a.primeConditionalRoutes(context.Background(), st); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(cfg.out, "conditional-prime.json"))
	if err != nil {
		t.Fatal(err)
	}
	var report conditionalPrime
	if err := json.Unmarshal(raw, &report); err != nil {
		t.Fatal(err)
	}
	if report.Keys != routePeople || report.MissingValidators != 0 ||
		report.Passes[0].Statuses["200"] != routePeople || report.Passes[0].WithValidator != 0 ||
		report.Passes[1].Statuses["304"] != routePeople || report.Passes[1].WithValidator != routePeople {
		t.Fatalf("priming report %+v, want one unvalidated 200 and one validated 304 for each token reader", report)
	}
	for _, rec := range report.Reads {
		if rec.Reader != "token" || rec.Status != [2]int{200, 304} || rec.SentValidator != [2]bool{false, true} || !rec.Retained {
			t.Errorf("priming record %+v does not describe a token reader's two reads", rec)
		}
	}
	for _, token := range tokens {
		if strings.Contains(string(raw), token) {
			t.Fatal("conditional-prime.json contains a person's bearer token")
		}
	}
	if strings.Contains(string(raw), a.token) {
		t.Fatal("conditional-prime.json contains the shared bearer token")
	}
	mu.Lock()
	for n := range routePeople {
		token := tokens[fmt.Sprintf("person-%d", n)]
		etags["Bearer "+token] = fmt.Sprintf(`"reader-%d-runtime"`, n)
	}
	mu.Unlock()
	for pass := range 2 {
		for n := range routePeople {
			reader := who{token: tokens[fmt.Sprintf("person-%d", n)]}
			res, validated := a.sendRoute(context.Background(), &routes.Routes[0], "/api/v1/projects", reader)
			wantStatus := http.StatusOK
			if pass == 1 {
				wantStatus = http.StatusNotModified
			}
			if res.err != nil || res.status != wantStatus || !validated {
				t.Errorf("reader %d runtime pass %d: status %d err %v validated %t, want %d with its retained ETag", n, pass, res.status, res.err, validated, wantStatus)
			}
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(reads) != routePeople {
		t.Fatalf("the server saw %d authorization identities, want the %d personal tokens and no shared bearer", len(reads), routePeople)
	}
	for n := range routePeople {
		token := tokens[fmt.Sprintf("person-%d", n)]
		rs := reads["Bearer "+token]
		if len(rs) != 4 {
			t.Errorf("reader %d received %d requests, want its two priming reads and two runtime reads", n, len(rs))
			continue
		}
		wantETags := []string{"", fmt.Sprintf(`"reader-%d-primed"`, n), fmt.Sprintf(`"reader-%d-primed"`, n), fmt.Sprintf(`"reader-%d-runtime"`, n)}
		for i, s := range rs {
			wantAgent := conditionalAgent
			if i == 0 {
				wantAgent = conditionalUnvalidatedAgent
			}
			if s.person != "" || s.ifNoneMatch != wantETags[i] || s.agent != wantAgent {
				t.Errorf("reader %d request %d: sent %+v, want no person header, ETag %q and User-Agent %q", n, i, s, wantETags[i], wantAgent)
			}
		}
	}
}

func conditionalFixtureSeed() seedFile {
	sf := seedFile{Projects: []string{"LGA"}}
	for i := range 4 {
		sf.Issues = append(sf.Issues, seedIssue{
			Key:                fmt.Sprintf("LGA-%03d", i+1),
			Project:            "LGA",
			ArtifactID:         fmt.Sprintf("20000000-0000-4000-8000-%012d", i+1),
			SpecName:           specName,
			SpecBytes:          4000,
			Quotes:             []string{fmt.Sprintf("Requirement LGA-%03d-R1 holds", i+1)},
			AnchoredCommentIDs: []string{fmt.Sprintf("30000000-0000-4000-8000-%012d", i+1)},
			PlainCommentIDs:    []string{fmt.Sprintf("40000000-0000-4000-8000-%012d", i+1)},
			Route:              "session:" + sessionID(i),
		})
	}
	return sf
}
