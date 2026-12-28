package integration_test

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/dashboard"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/processes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

func TestTwoServerBuildsWithOneIndexPageEachRecordTheirOwnCommitAndProtocol(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := storetest.Open(t)
	page := []byte(`<script type="module" src="/assets/index-shared.js"></script>`)
	var builds [2]string
	for i := range builds {
		dist := t.TempDir()
		if err := os.WriteFile(filepath.Join(dist, "index.html"), page, 0o600); err != nil {
			t.Fatal(err)
		}
		build, _, err := dashboard.BuildID(dist)
		if err != nil {
			t.Fatal(err)
		}
		builds[i] = build
		if i == 0 {
			// An older build at the same owner lock protocol publishes and registers under its own
			// commit. Both builds share one dashboard_builds row, so their commits differ only in
			// server_processes.
			if _, err := db.Pool.Exec(ctx, `insert into dashboard_builds (build, entry, commit, owner_lock_protocol)
				values ($1, '/assets/index-shared.js', 'older-server', $2)`, build, store.OwnerLockProtocol); err != nil {
				t.Fatal(err)
			}
			if _, err := db.Pool.Exec(ctx, `insert into server_processes (instance, dashboard_build, commit, signing_keys, owner_lock_protocol)
				values (gen_random_uuid(), $1, 'older-server', '{shared-key}', $2)`, build, store.OwnerLockProtocol); err != nil {
				t.Fatal(err)
			}
		} else {
			if _, err := dashboard.Publish(ctx, db.Pool, dist); err != nil {
				t.Fatal(err)
			}
			r, err := processes.Register(ctx, db.Pool, processes.Instance{
				Commit: "current-server", DashboardBuild: build, SigningKeys: []string{"shared-key"},
			}, nil)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = r.Deregister(context.Background()) })
		}
	}
	if builds[0] == "" || builds[0] != builds[1] {
		t.Fatalf("build IDs of identical pages = %v", builds)
	}
	var commits []string
	var protocols []int
	if err := db.Pool.QueryRow(ctx, `select array_agg(commit order by commit), array_agg(owner_lock_protocol order by commit)
		from server_processes where dashboard_build = $1`, builds[0]).Scan(&commits, &protocols); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(commits, []string{"current-server", "older-server"}) || !slices.Equal(protocols, []int{store.OwnerLockProtocol, store.OwnerLockProtocol}) {
		t.Fatalf("server commits = %v and protocols = %v for one page", commits, protocols)
	}
}
