package api

import (
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestTheProjectScopeResolversReadTheCopy(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"ask", "comment", "message", "check_result", "artifact"} {
		t.Run(kind, func(t *testing.T) {
			database := storetest.Open(t)
			seedCopiedProjectOwners(t, database)
			copiedProjectExec(t, database.Pool, `update projects set visibility='private' where key='BETA'`)
			const document = "00000000-0000-4000-8000-000000000021"
			const item = "00000000-0000-4000-8000-000000000022"
			copiedProjectExec(t, database.Pool, `insert into artifacts(id,issue_key,project_key,slug,name,kind,created_by)
				values ($1::uuid,'ACME-1','BETA','scope','Scope','doc','{}')`, document)
			s := &server{}
			var resolver projectResolver
			table, id := "", item
			switch kind {
			case "ask":
				table, resolver = "asks", s.projectOfAsk
				copiedProjectExec(t, database.Pool, `insert into asks(id,issue_key,author,question) values ($1::uuid,'ACME-1','{}','Which project?')`, item)
			case "comment":
				table, resolver = "comments", s.projectOfComment
				copiedProjectExec(t, database.Pool, `insert into comments(id,issue_key,author,body) values ($1::uuid,'ACME-1','{}','A comment')`, item)
			case "message":
				table, resolver = "messages", s.projectOfMessage
				copiedProjectExec(t, database.Pool, `insert into messages(id,issue_key,author,body) values ($1::uuid,'ACME-1','{}','A message')`, item)
			case "check_result":
				table, resolver = "check_results", s.projectOfCheckResult
				copiedProjectExec(t, database.Pool, `insert into check_results(id,issue_key,check_issue_key,check_artifact_id,check_block_id,check_version,check_sha256,role,commit_sha,verdict,actor)
					values ($1::uuid,'ACME-1','BETA-1',$2::uuid,'check',1,'digest','tester',repeat('0',40),'pass','{}')`, item, document)
			case "artifact":
				table, id, resolver = "artifacts", document, s.projectOfArtifact
			}
			read := func(t *testing.T, target, sees, want string, private bool) {
				t.Helper()
				r := httptest.NewRequest("POST", "/", nil)
				r.SetPathValue("id", target)
				ctx := store.WithViewer(t.Context(), model.Viewer{Open: false, Sees: []string{sees}, AnyPrivate: true})
				project, hidden, err := resolver(ctx, database.Pool, r)
				if err != nil || project != want || hidden != private {
					t.Fatalf("resolve %s as %s: (%q,%v,%v), want (%q,%v,nil)", target, sees, project, hidden, err, want, private)
				}
			}
			setCopy := func(t *testing.T, project any) {
				t.Helper()
				copiedProjectExec(t, database.Pool, "alter table "+table+" disable trigger user")
				copiedProjectExec(t, database.Pool, "update "+table+" set rule_project=$1 where id=$2::uuid", project, id)
				copiedProjectExec(t, database.Pool, "alter table "+table+" enable trigger user")
			}
			t.Run("a_copy_decides", func(t *testing.T) {
				setCopy(t, "BETA")
				read(t, id, "BETA", "BETA", true)
				read(t, id, "ACME", "", false)
			})
			t.Run("an_empty_copy_falls_back_to_the_join", func(t *testing.T) {
				setCopy(t, nil)
				want, private := "ACME", false
				if kind == "artifact" {
					want, private = "BETA", true
				}
				read(t, id, want, want, private)
				other := "BETA"
				if want == other {
					other = "ACME"
				}
				read(t, id, other, "", false)
			})
			t.Run("reading_off_ignores_a_stale_copy", func(t *testing.T) {
				setCopy(t, "BETA")
				copiedProjectExec(t, database.Pool, `update rule_project_reading set reading=false`)
				want, private := "ACME", false
				if kind == "artifact" {
					want, private = "BETA", true
				}
				read(t, id, want, want, private)
				copiedProjectExec(t, database.Pool, `update rule_project_reading set reading=true`)
			})
			if kind == "ask" || kind == "comment" {
				t.Run("a_document_owned_row_keeps_its_documents_project", func(t *testing.T) {
					copiedProjectExec(t, database.Pool, "update "+table+" set issue_key=null,artifact_id=$1::uuid where id=$2::uuid", document, id)
					for _, project := range []any{nil, "ACME"} {
						setCopy(t, project)
						read(t, id, "BETA", "BETA", true)
						read(t, id, "ACME", "", false)
					}
				})
			}
			if kind == "artifact" {
				t.Run("projectOfArtifact_keeps_the_documents_project", func(t *testing.T) {
					for _, project := range []any{nil, "ACME"} {
						setCopy(t, project)
						read(t, id, "BETA", "BETA", true)
						read(t, id, "ACME", "", false)
					}
				})
			}
			t.Run("a_missing_or_malformed_target_is_no_project", func(t *testing.T) {
				read(t, "00000000-0000-4000-8000-000000000099", "ACME", "", false)
				read(t, "not-a-uuid", "ACME", "", false)
			})
		})
	}
}
