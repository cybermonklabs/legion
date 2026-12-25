package store

import (
	"testing"
	"time"
)

func TestDeliveryAttributionFillKeepsEarlierWritersReadable(t *testing.T) {
	t.Parallel()
	database := openMigratedTestStore(t, latestVersion)
	ctx := t.Context()
	for _, statement := range []string{
		`insert into deploys(repo,program,commit_sha,deployed_at,source,recorded_by)
		 values('acme/widgets','server',repeat('a',40),now(),'route','{"kind":"system","id":"test"}')`,
		`insert into delivery_pull_requests(repo,number,title,url,author,merged_at)
		 values('acme/widgets',7,'visible','https://github.com/acme/widgets/pull/7','author',now())`,
		`alter table pull_request_deploys disable trigger pull_request_deploys_mirror`,
		`insert into pull_request_deploys(repo,number,merge_sha,deploy_id,attributed_at)
		 select 'acme/widgets',7,repeat('b',40),id,'2026-12-07T09:00:00Z'::timestamptz from deploys`,
		`alter table pull_request_deploys enable trigger pull_request_deploys_mirror`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	written, err := database.FillDeliveryRelationships(ctx)
	if err != nil || written != 1 {
		t.Fatalf("fill = %d, %v; want one stored attribution", written, err)
	}
	var equal bool
	if err := database.Pool.QueryRow(ctx, `select (pr.deploy_id,pr.deploy_merge_sha,pr.deploy_attributed_at)
		is not distinct from (a.deploy_id,a.merge_sha,a.attributed_at)
		from delivery_pull_requests pr join pull_request_deploys a on a.repo=lower(pr.repo) and a.number=pr.number`).Scan(&equal); err != nil || !equal {
		t.Fatalf("old and new attribution differ: %t, %v", equal, err)
	}
	if again, err := database.FillDeliveryRelationships(ctx); err != nil || again != 0 {
		t.Fatalf("second fill = %d, %v; want no rewrite", again, err)
	}
	at := time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC)
	if _, err := database.Pool.Exec(ctx, `update pull_request_deploys set attributed_at=$1 where number=7`, at); err != nil {
		t.Fatal(err)
	}
	var got time.Time
	if err := database.Pool.QueryRow(ctx, `select deploy_attributed_at from delivery_pull_requests where number=7`).Scan(&got); err != nil || !got.Equal(at) {
		t.Fatalf("earlier writer's attribution = %v, %v; want %v", got, err, at)
	}
}
