//go:build testhooks

package sight_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/nodes"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/listenerwire"
)

func sightMadeAt(response *httptest.ResponseRecorder, path ...string) string {
	var decoded any
	if json.Unmarshal(response.Body.Bytes(), &decoded) != nil {
		return ""
	}
	for _, name := range path {
		object, _ := decoded.(map[string]any)
		decoded = object[name]
	}
	text, _ := decoded.(string)
	return text
}

func (w *sightWalk) verify() {
	w.t.Helper()
	visible, below := w.routed.visible.Key, w.routed.below.Key
	uploaded := w.send(sightCaller{login: "alice"}, sightWrite{step: "the visible issue's check", method: http.MethodPost, path: "/api/v1/issues/" + visible + "/artifacts",
		body: map[string]any{"name": "verification.md", "content": ":::check{#vk surface=\"cli\" run=\"go test ./...\" negative_control=\"Break it and watch it fail.\"}\nThe server answers a visible check.\n:::\n"}})
	document := sightMadeAt(uploaded, "artifact", "id")
	if document == "" {
		w.t.Errorf("seed the visible issue's check: %d %.400s", uploaded.Code, uploaded.Body.String())
		return
	}
	testserver.AwaitSettled(w.t, w.tour.Database, document)
	apitest.WriteHead(w.t, w.tour.Database, "acme/visible", 70, apitest.FormerB, "open", visible)
	if _, err := w.tour.Database.Pool.Exec(w.t.Context(), `insert into pull_request_former_heads (repo, number, head_sha, event_at) values ('acme/visible', 70, $1, now())`, apitest.HeadCommit); err != nil {
		w.t.Errorf("seed the former head of the visible issue's pull request: %v", err)
	}
	recorded := w.send(w.hiddenAgent, sightWrite{step: "a result of the visible check on the hidden child",
		method: http.MethodPost, path: "/api/v1/issues/" + below + "/results", body: apitest.ResultBody("vk", "pass", apitest.HeadCommit, map[string]any{"observed": "Seen in the run. Hidden words " + sightObserved})})
	if recorded.Code != http.StatusCreated {
		w.t.Errorf("seed a result of the visible check on the hidden child: %d %.400s", recorded.Code, recorded.Body.String())
	}
}

const sightObserved = "planted121observed"

func (w *sightWalk) unload(document string) {
	w.t.Helper()
	ctx := w.t.Context()
	if err := api.ServerDepsForTest(w.tour.Served).Docs.Evict(ctx, document); err != nil {
		w.t.Errorf("seed a closed document: %v", err)
	}
	pool := w.tour.Database.Pool
	if _, err := pool.Exec(ctx, `delete from doc_settlements_pending where artifact_id = $1::uuid`, document); err != nil {
		w.t.Errorf("seed a document that is owed no settlement: %v", err)
	}
	if spoiled, err := pool.Exec(ctx, `update doc_updates set update = '\xff'::bytea where artifact_id = $1::uuid`, document); err != nil || spoiled.RowsAffected() == 0 {
		w.t.Errorf("seed a document whose history does not load: %d rows, %v", spoiled.RowsAffected(), err)
	}
}

func (w *sightWalk) documents(writer sightCaller) {
	w.t.Helper()
	visible, spec, hidden, cited := w.routed.visible.Key, w.routed.visible.Document, w.f.HiddenSession, w.cited()
	cite := " It rests on dispatch://" + cited + "."
	trees := map[string]string{texttrees.Header: "1"}
	hiddenLens := ""
	if lenses := w.f.PlantedIDs["lens"]; len(lenses) > 0 {
		hiddenLens = lenses[0]
	}
	send := func(step, method, pattern, path string, body map[string]any, pair bool) *httptest.ResponseRecorder {
		w.t.Helper()
		sent := []string{cited, hidden}
		if pair {
			sent = append(sent, w.routed.above.Key, w.routed.below.Key, w.routed.waiting.Key, w.f.Hidden.Document, hiddenLens)
		}
		return w.try(writer, "", sightWrite{step: step, method: method, pattern: pattern, path: path, body: body, headers: trees, sent: sent, pair: pair})
	}
	ask := func(step, method, pattern, path string, body map[string]any) *httptest.ResponseRecorder {
		w.t.Helper()
		return send(step, method, pattern, path, body, false)
	}
	pair := func(step, method, pattern, path string, body map[string]any) *httptest.ResponseRecorder {
		w.t.Helper()
		return send(step, method, pattern, path, body, true)
	}
	settled := func(document string) {
		if document != "" {
			testserver.AwaitSettled(w.t, w.tour.Database, document)
		}
	}
	const post, put, patch, remove = http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete
	insert := map[string]any{"ops": []map[string]any{{"op": "insert", "after": "end", "markdown": "A line by " + writer.who + "." + cite}}}

	for _, v := range []string{"/api/v1", "/api/v2"} {
		first := v == "/api/v1"
		w.tour.Listener.Mu.Lock()
		w.tour.Listener.Interests[sightVisibleIssueFollower] = []string{contracts.DispatchIssueSubject(apitest.SightSeen, visible, ">")}
		w.tour.Listener.Mu.Unlock()
		on, short := v+"/issues/"+visible, writer.who+"-"+v[len("/api/"):]
		one := map[bool]string{true: "issue", false: "project"}
		for _, issues := range []bool{true, false} {
			owner, pattern, slug := on, v+"/issues/{key}", "note-"+short
			if !issues {
				owner, pattern, slug = v+"/projects/"+apitest.SightSeen, v+"/projects/{key}", "guide-"+short
			}
			what := one[issues]
			made := ask("a document of the visible "+what+" that cites a hidden issue", post, pattern+"/artifacts", owner+"/artifacts",
				map[string]any{"name": slug + ".md", "content": "# Note\n\nA word." + cite + "\n"})
			document := sightMadeAt(made, "artifact", "id")
			if named := sightMadeAt(made, "artifact", "slug"); named != "" {
				slug = named
			}
			if document == "" {
				continue
			}
			settled(document)
			at := v + "/artifacts/" + document
			if first {
				ask("the "+what+"'s document edited by its name", post, pattern+"/artifacts/{slug}/edits", owner+"/artifacts/"+slug+"/edits", insert)
				settled(document)
				ask("a version of the "+what+"'s document by its name", post, pattern+"/artifacts/{slug}/versions", owner+"/artifacts/"+slug+"/versions", map[string]any{"summary": "A version by name." + cite})
			}
			ask("the "+what+"'s document edited", post, v+"/artifacts/{id}/edits", at+"/edits", insert)
			settled(document)
			ask("a version of the "+what+"'s document", post, v+"/artifacts/{id}/versions", at+"/versions", map[string]any{"summary": "A version." + cite})
			if issues {
				empty := ask("an empty document", post, pattern+"/artifacts", owner+"/artifacts", map[string]any{"name": "empty-" + short})
				if made := sightMadeAt(empty, "artifact", "id"); made != "" {
					settled(made)
					ask("the empty document deleted", remove, v+"/artifacts/{id}", v+"/artifacts/"+made, nil)
					ask("the deleted document restored", post, v+"/artifacts/{id}/restores", v+"/artifacts/"+made+"/restores", map[string]any{})
				}
				w.unload(document)
				rebuild := map[bool]string{true: "/rebuild", false: "/rebuilds"}[first]
				ask("the issue's document rebuilt", post, v+"/artifacts/{id}"+rebuild, at+rebuild, map[string]any{})
				continue
			}
			ask("a remark on the "+what+"'s document", post, v+"/artifacts/{id}/comments", at+"/comments", map[string]any{"body": "A remark." + cite})
			ask("a question on the "+what+"'s document", post, v+"/artifacts/{id}/asks", at+"/asks", map[string]any{"question": "Which way, given dispatch://" + cited + "?"})
			w.try(writer, "", sightWrite{step: "the " + what + "'s document renamed", method: patch, pattern: v + "/artifacts/{id}", path: at,
				body: map[string]any{"name": slug + ", renamed.md"}, headers: trees, sent: []string{cited}, again: true})
			settled(document)
			w.tour.Listener.Mu.Lock()
			w.tour.Listener.Interests[sightVisibleDocumentFollower] = []string{contracts.DispatchDocumentSubject(apitest.SightSeen, slug, ">")}
			w.tour.Listener.Mu.Unlock()
			w.try(writer, "", sightWrite{step: "a hidden follower's end on the project's document", method: remove, pattern: "/api/v2/artifacts/{id}/subscribers/{session_id}",
				path: "/api/v2/artifacts/" + document + "/subscribers/" + sightVisibleDocumentFollower,
				twin: "/api/v2/artifacts/" + document + "/subscribers/" + sightNobodysFollower, headers: trees, sent: []string{cited}})
		}

		ask("the spec's approval asked for", post, v+"/artifacts/{id}/approval-requests", v+"/artifacts/"+spec+"/approval-requests", map[string]any{"summary": "Please read it, " + writer.who + "." + cite})
		ask("the spec sent back", post, v+"/artifacts/{id}/reviews", v+"/artifacts/"+spec+"/reviews", map[string]any{"state": "changes_requested", "reason": "More of it." + cite})
		if first {
			ask("the spec's first version reviewed", post, v+"/artifacts/{id}/versions/{number}/reviews", v+"/artifacts/"+spec+"/versions/1/reviews", map[string]any{"state": "changes_requested", "reason": "More of it." + cite})
			ask("the design gates", put, v+"/issues/{key}/design-gates", on+"/design-gates", map[string]any{"gates": []map[string]any{{"step": "spec", "artifact_id": spec}}})
			ask("the spec turned into a premortem", post, v+"/issues/{key}/artifacts/{slug}/premortem-convert", on+"/artifacts/spec/premortem-convert", map[string]any{"prevented_by": []any{}, "dry_run": true})
		} else {
			ask("the parent's approval of the visible issue", post, v+"/issues/{key}/parent-approvals", on+"/parent-approvals", map[string]any{"spec_version": 1})
		}
		uploads := "/api/v1/issues/" + visible + "/artifacts"
		planned := w.send(sightCaller{login: "alice"}, sightWrite{step: "a plan", method: post, path: uploads, body: map[string]any{
			"name": "plan.md", "content": "# Plan\n\nThe plan for " + short + "." + cite + "\n",
			"precondition": apitest.UploadBaseNamed(w.t, w.f.Rig.Handler, uploads, "plan.md"),
		}})
		if plan := sightMadeAt(planned, "artifact", "id"); plan != "" {
			settled(plan)
			var version int
			_, _ = fmt.Sscan(w.f.Lookup(`select max(number)::text from artifact_versions where artifact_id::text = $1`, plan), &version)
			ask("the plan reviewed", post, v+"/artifacts/{id}/plan-reviews", v+"/artifacts/"+plan+"/plan-reviews", map[string]any{"version": version})
		} else {
			w.t.Errorf("seed a plan of the visible issue: %d %.400s", planned.Code, planned.Body.String())
		}
		const decision = "The server keeps one store."
		chosen := w.send(sightCaller{login: "alice"}, sightWrite{step: "a decision", method: post, path: "/api/v1/issues/" + visible + "/artifacts", body: map[string]any{"name": "choices-" + short + ".md", "content": ":::decision{#keep-" + short + "}\n" + decision + "\n:::\n"}})
		if choices := sightMadeAt(chosen, "artifact", "id"); choices != "" {
			settled(choices)
			sum := ""
			read := apitest.DispatchRequest(w.t, w.f.Rig.Handler, http.MethodGet, "/api/v1/issues/"+visible+"/decisions", nil, "alice")
			for _, held := range apitest.DecodeBody[nodes.IssueDecisionsForTest](w.t, read).Decisions {
				if held.BlockID == "keep-"+short {
					sum = held.TextSHA256
				}
			}
			if sum == "" {
				w.t.Errorf("seed a decision to keep: %d %.400s", read.Code, read.Body.String())
			}
			if first {
				ask("a decision kept", post, v+"/artifacts/{id}/blocks/{block_id}/keep", v+"/artifacts/"+choices+"/blocks/keep-"+short+"/keep", map[string]any{"text_sha256": sum})
			} else {
				ask("a decision kept", put, v+"/issues/{key}/decisions/{block_id}/state", on+"/decisions/keep-"+short+"/state", map[string]any{"state": "kept", "text_sha256": sum})
			}
		} else {
			w.t.Errorf("seed a decision of the visible issue: %d %.400s", chosen.Code, chosen.Body.String())
		}

		if !first {
			pair("a lens on a hidden issue's spec", post, v+"/issues/{key}/lenses", on+"/lenses", map[string]any{"on": "dispatch://" + w.routed.above.Key + "/spec", "kind": graphstore.LensKindPreMortem})
		}
		lens := ask("a lens whose verdict cites a hidden issue, for "+v+"'s writes", post, "/api/v2/issues/{key}/lenses", "/api/v2/issues/"+visible+"/lenses", map[string]any{"on": "dispatch://" + visible + "/spec", "kind": graphstore.LensKindPreMortem,
			"verdict": "It holds." + cite, "findings": []string{"It takes an hour." + cite}})
		address := sightMadeAt(lens, "address")
		if address != "" {
			nodes := v + "/issues/{key}/nodes/{id}"
			ask("a finding of that lens", post, nodes+"/findings", on+apitest.NodePath(address, "findings"), map[string]any{"text": "It takes two hours." + cite})
			ask("a risk of that lens", post, v+"/issues/{key}/risks", on+"/risks", map[string]any{"lens": address, "heading": "It locks." + cite, "early_warning": "Writes queue." + cite, "prevention": "Build it first." + cite})
			if first {
				ask("that lens proposed", post, nodes+"/state", on+apitest.NodePath(address, "state"), map[string]any{"state": graphstore.StateProposed})
				ask("that lens settled", post, nodes+"/settle", on+apitest.NodePath(address, "settle"), map[string]any{})
			} else {
				ask("that lens proposed", put, nodes+"/state", on+apitest.NodePath(address, "state"), map[string]any{"state": graphstore.StateProposed})
				ask("that lens settled", put, nodes+"/state", on+apitest.NodePath(address, "state"), map[string]any{"state": graphstore.StateSettled})
			}
			if hiddenLens != "" {
				pair("that lens laid to a hidden lens", post, nodes+"/pointers", on+apitest.NodePath(address, "pointers"), map[string]any{"kind": "triggered_by", "action": "append", "to": "dispatch://lens/" + hiddenLens})
			}
			ask("a constraint that cites a hidden issue", post, v+"/issues/{key}/constraints", on+"/constraints", map[string]any{"standard": "A visible rule." + cite, "reference": "See it." + cite})
		}
		if !first {
			if source := w.alice("the source of a requirement", post, "/api/v1/issues/"+visible+"/messages", map[string]any{"body": "Every write keeps its order, " + short + "."}); source != "" {
				ask("a requirement that cites a hidden issue", post, v+"/issues/{key}/node-operations", on+"/node-operations", map[string]any{"ops": []map[string]any{{"op": "create", "kind": "requirement",
					"text": "Writes keep their order." + cite, "under": "dispatch://" + visible + "/message/" + source}}})
			}
		}

		result := func(observed string) map[string]any {
			body := apitest.ResultBody("vk", "pass", apitest.HeadCommit, map[string]any{"observed": observed})
			return body
		}
		ask("a dry run of a result", post, v+"/issues/{key}/results/dry-run", on+"/results/dry-run", result("A dry run."+cite))
		recorded := sightMadeAt(ask("a result of a check that a hidden child also answered", post, v+"/issues/{key}/results", on+"/results", result("It ran.")), "result", "id")
		later := sightMadeAt(ask("a later result of that check", post, v+"/issues/{key}/results", on+"/results", result("It ran again.")), "result", "id")
		carry := map[string]any{"check": "vk", "commit": apitest.FormerB, "carried_from": apitest.HeadCommit, "reason": "The pass still holds." + cite}
		ask("a dry run of a carried result", post, v+"/issues/{key}/result-carries/dry-run", on+"/result-carries/dry-run", carry)
		ask("a carried result", post, v+"/issues/{key}/result-carries", on+"/result-carries", carry)
		if recorded != "" && later != "" {
			if first {
				ask("the later result retracted", post, v+"/results/{id}/retract", v+"/results/"+later+"/retract", map[string]any{"reason": "The wrong commit." + cite})
			} else {
				ask("the earlier result superseded", put, v+"/results/{id}/supersession", v+"/results/"+later+"/supersession", apitest.SupersessionBody(recorded, "A clean run confirmed it."+cite))
				ask("the later result retracted", put, v+"/results/{id}/state", v+"/results/"+later+"/state", map[string]any{"state": "retracted", "reason": "The wrong commit." + cite})
			}
		}

		rank := func(returned, starting, holding, waiting []string) map[string]any {
			return map[string]any{"returned": returned, "starting": starting, "holding": holding, "waiting": waiting}
		}
		ask("the rank order of visible issues beside hidden ones", post, v+"/projects/{key}/delivery-rank", v+"/projects/"+apitest.SightSeen+"/delivery-rank",
			rank([]string{visible, w.f.SeenWaiting}, []string{w.f.Seen.Issue}, []string{visible}, []string{w.f.Seen.Issue, w.f.SeenWaiting}))
		pair("the rank order of visible and hidden issues", post, v+"/projects/{key}/delivery-rank", v+"/projects/"+apitest.SightSeen+"/delivery-rank",
			rank([]string{visible, w.routed.above.Key, w.routed.below.Key}, []string{w.routed.waiting.Key}, []string{visible}, []string{w.routed.below.Key}))
		if !first {
			w.try(writer, "", sightWrite{step: "a hidden follower's end on the visible issue", method: remove, pattern: v + "/issues/{key}/subscribers/{session_id}",
				path: on + "/subscribers/" + sightVisibleIssueFollower, twin: on + "/subscribers/" + sightNobodysFollower, headers: trees, sent: []string{cited, hidden}})
			pair("a hidden agent's end on the visible issue", remove, v+"/issues/{key}/subscribers/{session_id}", on+"/subscribers/"+hidden, nil)
		}
	}
	w.reset()
}

const (
	sightGitHubUnsubscribe        = "/api/v2/issues/{key}/subscribers/{session_id}/github-unsubscribe"
	sightGitHubUnsubscribeMissing = "GitHub unsubscribe for a missing session"
)

func (w *sightWalk) githubUnsubscribe() {
	w.t.Helper()
	listener := w.tour.Listener
	listener.Mu.Lock()
	if listener.StoppedSessions == nil {
		listener.StoppedSessions = make(map[string]listenerwire.StoppedSessionInfo)
	}
	listener.StoppedSessions[sightVisibleIssueFollower] = listenerwire.StoppedSessionInfo{
		SessionID: sightVisibleIssueFollower, State: envoy.StateStopped, LastSeen: time.Now().UnixMilli(),
	}
	listener.Mu.Unlock()

	on := "/api/v2/issues/" + w.routed.visible.Key + "/subscribers/"
	write := sightWrite{
		step: "GitHub unsubscribe for a known session", method: http.MethodPost, pattern: sightGitHubUnsubscribe,
		path: on + sightVisibleIssueFollower + "/github-unsubscribe",
		twin: on + sightNobodysFollower + "/github-unsubscribe",
		body: map[string]any{"topics": []string{"notifications.github.acme.visible.pr.70.>"}},
	}
	visible := w.try(w.member, "", write)
	hidden := w.try(w.outsider, "", write)
	apitest.WantAccess(w.t, "GitHub unsubscribe for a hidden session", hidden, http.StatusNotFound, apicode.SubscriberNotFound)

	write.step, write.path, write.twin = sightGitHubUnsubscribeMissing, write.twin, ""
	missing := w.try(w.member, "", write)
	apitest.WantAccess(w.t, write.step, missing, http.StatusNotFound, apicode.SubscriberNotFound)
	apitest.RequireTaken(w.t, "GitHub unsubscribe for a visible session", visible, http.StatusAccepted)
}

func (w *sightWalk) walkDocuments() {
	w.t.Helper()
	w.reset()
	w.verify()
	for _, writer := range w.some(w.member, w.outsider, w.restricted, w.agent) {
		w.observed(writer)
		w.documents(writer)
	}
	for _, reader := range w.some(w.nobodysDaemon) {
		w.observed(reader)
	}
	w.githubUnsubscribe()
}

func (w *sightWalk) observed(reader sightCaller) {
	w.t.Helper()
	for _, pattern := range []string{"/api/v1/issues/{key}/results", "/api/v2/issues/{key}/checks"} {
		route, mounted := w.routes[http.MethodGet+" "+pattern]
		var shown []sightShown
		for _, issue := range []string{w.routed.visible.Key, w.routed.below.Key} {
			call := apitest.SightCall{Target: strings.Replace(pattern, "{key}", issue, 1), Sent: []string{issue}}
			response := w.try(reader, "", sightWrite{step: "a hidden child's result of a visible check", method: http.MethodGet, pattern: pattern, path: call.Target, sent: call.Sent, later: true, pair: true})
			if rows := w.judge.rowsOfHidden(route, call, response); len(rows) > 0 {
				shown = append(shown, sightShown{call: call, rows: rows})
			}
		}
		if mounted && w.world == sightWhilePrivate && reader.who == sightMember {
			w.daemons(route, shown)
		}
	}
}
