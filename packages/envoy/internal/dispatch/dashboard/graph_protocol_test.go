package dashboard

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestAnEarlierBuildsPublishIsAnArrival(t *testing.T) {
	pool := storetest.Open(t).Pool
	ctx := context.Background()
	dist := writeDist(t, map[string][]byte{
		"index.html":              page("/assets/index-graph.js", "graph"),
		"assets/index-graph.js":   []byte("export const graph = true;"),
		"assets/index-styles.css": []byte("body{}"),
	})
	published, err := Publish(ctx, pool, dist)
	if err != nil {
		t.Fatal(err)
	}
	read := func() int64 {
		t.Helper()
		var mark int64
		var protocol int
		if err := pool.QueryRow(ctx, `select a.arrival_id, b.graph_transaction_protocol from graph_legacy_arrivals a join dashboard_builds b on a.kind = 'build' and a.id = b.build where b.build = $1`, published.Build).Scan(&mark, &protocol); err != nil || protocol != 0 {
			t.Fatalf("publish arrival, protocol=%d: %v", protocol, err)
		}
		return mark
	}
	first := read()
	if _, err := pool.Exec(ctx, `update graph_head_state set phase = 'complete' where singleton`); err != nil {
		t.Fatal(err)
	}
	if _, err := Publish(ctx, pool, dist); err != nil {
		t.Fatal(err)
	}
	if got := read(); got <= first {
		t.Fatalf("ON CONFLICT publish arrival=%d; want newer than %d", got, first)
	}
	var phase string
	if err := pool.QueryRow(ctx, `select phase from graph_head_state where singleton`).Scan(&phase); err != nil || phase != "reconciling" {
		t.Fatalf("publish arrival left phase=%s: %v", phase, err)
	}
	if _, err := pool.Exec(ctx, `update graph_head_state set phase = 'complete' where singleton`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into dashboard_builds (build, entry, graph_transaction_protocol, owner_lock_protocol) values ('new-protocol', '', 1, $1)`, store.OwnerLockProtocol); err != nil {
		t.Fatal(err)
	}
	var arrivals int
	if err := pool.QueryRow(ctx, `select count(*) from graph_legacy_arrivals where kind='build' and id='new-protocol'`).Scan(&arrivals); err != nil || arrivals != 0 {
		t.Fatalf("protocol 1 arrival count=%d: %v", arrivals, err)
	}
}
