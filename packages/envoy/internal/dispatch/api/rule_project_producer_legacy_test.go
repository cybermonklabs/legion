package api

import (
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func seedRuleProjectLegacyProducers(t *testing.T, world *driveWorld) {
	t.Helper()
	for _, project := range []string{"ACME", "BETA"} {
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
		// These tables have no server INSERT, so external rows must supply the visibility witnesses.
		copiedProjectExec(t, world.raw.Pool, `insert into pull_request_texts(repo,number,head_sha,head_ref,head_repo,base_ref,title,body)
			select repo,number,head_sha,head_ref,repo,base_ref,title,$3 from pull_request_heads where repo=$1 and number=$2 and issue_key=$4`, repo, number, "Dispatch: "+issue, issue)
		if got := copiedProjectValue(t, world.raw.Pool, `select rule_project from pull_request_texts where repo=$1 and number=$2`, repo, number); got != project {
			t.Fatalf("external text copy=%q, want %s", got, project)
		}
		copiedProjectExec(t, world.raw.Pool, `insert into pull_request_attribution_moves(repo,number,from_key,to_key,source)
			select repo,number,$3,issue_key,attribution_source from pull_request_heads where repo=$1 and number=$2 and issue_key=$4`, repo, number, previous, issue)
		for _, column := range []string{"from_rule_project", "to_rule_project"} {
			if got := copiedProjectValue(t, world.raw.Pool, `select `+column+` from pull_request_attribution_moves where repo=$1 and number=$2`, repo, number); got != project {
				t.Fatalf("external attribution move %s=%q, want %s", column, got, project)
			}
		}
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
			"pull_request_texts":             "approved no-server-INSERT fixture: external texts on real Intake heads; pull_request_texts_rule_project_copy derives the copy and the head-attribution cascade maintains it",
			"pull_request_attribution_moves": "approved no-server-INSERT fixture: external moves between existing issues, keyed to real Intake heads; copy triggers and fill maintain both issue-project copies; no current server repository-move writer",
			"write_suggestions":              "recordRelatedChecks -> persistSuggestions with an issue source and real suggestion input",
		},
		Seed: seedRuleProjectLegacyProducers,
	}
}
