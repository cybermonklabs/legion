package main

import (
	"context"
	"encoding/json"
	"math/rand/v2"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

func TestSearchPrivateSeedMissingShare(t *testing.T) {
	path := os.Getenv("LOADTEST_SEARCH_COPY_DSN_FILE")
	if path == "" {
		t.Skip("requires an operator-owned private seed clone")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	dsn := strings.TrimSpace(string(raw))
	ctx := context.Background()
	database, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatal("open private clone")
	}
	defer database.Pool.Close()
	if _, err := database.FillSearchItems(ctx); err != nil {
		t.Fatal("fill private clone search items", err)
	}
	for {
		n, err := database.DrainSearchItemsQueue(ctx, versions.HeadForm)
		if err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			break
		}
	}
	if _, err := database.FillSearchWordCounts(ctx); err != nil {
		t.Fatal(err)
	}
	input, err := readSearchProfile("testdata/mix/search-profile.json")
	if err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal("connect private clone")
	}
	defer func() { _ = conn.Close(ctx) }()
	pools, err := loadSearchPools(ctx, conn, input.Profile)
	if err != nil {
		t.Fatal(err)
	}
	sampler := searchSampler{input: input, pools: pools}
	random := rand.New(rand.NewPCG(41, 47))
	const draws = 100000
	var all, missing int
	why := map[string]int{}
	for _, scope := range []string{"every", "one"} {
		miss := 0
		for range draws {
			d := sampler.draw(random, scope)
			all++
			if d.Missing != "" {
				miss++
				missing++
				why[d.Missing]++
			}
		}
		t.Logf("private seed scope=%s draws=%d missing=%d share=%.6f", scope, draws, miss, float64(miss)/draws)
	}
	encoded, _ := json.Marshal(why)
	t.Logf("private seed items=%d preparation_s=%.6f retained_payload_bytes=%d missing_total=%d draws=%d equal_scope_missing_share=%.6f reasons=%s", pools.total, pools.duration.Seconds(), pools.bytes, missing, all, float64(missing)/float64(all), encoded)
}
