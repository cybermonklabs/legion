package upkeep_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/upkeep"
)

func TestEveryWriteOfAnUpkeepInputHasASource(t *testing.T) {
	t.Parallel()
	for _, v := range []int{1, 2} {
		t.Run(fmt.Sprintf("v%d routes", v), func(t *testing.T) {
			var buf bytes.Buffer
			must(t, api.WriteRouteIndex(&buf, v))
			type route struct{ Method, Path string }
			var index struct{ Routes, Items []route }
			must(t, json.Unmarshal(buf.Bytes(), &index))
			known := make(map[string]bool)
			for _, list := range []string{noUpkeepInputWrites[v], upkeepInputWrites[v]} {
				for _, row := range strings.Split(strings.TrimSpace(list), "\n") {
					row, _, _ = strings.Cut(row, " #")
					if known[row] {
						t.Errorf("duplicate route inventory entry: %s", row)
					}
					known[row] = true
				}
			}
			for _, r := range append(index.Routes, index.Items...) {
				if r.Method == http.MethodGet || r.Method == http.MethodHead {
					continue
				}
				path := strings.TrimPrefix(r.Path, fmt.Sprintf("/api/v%d", v))
				key := r.Method + " " + path
				if !known[key] {
					t.Errorf("unclassified write route: %s", key)
				}
				delete(known, key)
			}
			for key := range known {
				t.Errorf("the inventory names a route no longer served: %s", key)
			}
		})
	}

	f := openFixture(t, true)
	reimport := serveArchitecture(t, f)
	installWriteWitness(t, f)
	sources := make(map[string][]string)
	for version, list := range upkeepInputWrites {
		for _, row := range strings.Split(strings.TrimSpace(list), "\n") {
			route, marks, _ := strings.Cut(row, " # ")
			method, path, _ := strings.Cut(route, " ")
			pattern := fmt.Sprintf("%s /api/v%d%s", method, version, path)
			for _, mark := range strings.Split(marks, ", ") {
				name, _, _ := strings.Cut(mark, " ")
				sources[pattern] = append(sources[pattern], name)
			}
		}
	}
	checked := map[string]bool{}
	var witnessed string
	router, recording := f.handler, false
	f.handler = http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		router.ServeHTTP(response, request)
		if recording {
			checked[request.Pattern] = true
			witnessed = request.Pattern
		}
	})
	var issue model.Issue
	check := func(label string, required []string, call func()) {
		t.Helper()
		t.Run(label, func(t *testing.T) {
			exec(t, f.Pool, `truncate test_upkeep_writes`)
			last := number(t, f, `select coalesce(max(id),0) from search_upkeep_marks where source=any($1)`, upkeep.OwnSources)
			witnessed = ""
			recording = true
			defer func() { recording = false }()
			call()
			assertWriteMarks(t, f, last, required, sources[witnessed])
		})
	}
	check("create issue and primary artifact", []string{"issue_text", "document_version"}, func() {
		issue = f.create(t, "Inventory issue", "The initial paragraph.")
	})
	check("title update", []string{"issue_text"}, func() {
		f.title(t, issue.Key, "Inventory issue with a new title")
	})
	check("same title update", nil, func() {
		f.title(t, issue.Key, "Inventory issue with a new title")
	})
	check("primary upload", []string{"issue_text", "document_version"}, func() {
		f.upload(t, issue.Key, "spec.md", "A replacement paragraph.")
	})
	base := "/api/v1/artifacts/" + issue.PrimaryArtifactID
	check("primary edit", []string{"issue_text", "document_version"}, func() {
		f.request(t, http.MethodPost, base+"/edits", map[string]any{"ops": []map[string]string{
			{"op": "replace", "find": "A replacement paragraph.", "with": "A published edit."},
		}}, http.StatusOK)
	})
	check("named version", []string{"issue_text", "document_version"}, func() {
		f.named(t, issue)
	})
	f.makeDocumentUnloadable(t, issue.PrimaryArtifactID)
	check("primary rebuild", []string{"issue_text", "document_version"}, func() {
		f.request(t, http.MethodPost, base+"/rebuild", map[string]string{"markdown": "Rebuilt primary text."}, http.StatusOK)
	})
	check("agent file upload", []string{"document_version"}, func() {
		f.agentUpload(t, "/api/v1/agents/01a1058e-f14f-7684-87eb-3dc885955551/artifacts")
	})
	f.upload(t, issue.Key, "verification.md", ":::check{#audit surface=\"cli\" run=\"go test\"}\nCheck the inventory.\n:::\n")
	check("check result", []string{"result"}, func() {
		f.request(t, http.MethodPost, "/api/v1/issues/"+issue.Key+"/results", map[string]string{
			"check": "audit", "verdict": "pass", "commit": strings.Repeat("a", 40), "surface": "cli",
			"negative_control": "Deleted the inventory's route list and saw the run fail.",
		}, http.StatusCreated)
	})
	for _, version := range []int{1, 2} {
		prefix := fmt.Sprintf("/api/v%d", version)
		from := strings.Repeat("a", 40)
		to := strings.Repeat(fmt.Sprint(version+2), 40)
		exec(t, f.Pool, `insert into pull_request_heads (repo, number, head_sha, state, issue_key)
			values ('example/repo', $1, $2, 'open', $3)`, 70+version, to, issue.Key)
		exec(t, f.Pool, `insert into pull_request_former_heads (repo, number, head_sha)
			values ('example/repo', $1, $2)`, 70+version, from)
		path := prefix + "/issues/" + issue.Key + "/result-carries"
		input := map[string]string{
			"check": "audit", "commit": to, "carried_from": from, "reason": "Only unrelated text changed.",
		}
		const resultCount = `select count(*) from check_results where issue_key=$1`
		const resultEventCount = `select count(*) from events where issue_key=$1 and type='result.recorded'`
		results := number(t, f, resultCount, issue.Key)
		resultEvents := number(t, f, resultEventCount, issue.Key)
		check(prefix+" carried check result dry run", nil, func() {
			f.request(t, http.MethodPost, path+"/dry-run", input, http.StatusOK)
			if writes := number(t, f, `select count(*) from test_upkeep_writes`); writes != 0 {
				t.Fatalf("the carry preview wrote %d upkeep input rows, want none", writes)
			}
			if got := number(t, f, resultCount, issue.Key); got != results {
				t.Fatalf("the carry preview left %d results, want %d", got, results)
			}
			if got := number(t, f, resultEventCount, issue.Key); got != resultEvents {
				t.Fatalf("the carry preview left %d result events, want %d", got, resultEvents)
			}
		})
		check(prefix+" carried check result", []string{"result"}, func() {
			f.request(t, http.MethodPost, path, input, http.StatusCreated)
			if got := number(t, f, resultCount, issue.Key); got != results+1 {
				t.Fatalf("the carry left %d results, want %d", got, results+1)
			}
			if got := number(t, f, `select count(*) from check_results
				where issue_key=$1 and check_block_id='audit' and commit_sha=$2 and carried_from=$3 and verdict='pass'`,
				issue.Key, to, from); got != 1 {
				t.Fatalf("the carry stored %d passes from %s at %s, want one", got, from, to)
			}
		})
	}
	check("handoff", []string{"handoff"}, func() {
		f.request(t, http.MethodPost, "/api/v1/issues/"+issue.Key+"/handoffs/implement", map[string]any{
			"actor": map[string]string{"kind": "session", "id": "inventory-worker"}, "body": `{"what":"Finished"}`,
		}, http.StatusCreated)
	})
	const arch = "/api/v1/projects/UP/architecture-sources/example/repo"
	f.request(t, http.MethodPut, arch, map[string]string{"branch": "main"}, http.StatusOK)
	check("component import", []string{"component"}, func() {
		f.request(t, http.MethodPost, arch+"/sync", nil, http.StatusOK)
	})
	reimport()
	check("component replacement", []string{"component"}, func() {
		f.request(t, http.MethodPost, arch+"/sync", nil, http.StatusOK)
	})
	check("component removal", []string{"component"}, func() {
		f.request(t, http.MethodDelete, arch, nil, http.StatusNoContent)
	})
	for _, path := range []string{"/api/v1/projects/UP/architecture-sources/sync", "/api/v1/projects/UP/architecture-source/sync"} {
		f.request(t, http.MethodPut, arch, map[string]string{"branch": "main"}, http.StatusOK)
		check(path, []string{"component"}, func() { f.request(t, http.MethodPost, path, nil, http.StatusOK) })
		f.request(t, http.MethodDelete, arch, nil, http.StatusNoContent)
	}
	for _, version := range []int{1, 2} {
		prefix := fmt.Sprintf("/api/v%d", version)
		project := prefix + "/projects/UP"
		issuePath := prefix + "/issues/" + issue.Key
		check("project document upload "+prefix, []string{"document_version"}, func() {
			f.request(t, http.MethodPost, project+"/artifacts", map[string]string{
				"name": fmt.Sprintf("inventory-v%d.md", version), "content": "Project document.",
			}, http.StatusCreated)
		})
		for _, post := range []struct {
			kind refs.ItemKind
			path string
		}{{refs.ItemComment, issuePath + "/comments"}, {refs.ItemMessage, issuePath + "/messages"}} {
			var created struct{ ID string }
			must(t, json.Unmarshal(f.request(t, http.MethodPost, post.path, map[string]string{"body": "Its window must go."}, http.StatusCreated), &created))
			tx := begin(t, f, pgx.ReadCommitted)
			written, err := refs.WriteItemWindows(t.Context(), tx, post.kind, created.ID)
			must(t, err)
			if !written {
				t.Fatalf("%s %s did not produce a window", post.kind, created.ID)
			}
			must(t, tx.Commit(t.Context()))
			check(fmt.Sprintf("remove %s window %s", post.kind, prefix), []string{post.kind.WindowKind()}, func() {
				f.request(t, http.MethodDelete, prefix+"/"+string(post.kind)+"s/"+created.ID, nil, http.StatusOK)
			})
		}
	}
	specSlug := textAt(t, f, `select slug from artifacts where id=$1`, issue.PrimaryArtifactID)
	projectSlug := textAt(t, f, `select slug from artifacts where project_key='UP' and name='inventory-v1.md'`)
	for _, target := range []struct {
		path, body string
		marks      []string
	}{
		{"/api/v1/issues/" + issue.Key + "/artifacts/" + specSlug, "Rebuilt primary text.", []string{"document_version", "issue_text"}},
		{"/api/v1/projects/UP/artifacts/" + projectSlug, "Project document.", []string{"document_version"}},
	} {
		check(target.path+"/edits", target.marks, func() {
			f.request(t, http.MethodPost, target.path+"/edits", map[string]any{"ops": []map[string]string{
				{"op": "replace", "find": target.body, "with": "Document body edited through its slug."},
			}}, http.StatusOK)
		})
		check(target.path+"/versions", target.marks, func() {
			f.request(t, http.MethodPost, target.path+"/versions", map[string]string{"summary": "Named through its slug"}, http.StatusCreated)
		})
	}
	var issueV2 model.Issue
	check("v2 issue creation", []string{"issue_text", "document_version"}, func() {
		data := f.request(t, http.MethodPost, "/api/v2/issues", map[string]any{"project": "UP", "title": "Version two", "spec": "Its v2 specification.", "force": true}, http.StatusCreated)
		must(t, json.Unmarshal(data, &issueV2))
		if issueV2.Key == "" {
			t.Fatalf("v2 response has no issue key: %s", data)
		}
	})
	v2Issue := "/api/v2/issues/" + issueV2.Key
	v2Doc := "/api/v2/artifacts/" + issueV2.PrimaryArtifactID
	check("v2 issue title", []string{"issue_text"}, func() {
		f.request(t, http.MethodPatch, v2Issue, map[string]string{"title": "Version two renamed"}, http.StatusOK)
	})
	const reversalRun = "d81575a5-df3c-41e1-988e-dde8f4b8a25b"
	exec(t, f.Pool, `insert into going_runs (id, author_login, words, level, mode, state, finished_at)
		values ($1::uuid, 'alice', 'Restore the issue title', 'standard', 'ask', 'done', now())`, reversalRun)
	exec(t, f.Pool, `insert into going_plans (run_id, plan, step, state, summary, version, proposal)
		values ($1::uuid, 1, 1, 'done', 'Restore the issue title', 'inventory', '{}'::jsonb)`, reversalRun)
	exec(t, f.Pool, `insert into going_plan_rows (run_id, plan, row, change, needs, state, shown)
		values ($1::uuid, 1, 0, '{"tool":"dispatch_issue_update","class":"field","arguments":{}}'::json,
			'{}'::integer[], 'done', '{}'::json)`, reversalRun)
	exec(t, f.Pool, `insert into going_plan_landings (run_id, plan, row, step, call, answer, effect)
		select $1::uuid, 1, 0, 2, 1, '{"status":200}'::jsonb,
			jsonb_build_object('kind', 'field', 'item', key, 'fields', jsonb_build_array('title'),
				'before', jsonb_build_object('title', 'Version two'),
				'after', jsonb_build_object('title', title), 'sequence', last_seq)
		from issues where key=$2`, reversalRun, issueV2.Key)
	check("v2 command title reversal", []string{"issue_text"}, func() {
		var receipt struct {
			Lines []struct {
				Fields []struct {
					Field string
					OK    bool
				}
			}
		}
		req := request(t, http.MethodPut, "/api/v2/going-runs/"+reversalRun+"/reversal", nil)
		req.Body = http.NoBody
		response := httptest.NewRecorder()
		f.handler.ServeHTTP(response, req)
		must(t, json.Unmarshal(answered(t, response, http.StatusOK), &receipt))
		if len(receipt.Lines) != 1 || len(receipt.Lines[0].Fields) != 1 ||
			receipt.Lines[0].Fields[0].Field != "title" || !receipt.Lines[0].Fields[0].OK {
			t.Fatalf("the reversal did not restore its title field: %+v", receipt)
		}
		if title := textAt(t, f, `select title from issues where key=$1`, issueV2.Key); title != "Version two" {
			t.Fatalf("the reversed title = %q, want Version two", title)
		}
	})
	check("v2 primary upload", []string{"issue_text", "document_version"}, func() {
		f.request(t, http.MethodPost, v2Issue+"/artifacts", map[string]string{"name": "spec.md", "content": "Version two replacement."}, http.StatusCreated)
	})
	check("v2 primary edit", []string{"issue_text", "document_version"}, func() {
		f.request(t, http.MethodPost, v2Doc+"/edits", map[string]any{"ops": []map[string]string{
			{"op": "replace", "find": "Version two replacement.", "with": "Version two edited."},
		}}, http.StatusOK)
	})
	check("v2 named version", []string{"issue_text", "document_version"}, func() {
		f.request(t, http.MethodPost, v2Doc+"/versions", map[string]string{"summary": "Version two checkpoint"}, http.StatusCreated)
	})
	f.makeDocumentUnloadable(t, issueV2.PrimaryArtifactID)
	check("v2 primary rebuild", []string{"issue_text", "document_version"}, func() {
		f.request(t, http.MethodPost, v2Doc+"/rebuilds", map[string]string{"markdown": "Version two repaired."}, http.StatusOK)
	})
	for _, version := range []int{1, 2} {
		prefix := fmt.Sprintf("/api/v%d", version)
		var document struct{ Artifact model.Artifact }
		must(t, json.Unmarshal(f.request(t, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts",
			map[string]string{"name": fmt.Sprintf("written-v%d.md", version), "content": "Before the pending edit."},
			http.StatusCreated), &document))
		id := document.Artifact.ID
		path := prefix + "/artifacts/" + id
		const versionCount = `select count(*) from artifact_versions where artifact_id=$1`
		const pendingCount = `select count(*) from doc_settlements_pending where artifact_id=$1`
		versions := number(t, f, versionCount, id)
		func() {
			tx := begin(t, f, pgx.ReadCommitted)
			ctx, ledger := f.documents.Join(t.Context(), tx)
			defer ledger.Discard()
			_, err := f.documents.ReplaceText(ctx, id, "An edit left pending across the refusals.", model.Actor{Kind: "user", ID: "alice"}, nil)
			must(t, err)
			must(t, ledger.Commit(t.Context()))
		}()
		unchanged := func(t *testing.T, refused string) {
			t.Helper()
			if got, pending := number(t, f, versionCount, id), number(t, f, pendingCount, id); got != versions || pending != 1 {
				t.Fatalf("%s left %d versions and %d pending settlements, want %d and 1", refused, got, pending, versions)
			}
		}
		unchanged(t, "the pending edit")
		check(prefix+" delete of a written document is refused", nil, func() {
			body := f.request(t, http.MethodDelete, path, nil, http.StatusConflict)
			if !strings.Contains(string(body), "ARTIFACT_NOT_UNTOUCHED") {
				t.Fatalf("the delete answered %s, want ARTIFACT_NOT_UNTOUCHED", body)
			}
			unchanged(t, "the refused delete")
		})
		check(prefix+" restore is refused", nil, func() {
			body := f.request(t, http.MethodPost, path+"/restores", nil, http.StatusConflict)
			if !strings.Contains(string(body), "RESTORE_NOT_AVAILABLE") {
				t.Fatalf("the restore answered %s, want RESTORE_NOT_AVAILABLE", body)
			}
			unchanged(t, "the refused restore")
		})
		var untouched struct{ Artifact model.Artifact }
		must(t, json.Unmarshal(f.request(t, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts",
			map[string]string{"name": fmt.Sprintf("untouched-v%d.md", version)}, http.StatusCreated), &untouched))
		check(prefix+" removal of an untouched document", []string{"document_version"}, func() {
			f.request(t, http.MethodDelete, prefix+"/artifacts/"+untouched.Artifact.ID, nil, http.StatusNoContent)
			if got := number(t, f, versionCount, untouched.Artifact.ID); got != 0 {
				t.Fatalf("the removal left %d versions, want none", got)
			}
		})
	}
	for _, row := range []struct {
		api, original string
		issue         model.Issue
	}{
		{"/api/v1", "Document body edited through its slug.", issue},
		{"/api/v2", "Version two repaired.", issueV2},
	} {
		var comment model.Comment
		check(row.api+" make a suggestion", nil, func() {
			body := f.request(t, http.MethodPost, row.api+"/issues/"+row.issue.Key+"/comments", map[string]any{
				"body":       "Replace these words.",
				"anchor":     map[string]string{"artifact": "spec", "quote": row.original},
				"suggestion": map[string]string{"replace_with": "The accepted suggestion."},
			}, http.StatusCreated)
			must(t, json.Unmarshal(body, &comment))
		})
		check(row.api+" accept a suggestion", []string{"document_version", "issue_text"}, func() {
			if row.api == "/api/v1" {
				f.request(t, http.MethodPost, row.api+"/comments/"+comment.ID+"/accept", nil, http.StatusOK)
			} else {
				f.request(t, http.MethodPut, row.api+"/comments/"+comment.ID+"/state", map[string]string{"state": "accepted"}, http.StatusOK)
			}
		})
		pending := f.insertedComment(t, row.api, row.issue, "accepted ")
		check(row.api+" delete the pending insert and settle its removal", []string{"document_version", "issue_text"}, func() {
			f.request(t, http.MethodDelete, row.api+"/comments/"+pending, nil, http.StatusOK)
		})
	}
	check("v2 agent upload", []string{"document_version"}, func() {
		f.agentUpload(t, "/api/v2/agents/01a1058e-f14f-7684-87eb-3dc885955551/artifacts")
	})
	check("v2 check result", []string{"result"}, func() {
		f.request(t, http.MethodPost, "/api/v2/issues/"+issue.Key+"/results", map[string]string{
			"check": "audit", "verdict": "pass", "commit": strings.Repeat("b", 40), "surface": "cli",
			"negative_control": "Deleted the inventory's route list and saw the run fail.",
		}, http.StatusCreated)
	})
	check("v2 handoff", []string{"handoff"}, func() {
		f.request(t, http.MethodPost, v2Issue+"/handoffs", map[string]any{
			"phase": "implement", "actor": map[string]string{"kind": "session", "id": "inventory-worker"}, "body": `{"what":"Finished v2"}`,
		}, http.StatusCreated)
	})
	f.request(t, http.MethodPut, arch, map[string]string{"branch": "main"}, http.StatusOK)
	check("v2 architecture sync", []string{"component"}, func() {
		f.request(t, http.MethodPost, "/api/v2/projects/UP/architecture-syncs", map[string]any{"repos": []string{"example/repo"}}, http.StatusOK)
	})
	check("v2 architecture source removal", []string{"component"}, func() {
		f.request(t, http.MethodDelete, "/api/v2/projects/UP/architecture-sources/example/repo", nil, http.StatusNoContent)
	})
	for _, version := range []int{1, 2} {
		prefix := fmt.Sprintf("/api/v%d", version)
		projectDocumentID := textAt(t, f, `select id::text from artifacts where project_key='UP' and name=$1`,
			fmt.Sprintf("inventory-v%d.md", version))
		projectDocument := prefix + "/artifacts/" + projectDocumentID
		check(prefix+" standalone document comment", nil, func() {
			f.request(t, http.MethodPost, projectDocument+"/comments", map[string]string{"body": "A comment on a standalone document."}, http.StatusCreated)
		})
		var documentAsk model.Ask
		check(prefix+" standalone document ask", nil, func() {
			data := f.request(t, http.MethodPost, projectDocument+"/asks", map[string]string{"question": "How should this document change?"}, http.StatusCreated)
			must(t, json.Unmarshal(data, &documentAsk))
		})
		for _, row := range []struct {
			suffix, state string
			input         map[string]any
		}{
			{"answer", "answered", map[string]any{"text": "Keep it.", "expected_edited_at": nil}},
			{"decline", "declined", map[string]any{"reason": "Not mine to decide."}},
			{"resolve", "resolved", map[string]any{"reason": "No change needed."}},
		} {
			ask := documentAsk
			if row.suffix != "answer" {
				check(prefix+" open issue ask to "+row.suffix, nil, func() {
					data := f.request(t, http.MethodPost, prefix+"/issues/"+issue.Key+"/asks",
						map[string]string{"question": "A new question to " + row.suffix + "?"}, http.StatusCreated)
					must(t, json.Unmarshal(data, &ask))
				})
			}
			check(prefix+" "+row.suffix+" an ask", nil, func() {
				method := http.MethodPost
				path := prefix + "/asks/" + ask.ID + "/" + row.suffix
				if version == 2 {
					method = http.MethodPut
					path = prefix + "/asks/" + ask.ID + "/state"
					row.input["state"] = row.state
				} else if row.suffix == "resolve" {
					row.input["kind"] = row.state
				}
				f.request(t, method, path, row.input, http.StatusOK)
			})
		}
	}
	recordingHandler := f.handler
	outage := outageWriter(t, f)
	router = f.handler
	f.handler = recordingHandler
	check("v2 outage creates issue, spec and comment", []string{"issue_text", "document_version"}, func() {
		outage(t, map[string]any{
			"action": "join", "item": 1, "effect": 1, "kind": "step",
			"subject": "UP-1/upkeep", "episode": 1, "last_error": "launch refused",
		})
	})
	check("v2 outage adds another comment", nil, func() {
		outage(t, map[string]any{
			"action": "join", "item": 1, "effect": 2, "kind": "step",
			"subject": "UP-2/upkeep", "episode": 2, "last_error": "another launch refused",
		})
	})
	for pattern := range sources {
		if !checked[pattern] {
			t.Errorf("no transaction witness for %s", pattern)
		}
	}
	w, _ := f.worker(t)
	must(t, w.Activate(t.Context()))
	drain(t, w, f)
	requireNoMarkLeft(t, f)
}

func installWriteWitness(t *testing.T, f *fixture) {
	t.Helper()
	exec(t, f.Pool, `create table test_upkeep_writes (xid xid8, rel text, op text, before_row jsonb, after_row jsonb);
		create function test_upkeep_record_write() returns trigger language plpgsql as $$ begin
			insert into test_upkeep_writes values (pg_current_xact_id(), tg_table_name, tg_op, to_jsonb(old), to_jsonb(new));
			return null;
		end $$`)
	for _, table := range []string{"issues", "artifacts", "artifact_versions", "components", "check_results", "handoffs", "embeddings", "embedding_queue"} {
		exec(t, f.Pool, `create trigger zz_test_upkeep_writes after insert or update or delete on `+table+`
			for each row execute function test_upkeep_record_write()`)
	}
}

type inventoryMark struct{ xid, source, kind, key, version, direction string }

func assertWriteMarks(t *testing.T, f *fixture, last int, required, allowed []string) {
	t.Helper()
	const expected = `with rows as (
		select xid, rel, op, before_row, after_row, coalesce(after_row,before_row) as row
		from test_upkeep_writes
	), numeric as (
		select xid, 'count' source,
			case rel when 'artifact_versions' then 'document_version' when 'components' then 'component'
			when 'check_results' then 'result' when 'handoffs' then 'handoff' end as kind,
			op as direction, count(*) as n
		from rows where rel in ('artifact_versions','components','check_results','handoffs') and op in ('INSERT','DELETE')
		group by 1,2,3,4
	), texts as (
		select xid, row->>'key' as key, case when op='UPDATE' then coalesce((
			select v.id::text from artifacts a join artifact_versions v on v.artifact_id=a.id
			where a.is_primary and a.issue_key=rows.row->>'key' order by v.number desc limit 1
		), '') else '' end as version from rows where rel='issues' and
			(op in ('INSERT','DELETE') or before_row->>'title' is distinct from after_row->>'title')
		union all select xid, row->>'issue_key', '' from rows where rel='artifacts' and op='INSERT' and row->>'is_primary'='true'
		union all select w.xid, a.issue_key, w.row->>'id' from rows w
		join artifacts a on a.id=(w.row->>'artifact_id')::uuid and a.is_primary
		where w.rel='artifact_versions' and w.op='INSERT'
	), windows as (
		select xid, row->>'kind' as kind, jsonb_build_array('',false,(row->>'dead')::boolean)::text as key, op, count(*) as n
		from rows where rel='embedding_queue' and op='DELETE' and row->>'text_snapshot' ~ '[^[:space:]]'
		group by 1,2,3,4
	)
	select xid::text,source,kind,'' as key,'' as version,direction,n from numeric
	union all select xid::text,'issue_text','',key,version,'',count(*) from texts group by xid,key,version
	union all select xid::text,'window',kind,key,'',op,n from windows`
	const actual = `select xid::text,source,
		case when source in ('count','window') then coalesce(kind,'') else '' end as kind,
		case when source='count' then '' else coalesce(key,'') end as key,coalesce(version_id::text,'') as version,
		case when items>0 then 'INSERT' when items<0 then 'DELETE' else '' end as direction,
		coalesce(sum(abs(items)),count(*)) as n
		from search_upkeep_marks where source=any($1) and id>$2 group by 1,2,3,4,5,6`
	read := func(sql string, args ...any) map[inventoryMark]int {
		t.Helper()
		rows, err := f.Pool.Query(t.Context(), sql, args...)
		must(t, err)
		defer rows.Close()
		out := map[inventoryMark]int{}
		for rows.Next() {
			var m inventoryMark
			var n int
			must(t, rows.Scan(&m.xid, &m.source, &m.kind, &m.key, &m.version, &m.direction, &n))
			out[m] += n
		}
		must(t, rows.Err())
		return out
	}
	got := read(actual, upkeep.OwnSources, last)
	want := read(expected)
	for mark, n := range want {
		if count := got[mark]; count != n {
			t.Errorf("%+v: %d marks for %d source rows", mark, count, n)
		}
	}
	seen := []string{}
	for mark, n := range got {
		if _, expected := want[mark]; !expected {
			t.Errorf("%+v: %d marks with no source write", mark, n)
		}
		source := mark.source
		if source == "count" {
			source = mark.kind
		}
		if !slices.Contains(allowed, source) {
			t.Errorf("the route does not declare source %q: %+v", source, mark)
		}
		if mark.kind != "" {
			seen = append(seen, mark.kind)
		} else {
			seen = append(seen, mark.source)
		}
	}
	for _, source := range required {
		if !slices.Contains(seen, source) {
			t.Errorf("the request did not exercise source %q", source)
		}
	}
}

var upkeepInputWrites = map[int]string{
	1: `POST /issues # issue_text, document_version
PATCH /issues/{key} # issue_text
POST /issues/{key}/artifacts # document_version, issue_text for the primary document
POST /projects/{key}/artifacts # document_version
POST /agents/{session_id}/artifacts # document_version
POST /artifacts/{id}/edits # document_version, issue_text for the primary document
POST /issues/{key}/artifacts/{slug}/edits # document_version, issue_text for the primary document
POST /projects/{key}/artifacts/{slug}/edits # document_version
POST /artifacts/{id}/versions # document_version, issue_text for the primary document
POST /issues/{key}/artifacts/{slug}/versions # document_version, issue_text for the primary document
POST /projects/{key}/artifacts/{slug}/versions # document_version
POST /artifacts/{id}/rebuild # document_version, issue_text for the primary document
DELETE /artifacts/{id} # document_version of the untouched document's one version
POST /issues/{key}/results # result
POST /issues/{key}/result-carries # result
POST /issues/{key}/handoffs/{phase} # handoff
POST /projects/{key}/architecture-sources/{owner}/{repo}/sync # component
POST /projects/{key}/architecture-sources/sync # component
POST /projects/{key}/architecture-source/sync # component
DELETE /projects/{key}/architecture-sources/{owner}/{repo} # component
DELETE /comments/{id} # window, document_version, issue_text if a pending insert is removed
DELETE /messages/{id} # window
POST /issues/{key}/comments # document_version, issue_text if it settles a primary document
POST /artifacts/{id}/comments # document_version if it settles a suggestion
POST /comments/{id}/accept # document_version, issue_text for the primary document
POST /issues/{key}/asks # document_version, issue_text if it settles a primary document
POST /artifacts/{id}/asks # document_version if it settles a document
POST /asks/{id}/answer # document_version, issue_text if it settles a primary document
POST /asks/{id}/decline # document_version, issue_text if it settles a primary document
POST /asks/{id}/resolve # document_version, issue_text if it settles a primary document`,
	2: `POST /issues # issue_text, document_version
POST /projects/{key}/legion-outages # issue_text, document_version
PATCH /issues/{key} # issue_text
POST /issues/{key}/artifacts # document_version, issue_text for the primary document
POST /projects/{key}/artifacts # document_version
POST /agents/{session_id}/artifacts # document_version
POST /artifacts/{id}/edits # document_version, issue_text for the primary document
POST /artifacts/{id}/versions # document_version, issue_text for the primary document
POST /artifacts/{id}/rebuilds # document_version, issue_text for the primary document
DELETE /artifacts/{id} # document_version of the untouched document's one version
POST /issues/{key}/results # result
POST /issues/{key}/result-carries # result
PUT /going-runs/{id}/reversal # issue_text, document_version if a close settles a pending document
POST /issues/{key}/handoffs # handoff
POST /projects/{key}/architecture-syncs # component
DELETE /projects/{key}/architecture-sources/{owner}/{repo} # component
DELETE /comments/{id} # window, document_version, issue_text if a pending insert is removed
DELETE /messages/{id} # window
POST /issues/{key}/comments # document_version, issue_text if it settles a primary document
POST /artifacts/{id}/comments # document_version if it settles a suggestion
PUT /comments/{id}/state # document_version, issue_text for accepting a suggestion
POST /issues/{key}/asks # document_version, issue_text if it settles a primary document
POST /artifacts/{id}/asks # document_version if it settles a document
PUT /asks/{id}/state # document_version, issue_text if it settles a primary document`,
}

var noUpkeepInputWrites = map[int]string{
	1: `POST /agents/{session_id}/interrupts
POST /agents/{session_id}/messages
POST /artifacts/{id}/restores
PATCH /artifacts/{id}
POST /artifacts/{id}/approval-requests
POST /artifacts/{id}/blocks/{block_id}/keep
POST /artifacts/{id}/plan-reviews
POST /artifacts/{id}/reviews
POST /artifacts/{id}/versions/{number}/reviews
DELETE /artifacts/{id}/subscribers/{session_id}
PUT /asks/{id}/agreement
PUT /asks/{id}/asked-of
PUT /asks/{id}/followers/{session_id}
DELETE /asks/{id}/followers/{session_id}
PATCH /asks/{id}
POST /asks/{id}/rewrites
POST /asks/{id}/instructed-rewrites
POST /broadcasts
POST /comments/{id}/deliveries
PUT /comments/{id}/followers/{session_id}
DELETE /comments/{id}/followers/{session_id}
PATCH /comments/{id}
POST /comments/{id}/reject
POST /comments/{id}/reopen
POST /comments/{id}/reply
POST /comments/{id}/resolve
POST /credential-grants/{id}/revoke
POST /credential-requests/machine-lookup
POST /credential-requests/{id}/approve
POST /credential-requests/{id}/deny
POST /credential-requests/{id}/dismiss
POST /definitions
POST /delivery-rank # a read in one read-only transaction; it writes no row
POST /delivery/session-groups
DELETE /delivery/session-groups/{id}
PATCH /delivery/session-groups/{id}
POST /deploys
POST /issues/{key}/artifacts/{slug}/premortem-convert
PUT /issues/{key}/attestations/{generation}/{task}/{attester}/{place}
PUT /issues/{key}/pull-request-attestations/{generation}/{task}/{attester}/{place}/{owner}/{repo}/{number}
POST /issues/{key}/claim
DELETE /issues/{key}/claim
POST /issues/{key}/constraints
PUT /issues/{key}/design-gates
POST /issues/{key}/lenses
POST /issues/{key}/messages
POST /issues/{key}/nodes/{id}/findings
POST /issues/{key}/nodes/{id}/pointers
POST /issues/{key}/nodes/{id}/settle
POST /issues/{key}/nodes/{id}/state
PUT /issues/{key}/plans/{id}
POST /issues/{key}/results/dry-run
POST /issues/{key}/result-carries/dry-run
POST /issues/{key}/risks
PUT /issues/{key}/role-holders
POST /issues/{key}/status-change
POST /issues/{key}/status-writes
PUT /issues/{key}/steps/{id}
PUT /issues/{key}/steps/{id}/commit-set
PUT /issues/{key}/steps/{id}/experiment
PUT /issues/{key}/steps/{id}/rating
DELETE /issues/{key}/subscribers/{session_id}
POST /machine-logins/{id}/revoke
POST /markdown/file-round-trip
POST /markdown/round-trip
POST /me/agent-tokens
DELETE /me/agent-tokens/{id}
DELETE /me/github-account
PATCH /me/agent-tokens/{id}
PUT /me/agents/{session_id}/state
PUT /me/asks/{id}/snooze
DELETE /me/asks/{id}/snooze
PUT /me/documents/{id}/read
POST /me/inbox/dismiss
POST /me/inbox/dismiss-by-type
POST /me/inbox/read
POST /me/inbox/read-by-type
PUT /me/issues/{key}/state
POST /me/push-subscriptions
DELETE /me/push-subscriptions/{id}
PUT /me/threads/{id}/read
PUT /members/{email}
PATCH /messages/{id}
POST /messages/{id}/deliveries
POST /messages/{id}/deliveries/{attempt}/accept
POST /messages/{id}/reply
POST /priorities
DELETE /priorities/{id}
PATCH /priorities/{id}
POST /projects
PUT /projects/{key}/access
PUT /projects/{key}/access/persons/{email}
DELETE /projects/{key}/access/persons/{email}
PUT /projects/{key}/architecture-sources/{owner}/{repo}
PUT /projects/{key}/default-assignee
PUT /projects/{key}/default-repository
POST /projects/{key}/delivery-rank
PUT /projects/{key}/gated-steps
PUT /projects/{key}/proven-sessions
DELETE /projects/{key}/proven-sessions
POST /projects/{key}/related
PUT /projects/{key}/controller
DELETE /projects/{key}/legion/daemon
PUT /projects/{key}/legion/daemon
PUT /projects/{key}/privacy-state/acks/{store}
POST /projects/{key}/results
PUT /projects/{key}/spec-sources/{owner}/{repo}
DELETE /projects/{key}/spec-sources/{owner}/{repo}
POST /results/{id}/retract
POST /search-records/{id}/opened-hits
PUT /settings/delivery
PUT /settings/new-issue
DELETE /settings/new-issue
POST /signins/{id}/revoke`,
	2: `POST /agents/{session_id}/interrupts
POST /agents/{session_id}/messages
POST /artifacts/{id}/restores
PATCH /artifacts/{id}
POST /artifacts/{id}/approval-requests
POST /artifacts/{id}/plan-reviews
POST /artifacts/{id}/reviews
DELETE /artifacts/{id}/subscribers/{session_id}
PUT /asks/{id}/followers/{session_id}
DELETE /asks/{id}/followers/{session_id}
PATCH /asks/{id}
POST /asks/{id}/rewrites
POST /asks/{id}/instructed-rewrites
POST /broadcasts
PUT /comments/{id}/body
POST /comments/{id}/deliveries
PATCH /comments/{id}
POST /comments/{id}/replies
DELETE /credential-grants/{id}
PUT /credential-requests/{id}/state
POST /definitions
POST /delivery-rank # a read in one read-only transaction; it writes no row
POST /deploys
POST /going-requests
PUT /going-requests/{id}/cancellation
POST /going-runs # going_runs, going_run_grants and the run's graph interaction node
PUT /going-runs/{id}/plan-review
PUT /going-runs/{id}/state # going_runs and going_run_events
PUT /issues/{key}/attestations/{generation}/{task}/{attester}/{place}
PUT /issues/{key}/pull-request-attestations/{generation}/{task}/{attester}/{place}/{owner}/{repo}/{number}
PUT /issues/{key}/claim
DELETE /issues/{key}/claim
PUT /issues/{key}/decisions/{block_id}/state
POST /issues/{key}/lenses
POST /issues/{key}/messages
POST /issues/{key}/parent-approvals
PUT /issues/{key}/plans/{id}
POST /issues/{key}/results/dry-run
POST /issues/{key}/result-carries/dry-run
PUT /issues/{key}/role-holder-session-set
PUT /issues/{key}/role-holder-set
POST /issues/{key}/status-writes
PUT /issues/{key}/steps/{id}
PUT /issues/{key}/steps/{id}/commit-set
PUT /issues/{key}/steps/{id}/experiment
PUT /issues/{key}/steps/{id}/rating
DELETE /issues/{key}/subscribers/{session_id}
POST /machine-login-lookups
DELETE /machine-logins/{id}
POST /markdown-file-round-trips
POST /markdown-round-trips
POST /me/agent-tokens
DELETE /me/agent-tokens/{id}
DELETE /me/github-account
PATCH /me/agent-tokens/{id}
PATCH /me/marks
PATCH /me/marks/{kind}/{id}
POST /me/push-subscriptions
DELETE /me/push-subscriptions/{id}
DELETE /me/signins/{id}
PUT /members/{email}
PATCH /messages/{id}
POST /messages/{id}/deliveries
PUT /messages/{id}/deliveries/{attempt}/state
POST /messages/{id}/replies
POST /priorities
DELETE /priorities/{id}
PATCH /priorities/{id}
POST /projects
PATCH /projects/{key}
PUT /projects/{key}/access
PUT /projects/{key}/access/persons/{email}
DELETE /projects/{key}/access/persons/{email}
PUT /projects/{key}/architecture-sources/{owner}/{repo}
PUT /projects/{key}/controller
POST /projects/{key}/delivery-rank
PUT /projects/{key}/legion/daemon
DELETE /projects/{key}/legion/daemon
PUT /projects/{key}/privacy-state/acks/{store}
POST /projects/{key}/related-searches
PUT /results/{id}/state
POST /search-records/{id}/opened-hits
POST /session-groups
DELETE /session-groups/{id}
PATCH /session-groups/{id}
POST /session-moves
POST /session-moves/assign
POST /session-moves/consume
PUT /settings/delivery
PUT /settings/new-issue
DELETE /settings/new-issue`,
}
