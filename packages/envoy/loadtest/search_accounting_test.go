package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func TestSearchCountsReachThePublicReport(t *testing.T) {
	input, err := readSearchProfile("testdata/mix/search-profile.json")
	if err != nil {
		t.Fatal(err)
	}
	pools := &searchPools{Items: 10000, Source: "fixture kept word counts", Projects: []searchProjectPool{{Key: "COUNT", Items: 10000}}}
	for class := range 5 {
		for i := range 40 {
			pools.Terms[class] = append(pools.Terms[class], fmt.Sprintf("word%c%c%c", 'a'+class, 'a'+i/20, 'a'+i%20))
		}
	}
	route := readRoute("GET", "/api/v1/search", 8640000)
	route.SearchShapes = map[string]float64{"keyword": 1}
	record := copyRecord{Schema: copySchema, Multiple: 1, ProjectSpans: []copyProjectSpan{{Project: "COUNT", Issues: 1}}}
	options := mixReplayOptions{rate: 1, sessions: 1, hour: mixHourDay, rngSeed: 17, searchProfile: input}
	setup, err := planMixSetup(options, mixDocument{Routes: []mixRoute{route}}, "mix", record, "copy", mixPools{search: pools})
	if err != nil {
		t.Fatal(err)
	}
	duration := time.Second
	plan := planMix(setup, duration, requestStream)
	run := newMixRun(setup, log.New(io.Discard, "", 0))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, `{"results":[]}`) }))
	defer server.Close()
	a := newAPI(server.URL, "", 1)
	recs := newCollector[reqRec](256)
	drawer := newMixDrawer(setup, setup.sessionIDs(), 0, nil)
	start := time.Unix(0, 0).UTC()
	offered, missing, sent := 0, 0, 0
	openLoopPlan(options.rngSeed, requestStream, setup.mixRatePlan(setup.drawnPerSecond(), start, start), start, start.Add(duration), func(r *rand.Rand, _ time.Time, _ bool) bool {
		req, held := drawer.draw(r)
		offered++
		run.counts[req.entry.Name].offered.Add(1)
		run.search.observe(req.search, false)
		if !held {
			missing++
			return true
		}
		run.send(context.Background(), a, req, true, recs)
		sent++
		return true
	})
	summary := summary{Mix: run.record(recs.snapshot(), nil, nil, mixSocketCounts{})}
	identity := runIdentity(t.TempDir(), metaFile{}, summary, start, start.Add(duration))
	rep := report{Schema: reportSchema, Run: identity}
	bytes, err := json.Marshal(rep)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), reportFile)
	if err := os.WriteFile(path, bytes, 0600); err != nil {
		t.Fatal(err)
	}
	bytes, err = os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var read report
	if err := json.Unmarshal(bytes, &read); err != nil {
		t.Fatal(err)
	}
	if read.Run.Search == nil || missing == 0 || sent == 0 || offered != missing+sent {
		t.Fatalf("accounting did not exercise both sent and missing: offered=%d sent=%d missing=%d", offered, sent, missing)
	}
	for _, dimension := range []string{"form", "class", "scope", "kinds", "words"} {
		var intendedN, offeredN, sentN int64
		for _, row := range read.Run.Search.Counts {
			if row.Dimension == dimension {
				intendedN += row.Intended
				offeredN += row.Offered
				sentN += row.Sent
			}
		}
		if intendedN != int64(offered) || offeredN != int64(offered) || sentN != int64(sent) {
			t.Fatalf("%s report counts=%d/%d/%d want %d/%d/%d", dimension, intendedN, offeredN, sentN, offered, offered, sent)
		}
	}
	missingN := int64(0)
	for _, row := range read.Run.Search.Missing {
		missingN += row.Count
	}
	if missingN != int64(missing) {
		t.Fatalf("report missing=%d want %d", missingN, missing)
	}
	planned := map[[2]string]int64{}
	for _, row := range plan.Search.Counts {
		planned[[2]string{row.Dimension, row.Value}] = row.Intended
	}
	actual := map[[2]string]int64{}
	for _, row := range read.Run.Search.Counts {
		actual[[2]string{row.Dimension, row.Value}] = row.Intended
	}
	if !reflect.DeepEqual(planned, actual) {
		t.Fatalf("plan and offered counts differ: %v versus %v", planned, actual)
	}
	if code, _ := reportExit(rep.Measures); code != 0 {
		t.Fatal("search accounting introduced a verdict rule")
	}
	t.Logf("report accounting planned=%d offered=%d sent=%d missing=%d", offered, offered, sent, missing)
}
