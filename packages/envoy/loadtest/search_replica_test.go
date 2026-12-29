package main

import (
	"context"
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

func TestSearchKeysSpreadOverRealReplicas(t *testing.T) {
	c, record := multipliedTargetCopy(t, 10)
	ctx := context.Background()
	if _, err := c.database.FillSearchItems(ctx); err != nil {
		t.Fatal(err)
	}
	for {
		n, err := c.database.DrainSearchItemsQueue(ctx, versions.HeadForm)
		if err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			break
		}
	}
	if _, err := c.database.FillSearchWordCounts(ctx); err != nil {
		t.Fatal(err)
	}
	input, err := readSearchProfile("testdata/mix/search-profile.json")
	if err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.Connect(ctx, c.url)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	pools, err := loadSearchPools(ctx, conn, input.Profile, func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	sampler := searchSampler{input: input, pools: pools}
	r := rand.New(rand.NewPCG(53, 59))
	spans := record.projectSpans()
	var seen [10]int
	sent := 0
	replicatedFound := false
	for range 50000 {
		d := sampler.draw(r, "every")
		if d.Form != "key alone" || d.Missing != "" {
			continue
		}
		project, number, err := splitIssueKey(d.Key)
		if err != nil || spans[project] == 0 {
			t.Fatal("key outside copied projects")
		}
		replica := (number - 1) / spans[project]
		if replica < 0 || replica >= 10 {
			t.Fatalf("replica %d outside the copy", replica)
		}
		var exists bool
		if err := c.database.Pool.QueryRow(ctx, `select exists(select from issues where key=$1)`, d.Key).Scan(&exists); err != nil || !exists {
			t.Fatal("drawn replica key does not exist", err)
		}
		seen[replica]++
		sent++
		if replica == 9 && !replicatedFound {
			code, answer := editTestCall(t, c.handler, "GET", "/api/v1/search?"+d.query(true), "alice", nil)
			if code != 200 || !strings.Contains(string(answer), d.Key) {
				t.Fatalf("real replica search answered %d %.200s", code, answer)
			}
			replicatedFound = true
		}
	}
	if sent < 1000 || !replicatedFound {
		t.Fatalf("replicated key draw/search not exercised: sent=%d found=%t", sent, replicatedFound)
	}
	for replica, n := range seen {
		share := float64(n) / float64(sent)
		if share < .05 || share > .15 {
			t.Errorf("replica %d takes %.4f of key draws", replica, share)
		}
	}
	t.Logf("replicated key draws=%d counts=%s found_replica=9", sent, fmt.Sprint(seen))
}
