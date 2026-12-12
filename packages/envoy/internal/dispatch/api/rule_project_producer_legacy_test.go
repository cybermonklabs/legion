package api

import (
	"fmt"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func seedRuleProjectLegacyProducers(t *testing.T, world *driveWorld) {
	t.Helper()
	for index, project := range []string{"ACME", "BETA"} {
		issue := world.values["producer"+project+"Issue"]
		var previous string
		if err := world.raw.Pool.QueryRow(t.Context(), `select key from issues where project_key=$1 and key<>$2 order by key limit 1`, project, issue).Scan(&previous); err != nil {
			t.Fatal(err)
		}
		repo := world.values["producer"+project+"Repo"]
		number, err := strconv.Atoi(world.values["producer"+project+"Number"])
		if repo == "" || err != nil {
			t.Fatalf("%s needs its real representative pull-request head before the external-text fixture", project)
		}
		oldCollision := world.values["producer"+project+"CollisionOldRepo"]
		newCollision := world.values["producer"+project+"CollisionNewRepo"]
		collisionNumber, err := strconv.Atoi(world.values["producer"+project+"CollisionNumber"])
		if oldCollision == "" || newCollision == "" || err != nil {
			t.Fatalf("%s needs its two real same-number collision heads", project)
		}
		for _, collisionRepo := range []string{oldCollision, newCollision} {
			copiedProjectExec(t, world.raw.Pool, `insert into pull_request_texts(repo,number,head_sha,head_ref,head_repo,base_ref,title,body)
				select repo,number,head_sha,'fixture',repo,'main',$3,$4 from pull_request_heads where repo=$1 and number=$2`, collisionRepo, collisionNumber, issue+" external collision text", "External text under "+collisionRepo+".")
			if got := copiedProjectValue(t, world.raw.Pool, `select rule_project from pull_request_texts where repo=$1 and number=$2`, collisionRepo, collisionNumber); got != project {
				t.Fatalf("collision text copy=%q, want %s", got, project)
			}
			copiedProjectExec(t, world.raw.Pool, `insert into pull_request_attribution_moves(repo,number,from_key,to_key,source) values ($1,$2,$3,$4,'fixture external collision')`, collisionRepo, collisionNumber, previous, issue)
		}
		collisionPass := store.RewriteRenamedRepositories(t.Context(), world.raw.Pool, []store.RepoRename{{From: oldCollision, To: newCollision}})
		if err := collisionPass.Err(); err != nil {
			t.Fatal(err)
		}
		var deleted int
		if err := world.raw.Pool.QueryRow(t.Context(), `select
			(select count(*) from pull_request_texts where repo=$1 and number=$2)+
			(select count(*) from pull_request_attribution_moves where repo=$1 and number=$2)`, oldCollision, collisionNumber).Scan(&deleted); err != nil {
			t.Fatal(err)
		}
		if deleted != 0 || collisionPass.Deleted < 2 {
			t.Fatalf("the real rename did not delete its head/text and attribution-move collisions: old rows=%d, deleted=%d", deleted, collisionPass.Deleted)
		}
		if got := copiedProjectValue(t, world.raw.Pool, `select rule_project from pull_request_texts where repo=$1 and number=$2`, newCollision, collisionNumber); got != project {
			t.Fatalf("collision survivor copy=%q, want %s", got, project)
		}
		copiedProjectExec(t, world.raw.Pool, `insert into pull_request_texts(repo,number,head_sha,head_ref,head_repo,base_ref,title,body)
			select repo,number,head_sha,'fixture',repo,'main',$3,$4 from pull_request_heads where repo=$1 and number=$2`, repo, number, issue+" producer text", "An external text names "+issue+".")
		newRepo := fmt.Sprintf("acme/producer-renamed-%d", index)
		copiedProjectExec(t, world.raw.Pool, `insert into pull_request_attribution_moves(repo,number,from_key,to_key,source) values ($1,$2,$3,$4,'fixture external move')`, repo, number, previous, issue)
		pass := store.RewriteRenamedRepositories(t.Context(), world.raw.Pool, []store.RepoRename{{From: repo, To: newRepo}})
		if err := pass.Err(); err != nil {
			t.Fatal(err)
		}
		if got := copiedProjectValue(t, world.raw.Pool, `select rule_project from pull_request_texts where repo=$1 and number=$2`, newRepo, number); got != project {
			t.Fatalf("renamed external text copy=%q, want %s", got, project)
		}
		world.values["producer"+project+"Repo"] = newRepo
		ctx := store.WithViewer(t.Context(), personViewer(t, world.raw, ruleProjectProducerPerson))
		world.rig.served.recordRelatedChecks(ctx, relatedCheckRecord{
			source:      suggestionSource{kind: "issue", issueKey: issue, actor: model.Actor{Kind: "user", ID: ruleProjectProducerPerson}},
			suggestions: &model.Suggestions{Outcome: "found", Search: "keywords_only", Related: []model.WriteSuggestion{{Kind: "issue", ID: previous}}},
			record:      relatedRecord{project: project, terms: []string{"producer"}},
		})
	}
}

func init() {
	ruleProjectProducerFamilies["zzz_external_legacy"] = ruleProjectProducerFamily{
		Tables: map[string]string{
			"pull_request_texts":             "approved no-server-INSERT path: external texts; RewriteRenamedRepositories head rename cascades text repo update/delete",
			"pull_request_attribution_moves": "approved no-server-INSERT path: table starts empty; RewriteRenamedRepositories updates repo and removes collisions",
			"write_suggestions":              "recordRelatedChecks -> persistSuggestions with an issue source and real suggestion input",
		},
		Seed: seedRuleProjectLegacyProducers,
	}
}
