package api

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestRuleProjectGeneratedWritesKeepDocumentContent(t *testing.T) {
	t.Parallel()
	makeHistory := func(client crdt.ClientID, markdown string) []json.RawMessage {
		tree, err := pmdoc.ParseWithBlockIDs(markdown, func() string {
			return fmt.Sprintf("00000000-0000-4000-8000-%012x", client)
		})
		if err != nil {
			t.Fatal(err)
		}
		doc := crdt.New(crdt.WithClientID(client), crdt.WithFormatCleanup(false))
		fragment := doc.GetXmlFragment("prosemirror")
		if err := doc.TransactE(func(tx *crdt.Transaction) error { return pmdoc.Update(tx, fragment, tree) }); err != nil {
			t.Fatal(err)
		}
		row, err := json.Marshal(map[string]any{"artifact_id": "document", "version": 1, "update": `\x` + hex.EncodeToString(crdt.EncodeStateAsUpdateV1(doc, nil))})
		if err != nil {
			t.Fatal(err)
		}
		return []json.RawMessage{row}
	}
	base := &ruleProjectBaseline{}
	normalize := func(history []json.RawMessage) (map[string][]json.RawMessage, error) {
		generated := &ruleProjectGenerated{}
		proof := ruleProjectCoverageControlProof("123.000000", "2026-12-01T00:00:00Z", "42", "99")
		coverage := ruleProjectCoverageControlRow(proof)
		after := map[string][]json.RawMessage{"doc_updates": history, "search_coverage_issues": {coverage}}
		states, err := generated.documentWrites(nil, after)
		if err != nil {
			return nil, err
		}
		after["artifact_versions"] = []json.RawMessage{ruleProjectWriteJSON(map[string]any{
			"id": proof.VersionID, "artifact_id": "document", "markdown": states["document/1"].Markdown,
		})}
		if err := generated.coverageWrite(coverage, proof); err != nil {
			return nil, err
		}
		return base.normalizeRowsWith(generated, nil, after), nil
	}
	first, err := normalize(makeHistory(101, "The approved words.\n"))
	if err != nil {
		t.Fatal(err)
	}
	second, err := normalize(makeHistory(202, "The approved words.\n"))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(first, second) {
		t.Fatalf("equivalent independent CRDT histories differ: %s", ruleProjectRowDifference(first["doc_updates"], second["doc_updates"]))
	}
	changed, err := normalize(makeHistory(303, "Plausible but different words.\n"))
	if err != nil {
		t.Fatal(err)
	}
	if reflect.DeepEqual(first, changed) {
		t.Fatal("a different document was accepted")
	}
	if _, err := normalize([]json.RawMessage{json.RawMessage(`{"artifact_id":"document","version":1,"update":"\\xff"}`)}); err == nil {
		t.Fatal("an invalid CRDT update was accepted")
	}
	seed := map[string][]json.RawMessage{"doc_updates": makeHistory(404, "The seed stays exact.\n")}
	generated := &ruleProjectGenerated{}
	if _, err := generated.documentWrites(seed, seed); err != nil {
		t.Fatal(err)
	}
	if got := base.normalizeRowsWith(generated, seed, seed)["doc_updates"][0]; !bytes.Equal(got, seed["doc_updates"][0]) {
		t.Fatalf("the seed update was replaced: %s", got)
	}
	corrupted := map[string][]json.RawMessage{"doc_updates": makeHistory(505, "The seed stays exact.\n")}
	if _, err := (&ruleProjectGenerated{}).documentWrites(seed, corrupted); err == nil {
		t.Fatal("a rewritten seed update was accepted")
	}
}

func TestRuleProjectGeneratedWritesValidatePhysicalStamps(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, stored, actual string
		valid                bool
	}{
		{"matching xid", `"42"`, "42", true},
		{"wrong xid", `"43"`, "42", false},
		{"null without a head", `null`, "", true},
		{"invented xid without a head", `"42"`, "", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			g := &ruleProjectGenerated{}
			_, err := g.documentRowStamp(json.RawMessage(row.stored), row.actual)
			if (err == nil) != row.valid {
				t.Fatalf("stamp %s against %q: %v", row.stored, row.actual, err)
			}
		})
	}
}

func TestRuleProjectGeneratedWritesValidateElapsedAndTies(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		value string
		valid bool
	}{
		{"null", true}, {"0", true}, {"2147483647", true},
		{"-1", false}, {"1.5", false}, {"2147483648", false}, {`"1"`, false},
	} {
		if _, err := ruleProjectElapsed(json.RawMessage(row.value)); (err == nil) != row.valid {
			t.Errorf("elapsed %s: %v", row.value, err)
		}
	}
	left, _ := ruleProjectElapsed(json.RawMessage("null"))
	right, _ := ruleProjectElapsed(json.RawMessage("0"))
	if bytes.Equal(left, right) {
		t.Fatal("elapsed normalization erased nullability")
	}
	candidates := []ruleProjectScoredCandidate{
		{Identity: "A", Score: 0.8, Tie: "2026-01-01T00:00:00Z"},
		{Identity: "B", Score: 0.8, Tie: "2026-01-01T00:00:00Z"},
		{Identity: "C", Score: 0.5, Tie: "2026-01-01T00:00:00Z"},
	}
	first, err := ruleProjectCandidateOrder(candidates, func(string) bool { return false })
	if err != nil {
		t.Fatal(err)
	}
	swapped := []ruleProjectScoredCandidate{candidates[1], candidates[0], candidates[2]}
	second, err := ruleProjectCandidateOrder(swapped, func(string) bool { return false })
	if err != nil || !reflect.DeepEqual(first, second) {
		t.Fatalf("a proven score/timestamp tie changed the candidate multiset: %v", err)
	}
	for _, bad := range [][]ruleProjectScoredCandidate{
		{candidates[2], candidates[0], candidates[1]},
		{{Identity: "A", Score: 0.8, Tie: "2026-01-01T00:00:00Z"}, {Identity: "B", Score: 0.8, Tie: "2026-01-02T00:00:00Z"}},
	} {
		if _, err := ruleProjectCandidateOrder(bad, func(string) bool { return false }); err == nil {
			t.Fatalf("an invalid score or deterministic order was accepted: %+v", bad)
		}
	}
	for _, changed := range [][]ruleProjectScoredCandidate{
		{candidates[0], candidates[2]},
		{candidates[0], candidates[1], candidates[2], candidates[2]},
		{{Identity: "A", Score: 0.9, Tie: candidates[0].Tie}, candidates[1], candidates[2]},
	} {
		got, err := ruleProjectCandidateOrder(changed, func(string) bool { return false })
		if err == nil && reflect.DeepEqual(first, got) {
			t.Fatalf("a changed score or candidate multiset was accepted: %+v", changed)
		}
	}
}

func TestRuleProjectGeneratedWritesValidateCache(t *testing.T) {
	t.Parallel()
	text := "A generated identity 12345678-1234-4234-8234-123456789abc.\n"
	sum := pmdoc.TextSum(text)
	tree := pmdoc.DisplayTreeToStore(text, pmdoc.DisplayLatest)
	if _, err := ruleProjectCacheTree(sum[:], tree, text, int(pmdoc.DisplayLatest), pmdoc.DisplayTreeVersionNow()); err != nil {
		t.Fatal(err)
	}
	badSum := bytes.Clone(sum[:])
	badSum[0] ^= 1
	for _, row := range []struct {
		sum, tree []byte
	}{
		{badSum, tree},
		{sum[:], []byte(`{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"Plausibly wrong."}]}]}`)},
		{sum[:], []byte(`{`)},
	} {
		if _, err := ruleProjectCacheTree(row.sum, row.tree, text, int(pmdoc.DisplayLatest), pmdoc.DisplayTreeVersionNow()); err == nil {
			t.Fatal("an invalid cache hash or tree was accepted")
		}
	}
}

func TestRuleProjectGeneratedWritesShareBlockIdentitiesAndTokens(t *testing.T) {
	t.Parallel()
	build := func(client crdt.ClientID, id string) (map[string][]json.RawMessage, []byte) {
		tree, err := pmdoc.ParseWithBlockIDs("The shared block.\n", func() string { return id })
		if err != nil {
			t.Fatal(err)
		}
		doc := crdt.New(crdt.WithClientID(client), crdt.WithFormatCleanup(false))
		fragment := doc.GetXmlFragment("prosemirror")
		if err := doc.TransactE(func(tx *crdt.Transaction) error { return pmdoc.Update(tx, fragment, tree) }); err != nil {
			t.Fatal(err)
		}
		after := map[string][]json.RawMessage{
			"doc_updates": {ruleProjectWriteJSON(map[string]any{
				"artifact_id": "document", "version": 1,
				"update": `\x` + hex.EncodeToString(crdt.EncodeStateAsUpdateV1(doc, nil)),
			})},
			"document_blocks": {ruleProjectWriteJSON(map[string]any{"artifact_id": "document", "block_id": id, "type": "paragraph"})},
		}
		g := &ruleProjectGenerated{}
		states, err := g.documentWrites(nil, after)
		if err != nil {
			t.Fatal(err)
		}
		if err := ruleProjectVerifyBlockIndex(nil, after, states); err != nil {
			t.Fatal(err)
		}
		badIndex := map[string][]json.RawMessage{"document_blocks": {
			ruleProjectWriteJSON(map[string]any{"artifact_id": "document", "block_id": "a different block", "type": "paragraph"}),
		}}
		if err := ruleProjectVerifyBlockIndex(nil, badIndex, states); err == nil {
			t.Fatal("a block index identity absent from the decoded history was accepted")
		}
		state := states["document/1"]
		response := ruleProjectWriteJSON(map[string]any{"applied": 1, "token": state.token, "block_id": id})
		if err := g.responseTokens(response, states); err != nil {
			t.Fatal(err)
		}
		body, err := g.writeResponse(response)
		if err != nil {
			t.Fatal(err)
		}
		for _, invalid := range []json.RawMessage{
			ruleProjectWriteJSON(map[string]any{"applied": 1, "token": "sha256:" + strings.Repeat("0", 64)}),
			json.RawMessage(`{"applied":1,"token":"plausible-but-not-a-token"}`),
			json.RawMessage(`{"applied":1}`),
			ruleProjectWriteJSON(map[string]any{"applied": 1, "token": state.token, "block_id": "an unknown block"}),
		} {
			if err := g.responseTokens(invalid, states); err == nil {
				t.Fatalf("invalid HTTP document token was accepted: %s", invalid)
			}
		}
		return (&ruleProjectBaseline{}).normalizeRowsWith(g, nil, after), body
	}
	first, firstBody := build(101, "00000000-0000-4000-8000-000000000101")
	second, secondBody := build(202, "00000000-0000-4000-8000-000000000202")
	if !reflect.DeepEqual(first, second) || !bytes.Equal(firstBody, secondBody) {
		t.Fatal("the CRDT, block index and HTTP response did not use one generated-identity bijection")
	}
}

func TestRuleProjectGeneratedWritesKeepDeterministicCheckFields(t *testing.T) {
	t.Parallel()
	base := &ruleProjectBaseline{}
	for _, table := range []string{"related_checks", "near_copy_checks"} {
		t.Run(table, func(t *testing.T) {
			fields := map[string]any{
				"id": "new-check", "outcome": "passed", "reason": nil, "search": "keywords_only",
				"read_stage": "score", "force": false, "title": "The title", "spec": nil,
				"spec_sha256": "the exact hash", "parent_key": "P-1", "issue_key": "P-2",
				"refuse_score": 0.9, "nudge_score": 0.6, "actor_kind": "user", "actor_id": "alice",
				"project_key": "P", "keyword_ms": 1, "meaning_ms": nil, "total_ms": 2,
				"read_ms": 3, "candidates": []any{},
			}
			normalize := func(values map[string]any) map[string][]json.RawMessage {
				g := &ruleProjectGenerated{}
				after := map[string][]json.RawMessage{table: {ruleProjectWriteJSON(values)}}
				if err := g.checkWrites(nil, after); err != nil {
					t.Fatal(err)
				}
				return base.normalizeRowsWith(g, nil, after)
			}
			first := normalize(fields)
			for _, column := range []string{
				"outcome", "reason", "search", "read_stage", "force", "title", "spec", "spec_sha256",
				"parent_key", "issue_key", "refuse_score", "nudge_score", "actor_kind", "actor_id", "project_key",
			} {
				changed := make(map[string]any, len(fields))
				for key, value := range fields {
					changed[key] = value
				}
				switch value := changed[column].(type) {
				case string:
					changed[column] = value + " changed"
				case bool:
					changed[column] = !value
				case float64:
					changed[column] = value + 0.01
				case nil:
					changed[column] = "set"
				}
				if reflect.DeepEqual(first, normalize(changed)) {
					t.Errorf("normalization erased deterministic %s", column)
				}
			}
			changed := make(map[string]any, len(fields))
			for key, value := range fields {
				changed[key] = value
			}
			elapsed := "total_ms"
			if table == "near_copy_checks" {
				elapsed = "read_ms"
			}
			changed[elapsed] = 99
			if !reflect.DeepEqual(first, normalize(changed)) {
				t.Fatal("a valid independently measured elapsed time changed parity")
			}
			changed[elapsed] = nil
			if reflect.DeepEqual(first, normalize(changed)) {
				t.Fatal("a changed elapsed nullability was accepted")
			}
			seed := map[string][]json.RawMessage{table: {ruleProjectWriteJSON(fields)}}
			changed[elapsed] = 99
			g := &ruleProjectGenerated{}
			after := map[string][]json.RawMessage{table: {ruleProjectWriteJSON(changed)}}
			if err := g.checkWrites(seed, after); err != nil {
				t.Fatal(err)
			}
			if reflect.DeepEqual(base.normalizeRowsWith(g, seed, seed), base.normalizeRowsWith(g, seed, after)) {
				t.Fatal("an elapsed change to a seed row was accepted")
			}
		})
	}
	first := map[string][]json.RawMessage{"write_suggestions": {json.RawMessage(`{"id":"suggestion","rank":0,"suggested_id":"P-1"}`)}}
	second := map[string][]json.RawMessage{"write_suggestions": {json.RawMessage(`{"id":"suggestion","rank":1,"suggested_id":"P-1"}`)}}
	if reflect.DeepEqual(base.normalizeRows(nil, first), base.normalizeRows(nil, second)) {
		t.Fatal("a related rank changed without any score/tie proof")
	}
}

func TestRuleProjectGeneratedWritesRegisterSuggestionIDsByLogicalKey(t *testing.T) {
	t.Parallel()
	sourceDocument, otherDocument := uuid.NewString(), uuid.NewString()
	targetAsk, targetDocument := uuid.NewString(), uuid.NewString()
	otherAsk, otherTarget := uuid.NewString(), uuid.NewString()
	seed := map[string][]json.RawMessage{
		"artifacts": {
			ruleProjectWriteJSON(map[string]any{"id": sourceDocument}),
			ruleProjectWriteJSON(map[string]any{"id": otherDocument}),
			ruleProjectWriteJSON(map[string]any{"id": targetDocument}),
			ruleProjectWriteJSON(map[string]any{"id": otherTarget}),
		},
		"asks": {
			ruleProjectWriteJSON(map[string]any{"id": targetAsk}),
			ruleProjectWriteJSON(map[string]any{"id": otherAsk}),
		},
	}
	type world struct {
		first, second map[string]any
		response      map[string]any
		seed          map[string][]json.RawMessage
		earlier       []json.RawMessage
		prime         func(*ruleProjectGenerated)
		reverseRows   bool
		rows          map[string][]json.RawMessage
		body          []byte
	}
	normalize := func(reverseIDs bool, change func(*world)) *world {
		t.Helper()
		ids := []string{uuid.NewString(), uuid.NewString()}
		slices.Sort(ids)
		if reverseIDs {
			slices.Reverse(ids)
		}
		sourceAsk := uuid.NewString()
		suggestion := func(id, kind, target string, issue any, rank int) map[string]any {
			return map[string]any{
				"id": id, "created_at": "2026-12-01T00:00:00Z",
				"source_kind": "ask", "source_issue_key": nil,
				"source_artifact_id": sourceDocument, "source_ask_id": sourceAsk,
				"actor_kind": "user", "actor_id": "alice",
				"role": "related", "rank": rank, "suggested_kind": kind,
				"suggested_id": target, "suggested_issue_key": issue,
				"outcome": "ignored", "outcome_detail": nil,
				"outcome_at": nil, "swept": false,
			}
		}
		w := &world{
			first:  suggestion(ids[0], "ask", targetAsk, "P-2", 0),
			second: suggestion(ids[1], "document", targetDocument, nil, 1),
			seed:   maps.Clone(seed),
		}
		related := []any{
			map[string]any{"kind": "ask", "id": targetAsk},
			map[string]any{"kind": "document", "id": targetDocument},
		}
		w.response = map[string]any{"id": sourceAsk, "advice": map[string]any{"suggestions": map[string]any{"related": related}}}
		if change != nil {
			change(w)
		}
		raw := []json.RawMessage{ruleProjectWriteJSON(w.first), ruleProjectWriteJSON(w.second)}
		slices.SortFunc(raw, func(a, b json.RawMessage) int {
			return strings.Compare(string(ruleProjectFields(a)["id"]), string(ruleProjectFields(b)["id"]))
		})
		if w.reverseRows {
			slices.Reverse(raw)
		}
		g := &ruleProjectGenerated{}
		g.prime(w.seed)
		if w.prime != nil {
			w.prime(g)
		}
		var err error
		w.body, err = g.writeResponse(ruleProjectWriteJSON(w.response))
		if err != nil {
			t.Fatal(err)
		}
		anchored := maps.Clone(g.ids)
		w.rows = (&ruleProjectBaseline{}).normalizeRowsWith(g, w.seed, map[string][]json.RawMessage{
			"earlier": w.earlier, "write_suggestions": raw,
		})
		for id, label := range anchored {
			if g.ids[id] != label {
				t.Errorf("suggestion registration replaced an existing identity %s: %s became %s", id, label, g.ids[id])
			}
		}
		return w
	}
	label := func(w *world, kind string) string {
		t.Helper()
		for _, row := range w.rows["write_suggestions"] {
			fields := ruleProjectFields(row)
			if bytes.Equal(fields["suggested_kind"], ruleProjectWriteJSON(kind)) {
				return string(fields["id"])
			}
		}
		t.Fatalf("no complete suggestion row for %s", kind)
		return ""
	}
	first := normalize(false, nil)
	for _, second := range []*world{
		normalize(true, nil),
		normalize(false, func(w *world) { w.reverseRows = true }),
	} {
		if !reflect.DeepEqual(first.rows, second.rows) || !bytes.Equal(first.body, second.body) {
			t.Fatal("fresh suggestion UUID or raw row order changed complete rows or the response")
		}
	}
	literalKey := "literal:" + uuid.NewString()
	withLiteralKey := func(w *world) {
		w.first["suggested_id"] = literalKey
		w.second["suggested_id"] = literalKey
	}
	if !reflect.DeepEqual(normalize(false, withLiteralKey).rows, normalize(true, withLiteralKey).rows) {
		t.Fatal("a non-UUID key containing UUID text prevented logical suggestion correspondence")
	}
	if len(first.rows["write_suggestions"]) != 2 || label(first, "ask") == label(first, "document") {
		t.Fatal("distinct suggestion UUIDs or complete rows were collapsed")
	}
	for _, change := range []struct {
		name string
		edit func(*world)
	}{
		{"changed rank", func(w *world) { w.first["rank"] = 2 }},
		{"exchanged ranks", func(w *world) { w.first["rank"], w.second["rank"] = 1, 0 }},
		{"anchored source document", func(w *world) { w.first["source_artifact_id"] = otherDocument }},
		{"anchored source ask", func(w *world) { w.first["source_ask_id"] = otherAsk }},
		{"anchored target", func(w *world) { w.second["suggested_id"] = otherTarget }},
		{"source issue key", func(w *world) { w.first["source_issue_key"] = "P-3" }},
		{"target issue key", func(w *world) { w.first["suggested_issue_key"] = "P-3" }},
		{"null versus text", func(w *world) { w.second["suggested_issue_key"] = "null" }},
		{"role", func(w *world) { w.first["role"] = "decision" }},
		{"target kind", func(w *world) { w.first["suggested_kind"] = "comment" }},
		{"actor kind", func(w *world) { w.first["actor_kind"] = "agent" }},
		{"actor identity", func(w *world) { w.first["actor_id"] = "bob" }},
		{"outcome", func(w *world) { w.first["outcome"] = "acted_on" }},
		{"outcome detail", func(w *world) { w.first["outcome_detail"] = "cited" }},
		{"outcome nullability", func(w *world) { w.first["outcome_at"] = "2026-12-01T00:00:01Z" }},
		{"swept", func(w *world) { w.first["swept"] = true }},
		{"timestamp sharing", func(w *world) { w.first["created_at"] = "2026-12-01T00:00:01Z" }},
		{"shared row identity", func(w *world) { w.second["id"] = w.first["id"] }},
	} {
		changed := normalize(true, change.edit)
		if reflect.DeepEqual(first.rows, changed.rows) {
			t.Errorf("suggestion identity registration erased %s", change.name)
		}
	}
	shared := normalize(true, func(w *world) { w.second["id"] = w.first["id"] })
	if label(shared, "ask") != label(shared, "document") {
		t.Error("a repeated suggestion UUID lost its global alias")
	}
	duplicate := func(w *world) {
		w.second["suggested_kind"] = w.first["suggested_kind"]
		w.second["suggested_id"] = w.first["suggested_id"]
		w.second["suggested_issue_key"] = w.first["suggested_issue_key"]
	}
	if reflect.DeepEqual(normalize(false, duplicate).rows, normalize(true, duplicate).rows) {
		t.Error("ambiguous duplicate logical keys acquired rank-based correspondence")
	}
	unready := func(w *world) { delete(w.response, "id") }
	if reflect.DeepEqual(normalize(false, unready).rows, normalize(true, unready).rows) {
		t.Error("an unknown source dependency acquired correspondence during key construction")
	}
	for _, anchor := range []func(*world){
		func(w *world) {
			w.seed["write_suggestions"] = []json.RawMessage{ruleProjectWriteJSON(w.first)}
		},
		func(w *world) {
			w.prime = func(g *ruleProjectGenerated) {
				g.prime(map[string][]json.RawMessage{"request": {ruleProjectWriteJSON(w.first["id"])}})
			}
		},
		func(w *world) {
			w.prime = func(g *ruleProjectGenerated) { g.text(w.first["id"].(string)) }
		},
		func(w *world) { w.response["registered"] = w.first["id"] },
	} {
		normalize(true, anchor)
	}
	earlier := normalize(true, func(w *world) {
		w.earlier = []json.RawMessage{ruleProjectWriteJSON(map[string]any{"id": w.first["id"]})}
	})
	if !bytes.Equal(ruleProjectFields(earlier.rows["earlier"][0])["id"], []byte(label(earlier, "ask"))) {
		t.Error("suggestion registration split an identity registered by an earlier table")
	}
}

func TestRuleProjectGeneratedWritesCanonicalizeOnlyIdentityCaches(t *testing.T) {
	t.Parallel()
	normalize := func(id string) map[string][]json.RawMessage {
		text := "An identity " + id + ".\n"
		sum := pmdoc.TextSum(text)
		tree := pmdoc.DisplayTreeToStore(text, pmdoc.DisplayLatest)
		after := map[string][]json.RawMessage{
			"texts": {ruleProjectWriteJSON(map[string]any{"body": text})},
			"text_trees": {ruleProjectWriteJSON(map[string]any{
				"sum": `\x` + hex.EncodeToString(sum[:]), "tree": `\x` + hex.EncodeToString(tree),
				"mode": int(pmdoc.DisplayLatest), "version": pmdoc.DisplayTreeVersionNow(),
			})},
		}
		g := &ruleProjectGenerated{}
		g.text(string(ruleProjectWriteJSON(map[string]any{"id": id})))
		if err := g.cacheWrites(nil, after, nil, nil); err != nil {
			t.Fatal(err)
		}
		return (&ruleProjectBaseline{}).normalizeRowsWith(g, nil, after)
	}
	first := normalize("00000000-0000-4000-8000-000000000101")
	second := normalize("00000000-0000-4000-8000-000000000202")
	if !reflect.DeepEqual(first, second) {
		t.Fatal("independently generated identity-bearing cache entries differ")
	}
	text := "Static cache text.\n"
	sum := pmdoc.TextSum(text)
	tree := pmdoc.DisplayTreeToStore(text, pmdoc.DisplayLatest)
	raw := ruleProjectWriteJSON(map[string]any{
		"sum": `\x` + hex.EncodeToString(sum[:]), "tree": `\x` + hex.EncodeToString(tree),
		"mode": int(pmdoc.DisplayLatest), "version": pmdoc.DisplayTreeVersionNow(),
	})
	after := map[string][]json.RawMessage{
		"texts":      {ruleProjectWriteJSON(map[string]any{"body": text})},
		"text_trees": {raw},
	}
	g := &ruleProjectGenerated{}
	if err := g.cacheWrites(nil, after, nil, nil); err != nil {
		t.Fatal(err)
	}
	if len(g.writes["text_trees"]) != 0 {
		t.Fatal("a static-text cache entry received a content waiver")
	}
	for _, mode := range []int{-1, int(pmdoc.DisplayBody) + 1} {
		if _, err := ruleProjectCacheTree(sum[:], tree, text, mode, pmdoc.DisplayTreeVersionNow()); err == nil {
			t.Fatal("an invalid cache mode was accepted")
		}
	}
	if _, err := ruleProjectCacheTree(sum[:], tree, text, int(pmdoc.DisplayLatest), pmdoc.DisplayTreeVersionNow()+1); err == nil {
		t.Fatal("an invalid cache parser version was accepted")
	}
}

func TestRuleProjectGeneratedWritesKeepExistingBlockIDs(t *testing.T) {
	t.Parallel()
	const existingID = "00000000-0000-4000-8000-000000000001"
	tree, err := pmdoc.ParseWithBlockIDs("The seed text.\n", func() string { return existingID })
	if err != nil {
		t.Fatal(err)
	}
	original := crdt.New(crdt.WithClientID(1), crdt.WithFormatCleanup(false))
	originalFragment := original.GetXmlFragment("prosemirror")
	if err := original.TransactE(func(tx *crdt.Transaction) error {
		return pmdoc.Update(tx, originalFragment, tree)
	}); err != nil {
		t.Fatal(err)
	}
	update := crdt.EncodeStateAsUpdateV1(original, nil)
	old := ruleProjectWriteJSON(map[string]any{"artifact_id": "document", "version": 1, "update": `\x` + hex.EncodeToString(update)})
	seed := map[string][]json.RawMessage{"doc_updates": {old}}
	normalize := func(client crdt.ClientID, id string) map[string][]json.RawMessage {
		writer := crdt.New(crdt.WithClientID(client), crdt.WithFormatCleanup(false))
		if err := crdt.ApplyUpdateV1(writer, update, nil); err != nil {
			t.Fatal(err)
		}
		from := writer.StateVector()
		next, err := pmdoc.ParseWithBlockIDs("The edited text.\n", func() string { return id })
		if err != nil {
			t.Fatal(err)
		}
		fragment := writer.GetXmlFragment("prosemirror")
		if err := writer.TransactE(func(tx *crdt.Transaction) error {
			return pmdoc.Update(tx, fragment, next)
		}); err != nil {
			t.Fatal(err)
		}
		appended := ruleProjectWriteJSON(map[string]any{
			"artifact_id": "document", "version": 2, "update": `\x` + hex.EncodeToString(crdt.EncodeStateAsUpdateV1(writer, from)),
		})
		after := map[string][]json.RawMessage{"doc_updates": {old, appended}}
		g := &ruleProjectGenerated{}
		if _, err := g.documentWrites(seed, after); err != nil {
			t.Fatal(err)
		}
		return (&ruleProjectBaseline{}).normalizeRowsWith(g, seed, after)
	}
	first := normalize(101, existingID)
	second := normalize(202, existingID)
	if !reflect.DeepEqual(first, second) {
		t.Fatal("independently authored equivalent edits differ")
	}
	if reflect.DeepEqual(first, normalize(303, "00000000-0000-4000-8000-000000000003")) {
		t.Fatal("an existing block identity was erased")
	}
}

func TestRuleProjectGeneratedWritesProveNearCopyResponseTies(t *testing.T) {
	t.Parallel()
	issues := []json.RawMessage{
		json.RawMessage(`{"key":"P-1","title":"One","updated_at":"2026-01-01T00:00:00Z"}`),
		json.RawMessage(`{"key":"P-2","title":"Two","updated_at":"2026-01-01T00:00:00Z"}`),
	}
	seed := map[string][]json.RawMessage{"issues": issues}
	candidates := []json.RawMessage{
		json.RawMessage(`{"key":"P-1","title":"One","score":0.8}`),
		json.RawMessage(`{"key":"P-2","title":"Two","score":0.8}`),
	}
	normalize := func(values []json.RawMessage) (map[string][]json.RawMessage, []byte, error) {
		g := &ruleProjectGenerated{}
		g.prime(seed)
		after := map[string][]json.RawMessage{
			"issues": issues,
			"near_copy_checks": {ruleProjectWriteJSON(map[string]any{
				"id": "check", "read_ms": 10, "candidates": values,
			})},
		}
		if err := g.checkWrites(seed, after); err != nil {
			return nil, nil, err
		}
		body, err := g.writeResponse(ruleProjectWriteJSON(map[string]any{"candidates": values}))
		return (&ruleProjectBaseline{}).normalizeRowsWith(g, seed, after), body, err
	}
	first, firstBody, err := normalize(candidates)
	if err != nil {
		t.Fatal(err)
	}
	second, secondBody, err := normalize([]json.RawMessage{candidates[1], candidates[0]})
	if err != nil || !reflect.DeepEqual(first, second) || !bytes.Equal(firstBody, secondBody) {
		t.Fatalf("a proven tie did not use the same order in storage and HTTP: %v", err)
	}
	missing, _, err := normalize(candidates[:1])
	if err != nil {
		t.Fatal(err)
	}
	if reflect.DeepEqual(first, missing) {
		t.Fatal("a missing candidate was accepted")
	}
	if _, _, err := normalize([]json.RawMessage{candidates[0], candidates[0]}); err == nil {
		t.Fatal("an extra repeated candidate was accepted")
	}
	wrongScore, _, err := normalize([]json.RawMessage{
		json.RawMessage(`{"key":"P-1","title":"One","score":0.9}`), candidates[1],
	})
	if err != nil {
		t.Fatal(err)
	}
	if reflect.DeepEqual(first, wrongScore) {
		t.Fatal("a changed candidate score was accepted")
	}
}

func ruleProjectCoverageControlProof(epoch, created, embeddingXID, versionXID string) ruleProjectCoverageProof {
	proof := ruleProjectCoverageProof{
		Epoch: epoch, CreatedAt: created, EmbeddingID: "P-1", EmbeddingXID: embeddingXID,
		EmbeddingPresent: true,
		VersionID:        "392fc7e1-13bb-4af5-ab79-28001ebde888", VersionXID: versionXID,
		ContentHash: "hash", Title: "Title: with colon",
		Expected: map[string]json.RawMessage{
			"has_text": json.RawMessage("true"), "matched": json.RawMessage("false"),
			"model": json.RawMessage(`""`), "dead": json.RawMessage("false"), "waited_since": ruleProjectWriteJSON(created),
		},
	}
	proof.Source = proof.VersionID + ":" + proof.VersionXID + ":hash:Title: with colon"
	proof.Inputs = epoch + ":P-1:" + embeddingXID + ":" + proof.Source
	return proof
}

func ruleProjectCoverageControlRow(proof ruleProjectCoverageProof) json.RawMessage {
	fields := map[string]json.RawMessage{"key": ruleProjectWriteJSON("P-1"), "inputs": ruleProjectWriteJSON(proof.Inputs)}
	for column, value := range proof.Expected {
		fields[column] = value
	}
	return ruleProjectWriteJSON(fields)
}

func TestRuleProjectGeneratedWritesVerifyNestedSourceXIDs(t *testing.T) {
	t.Parallel()
	normalize := func(proof ruleProjectCoverageProof) map[string][]json.RawMessage {
		t.Helper()
		g := &ruleProjectGenerated{tokens: map[string]string{
			"sha256:" + strings.Repeat("a", 64): "shared-document-token",
			"sha256:" + strings.Repeat("b", 64): "shared-document-token",
		}}
		raw := ruleProjectCoverageControlRow(proof)
		if err := g.coverageWrite(raw, proof); err != nil {
			t.Fatal(err)
		}
		return (&ruleProjectBaseline{}).normalizeRowsWith(g, nil, map[string][]json.RawMessage{"search_coverage_issues": {raw}})
	}
	firstProof := ruleProjectCoverageControlProof("123.000000", "2026-12-01T00:00:00Z", "42", "16792")
	secondProof := ruleProjectCoverageControlProof("456.000000", "2026-12-02T00:00:00Z", "43", "16808")
	first, second := normalize(firstProof), normalize(secondProof)
	if !reflect.DeepEqual(first, second) {
		t.Fatal("verified generated created-epoch, embedding xmin and latest-primary xmin differ")
	}
	for _, row := range []struct {
		name, id, hash, title string
	}{
		{"version id", "492fc7e1-13bb-4af5-ab79-28001ebde888", "hash", "Title: with colon"},
		{"content hash", firstProof.VersionID, "other-hash", "Title: with colon"},
		{"title", firstProof.VersionID, "hash", "Title: with another colon"},
		{"empty title", firstProof.VersionID, "hash", ""},
		{"sentinel title", firstProof.VersionID, "hash", "-"},
	} {
		t.Run(row.name, func(t *testing.T) {
			proof := secondProof
			proof.VersionID, proof.ContentHash, proof.Title = row.id, row.hash, row.title
			proof.Source = row.id + ":" + proof.VersionXID + ":" + row.hash + ":" + row.title
			proof.Inputs = proof.Epoch + ":P-1:" + proof.EmbeddingXID + ":" + proof.Source
			if reflect.DeepEqual(first, normalize(proof)) {
				t.Fatal("different semantic source components were accepted")
			}
		})
	}
	for _, row := range []struct{ name, left, right string }{
		{"timestamps", "2026-12-03T04:05:06Z", "2026-12-04T04:05:06Z"},
		{"uuids", "00000000-0000-4000-8000-000000000001", "00000000-0000-4000-8000-000000000002"},
		{"document tokens", "sha256:" + strings.Repeat("a", 64), "sha256:" + strings.Repeat("b", 64)},
		{"sentinels", "", "-"},
	} {
		t.Run("semantic "+row.name, func(t *testing.T) {
			proofs := []ruleProjectCoverageProof{firstProof, secondProof}
			for i, title := range []string{row.left, row.right} {
				proofs[i].Title = "Title: " + title + ": tail"
				proofs[i].Source = proofs[i].VersionID + ":" + proofs[i].VersionXID + ":hash:" + proofs[i].Title
				proofs[i].Inputs = proofs[i].Epoch + ":P-1:" + proofs[i].EmbeddingXID + ":" + proofs[i].Source
			}
			if reflect.DeepEqual(normalize(proofs[0]), normalize(proofs[1])) {
				t.Fatal("the final row normalizer erased semantic title bytes")
			}
		})
	}
	missing := secondProof
	missing.VersionID, missing.VersionXID = "-", "-"
	missing.Source = "-:-:hash:Title: with colon"
	missing.Inputs = missing.Epoch + ":P-1:" + missing.EmbeddingXID + ":" + missing.Source
	if reflect.DeepEqual(first, normalize(missing)) {
		t.Fatal("a missing latest-primary version was accepted as an existing version")
	}
	withoutEmbedding := missing
	withoutEmbedding.EmbeddingID, withoutEmbedding.EmbeddingXID, withoutEmbedding.ContentHash = "-", "-", "-"
	withoutEmbedding.EmbeddingPresent = false
	withoutEmbedding.Source = "-:-:-:Title: with colon"
	withoutEmbedding.Inputs = withoutEmbedding.Epoch + ":-:-:" + withoutEmbedding.Source
	if reflect.DeepEqual(normalize(missing), normalize(withoutEmbedding)) {
		t.Fatal("a missing embedding was accepted as an existing embedding")
	}
	vector := secondProof
	vector.EmbeddingVector = true
	if reflect.DeepEqual(first, normalize(vector)) {
		t.Fatal("embedding presence was erased from the coverage proof")
	}
}

func TestRuleProjectGeneratedWritesRejectUnverifiedNestedSources(t *testing.T) {
	t.Parallel()
	for _, name := range []string{
		"stale stored xmin", "forged recomputation", "older id with current xmin", "non-primary id with current xmin",
		"wrong hash", "wrong title", "missing id", "missing xmin", "invalid xmin",
		"has_text", "matched", "model", "dead", "waited_since",
	} {
		t.Run(name, func(t *testing.T) {
			proof := ruleProjectCoverageControlProof("123.000000", "2026-12-01T00:00:00Z", "42", "99")
			fields := ruleProjectFields(ruleProjectCoverageControlRow(proof))
			switch name {
			case "stale stored xmin":
				fields["inputs"] = ruleProjectWriteJSON("123.000000:P-1:42:392fc7e1-13bb-4af5-ab79-28001ebde888:98:hash:Title: with colon")
			case "forged recomputation":
				proof.Inputs = "forged"
				fields["inputs"] = ruleProjectWriteJSON(proof.Inputs)
			case "older id with current xmin", "non-primary id with current xmin":
				proof.Source = "492fc7e1-13bb-4af5-ab79-28001ebde888:99:hash:Title: with colon"
			case "wrong hash":
				proof.Source = proof.VersionID + ":99:wrong:Title: with colon"
			case "wrong title":
				proof.Source = proof.VersionID + ":99:hash:Other: title"
			case "missing id":
				proof.VersionID = "-"
				proof.Source = "-:99:hash:Title: with colon"
			case "missing xmin":
				proof.VersionXID = "-"
				proof.Source = proof.VersionID + ":-:hash:Title: with colon"
			case "invalid xmin":
				proof.VersionXID = "not-an-xid"
				proof.Source = proof.VersionID + ":not-an-xid:hash:Title: with colon"
			default:
				fields[name] = json.RawMessage("null")
			}
			if name != "stale stored xmin" && name != "forged recomputation" {
				proof.Inputs = proof.Epoch + ":P-1:42:" + proof.Source
				fields["inputs"] = ruleProjectWriteJSON(proof.Inputs)
			}
			g := &ruleProjectGenerated{}
			raw := ruleProjectWriteJSON(fields)
			if err := g.coverageWrite(raw, proof); err == nil {
				rows := (&ruleProjectBaseline{}).normalizeRowsWith(g, nil, map[string][]json.RawMessage{"search_coverage_issues": {raw}})
				t.Fatalf("unverified source reached final row normalization: %s", rows["search_coverage_issues"][0])
			}
			if len(g.xids) != 0 {
				t.Fatal("an unverified source changed the shared xid bijection")
			}
		})
	}
}

func TestRuleProjectGeneratedWritesPreserveSourceXIDSharing(t *testing.T) {
	t.Parallel()
	normalize := func(embedding, source, repeated, document string) map[string][]json.RawMessage {
		t.Helper()
		g := &ruleProjectGenerated{}
		proof := ruleProjectCoverageControlProof("123.000000", "2026-12-01T00:00:00Z", embedding, source)
		first := ruleProjectCoverageControlRow(proof)
		if err := g.coverageWrite(first, proof); err != nil {
			t.Fatal(err)
		}
		proof.VersionXID = repeated
		proof.VersionID = "492fc7e1-13bb-4af5-ab79-28001ebde888"
		proof.EmbeddingID = "P-2"
		proof.Source = proof.VersionID + ":" + repeated + ":hash:Title: with colon"
		proof.Inputs = proof.Epoch + ":P-2:" + embedding + ":" + proof.Source
		fields := ruleProjectFields(ruleProjectCoverageControlRow(proof))
		fields["key"] = ruleProjectWriteJSON("P-2")
		second := ruleProjectWriteJSON(fields)
		if err := g.coverageWrite(second, proof); err != nil {
			t.Fatal(err)
		}
		version := ruleProjectWriteJSON(map[string]any{"id": "document-version", "doc_update_row": document})
		stamp, err := g.documentRowStamp(ruleProjectWriteJSON(document), document)
		if err != nil {
			t.Fatal(err)
		}
		g.writeField("artifact_versions", version, "doc_update_row", stamp)
		return (&ruleProjectBaseline{}).normalizeRowsWith(g, nil, map[string][]json.RawMessage{
			"artifact_versions": {version}, "search_coverage_issues": {first, second},
		})
	}
	first := normalize("42", "99", "99", "99")
	if !reflect.DeepEqual(first, normalize("142", "199", "199", "199")) {
		t.Fatal("equivalent repeated nested/document xids do not share the same world bijection")
	}
	for _, changed := range []map[string][]json.RawMessage{
		normalize("142", "199", "200", "199"),
		normalize("142", "142", "142", "142"),
		normalize("142", "199", "199", "200"),
	} {
		if reflect.DeepEqual(first, changed) {
			t.Fatal("a distinct xid was collapsed or a repeated xid was split")
		}
	}
}

func TestRuleProjectGeneratedWritesKeepSeedCoverageRaw(t *testing.T) {
	t.Parallel()
	proof := ruleProjectCoverageControlProof("123.000000", "2026-12-01T00:00:00Z", "42", "99")
	proof.Title = "2026-12-03T04:05:06Z: 00000000-0000-4000-8000-000000000001"
	proof.Source = proof.VersionID + ":99:hash:" + proof.Title
	proof.Inputs = proof.Epoch + ":P-1:42:" + proof.Source
	raw := ruleProjectCoverageControlRow(proof)
	seed := map[string][]json.RawMessage{"search_coverage_issues": {raw}}
	g := &ruleProjectGenerated{}
	g.prime(seed)
	if err := g.coverageWrites(t.Context(), nil, seed, seed); err != nil {
		t.Fatal(err)
	}
	rows := (&ruleProjectBaseline{}).normalizeRowsWith(g, seed, seed)
	if !bytes.Equal(rows["search_coverage_issues"][0], raw) {
		t.Fatalf("an unchanged seed coverage row changed: %s", rows["search_coverage_issues"][0])
	}
	for _, xid := range []string{"42", "99"} {
		if got := g.verifiedXID(xid); !bytes.Equal(got, ruleProjectWriteJSON(xid)) {
			t.Fatalf("seed xid %s lost its shared anchor: %s", xid, got)
		}
	}
	if bytes.Equal(g.verifiedXID("100"), g.verifiedXID("99")) {
		t.Fatal("a new physical xid was collapsed onto a seed anchor")
	}
}

func TestRuleProjectGeneratedWritesSelectCurrentPrimarySource(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedCopiedProjectOwners(t, database)
	const primary = "00000000-0000-4000-8000-000000000081"
	const other = "00000000-0000-4000-8000-000000000082"
	const olderID = "00000000-0000-4000-8000-000000000083"
	const latestID = "00000000-0000-4000-8000-000000000084"
	const otherID = "00000000-0000-4000-8000-000000000085"
	ruleProjectComparisonExec(t, database.Pool, `insert into artifacts(id,issue_key,project_key,slug,name,kind,is_primary,created_by)
		values ($1,'ACME-1','ACME','spec','Spec','doc',true,'{}'),
		       ($2,'ACME-1','ACME','notes','Notes','doc',false,'{}')`, primary, other)
	ruleProjectComparisonExec(t, database.Pool, `insert into artifact_versions(id,artifact_id,number,markdown,authors)
		values ($1,$4,1,'First draft','[]'), ($2,$4,2,'Current text','[]'), ($3,$5,99,'Other document','[]')`,
		olderID, latestID, otherID, primary, other)
	read := func() (json.RawMessage, ruleProjectCoverageProof) {
		t.Helper()
		var raw json.RawMessage
		var proof ruleProjectCoverageProof
		if err := database.Pool.QueryRow(t.Context(), `select to_jsonb(s) from search_coverage_issues s where key='ACME-1'`).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		if err := database.Pool.QueryRow(t.Context(), ruleProjectCoverageProofSQL, "ACME-1").Scan(&proof); err != nil {
			t.Fatal(err)
		}
		return raw, proof
	}
	raw, proof := read()
	if proof.VersionID != latestID {
		t.Fatalf("coverage selected version %s, want latest-primary %s", proof.VersionID, latestID)
	}
	var xid string
	if err := database.Pool.QueryRow(t.Context(), `select xmin::text from artifact_versions where id=$1`, latestID).Scan(&xid); err != nil {
		t.Fatal(err)
	}
	if proof.VersionXID != xid {
		t.Fatalf("coverage selected xmin %s, want current latest-primary xmin %s", proof.VersionXID, xid)
	}
	for _, id := range []string{olderID, otherID} {
		var actual string
		if err := database.Pool.QueryRow(t.Context(), `select xmin::text from artifact_versions where id=$1`, id).Scan(&actual); err != nil {
			t.Fatal(err)
		}
		if actual != xid {
			t.Fatalf("non-current fixture version %s has xmin %s, want shared xmin %s", id, actual, xid)
		}
		bad := proof
		bad.Source = id + ":" + xid + ":" + proof.ContentHash + ":" + proof.Title
		bad.Inputs = proof.Epoch + ":" + proof.EmbeddingID + ":" + proof.EmbeddingXID + ":" + bad.Source
		fields := ruleProjectFields(raw)
		fields["inputs"] = ruleProjectWriteJSON(bad.Inputs)
		if err := (&ruleProjectGenerated{}).coverageWrite(ruleProjectWriteJSON(fields), bad); err == nil {
			t.Fatalf("non-current version %s sharing current xmin was accepted", id)
		}
	}
	seed := map[string][]json.RawMessage{"search_coverage_issues": {raw}}
	ruleProjectComparisonExec(t, database.Pool, `update artifact_versions set markdown='Changed under the same id' where id=$1`, latestID)
	changed, next := read()
	if next.VersionID != latestID || next.VersionXID == xid {
		t.Fatalf("same-id text edit did not replace only the physical version: before=%+v after=%+v", proof, next)
	}
	if err := (&ruleProjectGenerated{}).coverageWrite(raw, next); err == nil {
		t.Fatal("a stale stored source survived a same-id text edit")
	}
	g := &ruleProjectGenerated{}
	g.prime(seed)
	after := map[string][]json.RawMessage{"search_coverage_issues": {changed}}
	if err := g.coverageWrites(t.Context(), database, seed, after); err != nil {
		t.Fatal(err)
	}
	rows := (&ruleProjectBaseline{}).normalizeRowsWith(g, seed, after)
	if !bytes.HasPrefix(ruleProjectFields(rows["search_coverage_issues"][0])["inputs"], []byte("{")) {
		t.Fatal("a changed coverage row was skipped because its issue key existed in the seed")
	}
	for _, sql := range []string{
		`update artifacts set is_primary=false where id='` + primary + `'`,
		`update artifacts set is_primary=true where id='` + primary + `'; delete from artifact_versions where artifact_id='` + primary + `'`,
	} {
		ruleProjectComparisonExec(t, database.Pool, sql)
		missing, proof := read()
		if proof.VersionID != "-" || proof.VersionXID != "-" {
			t.Fatalf("missing latest-primary version lost its sentinels: %+v", proof)
		}
		g := &ruleProjectGenerated{}
		g.prime(seed)
		after := map[string][]json.RawMessage{"search_coverage_issues": {missing}}
		if err := g.coverageWrites(t.Context(), database, seed, after); err != nil {
			t.Fatal(err)
		}
		rows := (&ruleProjectBaseline{}).normalizeRowsWith(g, seed, after)
		var inputs struct{ Value string }
		if err := json.Unmarshal(ruleProjectFields(rows["search_coverage_issues"][0])["inputs"], &inputs); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(inputs.Value, ":-:-:") {
			t.Fatalf("the final normalizer changed missing-version sentinels: %q", inputs.Value)
		}
	}
}

func TestRuleProjectGeneratedWritesKeepRecordedSourceExact(t *testing.T) {
	t.Parallel()
	normalize := func(source, created string) json.RawMessage {
		raw := ruleProjectWriteJSON(map[string]any{"key": "P-1", "source": source})
		rows := (&ruleProjectBaseline{}).normalizeRowsWith(&ruleProjectGenerated{}, nil, map[string][]json.RawMessage{
			"embedding_issue_sources": {raw},
			"issues":                  {ruleProjectWriteJSON(map[string]any{"key": "P-1", "created_at": created})},
		})
		fields := ruleProjectFields(rows["embedding_issue_sources"][0])
		if !bytes.Equal(fields["source"], ruleProjectWriteJSON(source)) {
			t.Fatalf("the final normalizer changed the recorded source: %s", fields["source"])
		}
		return ruleProjectWriteJSON(rows)
	}
	const source = "392fc7e1-13bb-4af5-ab79-28001ebde888:99:hash:Title: 2026-12-03T04:05:06Z: 00000000-0000-4000-8000-000000000001"
	g := &ruleProjectGenerated{}
	g.prime(map[string][]json.RawMessage{"embedding_issue_sources": {
		ruleProjectWriteJSON(map[string]any{"key": "P-1", "source": source}),
	}})
	if got := g.verifiedXID("99"); !bytes.Equal(got, ruleProjectWriteJSON("99")) {
		t.Fatalf("a raw recorded seed source lost its xid anchor: %s", got)
	}
	first := normalize(source, "2026-12-01T00:00:00Z")
	if !bytes.Equal(first, normalize(source, "2026-12-02T00:00:00Z")) {
		t.Fatal("non-source generated timestamps became strict")
	}
	for _, changed := range []string{
		strings.Replace(source, ":99:", ":100:", 1),
		strings.Replace(source, "392fc7e1", "492fc7e1", 1),
		strings.Replace(source, "2026-12-03", "2026-12-04", 1),
		strings.Replace(source, "000000000001", "000000000002", 1),
	} {
		if bytes.Equal(first, normalize(changed, "2026-12-02T00:00:00Z")) {
			t.Fatal("a recorded source change was canonicalized")
		}
	}
}

func TestRuleProjectGeneratedWritesReuseOnlyQualifiedVersionIDs(t *testing.T) {
	t.Parallel()
	normalize := func(id, parent, title string, seed, anchor bool, number int) map[string][]json.RawMessage {
		t.Helper()
		proof := ruleProjectCoverageControlProof("123.000000", "2026-12-01T00:00:00Z", "42", "99")
		proof.VersionID, proof.Title = id, title
		proof.Source = id + ":99:hash:" + title
		proof.Inputs = proof.Epoch + ":P-1:42:" + proof.Source
		version := ruleProjectWriteJSON(map[string]any{"id": id, "artifact_id": parent, "number": number, "markdown": "Complete version content", "authors": []any{}})
		proof.PrimaryID, proof.VersionArtifact, proof.VersionNumber, proof.VersionRow = parent, parent, number, version
		raw := ruleProjectCoverageControlRow(proof)
		after := map[string][]json.RawMessage{"artifact_versions": {version}, "search_coverage_issues": {raw}}
		before := map[string][]json.RawMessage{}
		if seed {
			before["artifact_versions"] = []json.RawMessage{version}
		}
		g := &ruleProjectGenerated{}
		g.prime(before)
		if anchor {
			g.prime(map[string][]json.RawMessage{"request": {ruleProjectWriteJSON(id)}})
		}
		if err := g.coverageWrite(raw, proof); err != nil {
			t.Fatal(err)
		}
		if err := g.deferCoverageVersion(raw, proof, before, after); err != nil {
			t.Fatal(err)
		}
		if _, exists := g.ids[id]; exists && !seed && !anchor {
			t.Fatal("coverage allocated the version identity before its ordinary row")
		}
		if !seed && !anchor && number == 2 {
			value := g.writes["search_coverage_issues"][string(raw)]["inputs"]
			if _, err := g.coverageVersionValue(raw, value); err == nil {
				t.Fatal("coverage reused an identity before observing the complete ordinary row")
			}
		}
		rows := (&ruleProjectBaseline{}).normalizeRowsWith(g, before, after)
		var inputs struct{ Value string }
		if err := json.Unmarshal(ruleProjectFields(rows["search_coverage_issues"][0])["inputs"], &inputs); err != nil {
			t.Fatal(err)
		}
		if !seed && !anchor && number == 2 && !strings.Contains(inputs.Value, ":"+g.ids[id]+":") {
			t.Fatal("coverage did not reuse its exact ordinary-row identity")
		}
		return rows
	}
	const first = "00000000-0000-4000-8000-000000000301"
	const second = "00000000-0000-4000-8000-000000000302"
	const parent = "00000000-0000-4000-8000-000000000303"
	want := normalize(first, parent, "Exact title", false, false, 2)
	if !reflect.DeepEqual(want, normalize(second, parent, "Exact title", false, false, 2)) {
		t.Fatal("qualified ordinary version identities did not correspond")
	}
	for _, name := range []string{"seed identity", "request identity", "wrong version", "source bytes", "parent sharing"} {
		t.Run(name, func(t *testing.T) {
			var left, right map[string][]json.RawMessage
			switch name {
			case "seed identity":
				left, right = normalize(first, parent, "Exact title", true, false, 2), normalize(second, parent, "Exact title", true, false, 2)
			case "request identity":
				left, right = normalize(first, parent, "Exact title", false, true, 2), normalize(second, parent, "Exact title", false, true, 2)
			case "wrong version":
				left, right = normalize(first, parent, "Exact title", false, false, 3), normalize(second, parent, "Exact title", false, false, 3)
			case "source bytes":
				left, right = normalize(first, parent, first, false, false, 2), normalize(second, parent, second, false, false, 2)
			case "parent sharing":
				left, right = want, normalize(second, second, "Exact title", false, false, 2)
			}
			if reflect.DeepEqual(left, right) {
				t.Fatal("version identity reuse erased a protected identity, source byte or sharing relationship")
			}
		})
	}
}

func TestRuleProjectGeneratedWritesRejectUnmatchedVersionRows(t *testing.T) {
	t.Parallel()
	proof := ruleProjectCoverageControlProof("123.000000", "2026-12-01T00:00:00Z", "42", "99")
	proof.PrimaryID, proof.VersionArtifact, proof.VersionNumber = "primary", "primary", 2
	version := ruleProjectWriteJSON(map[string]any{"id": proof.VersionID, "artifact_id": "primary", "number": 2, "markdown": "Complete row"})
	proof.VersionRow = version
	for _, name := range []string{"parent", "number", "content", "duplicate", "missing"} {
		t.Run(name, func(t *testing.T) {
			fields := ruleProjectFields(version)
			rows := []json.RawMessage{version}
			switch name {
			case "parent":
				fields["artifact_id"] = ruleProjectWriteJSON("other")
			case "number":
				fields["number"] = json.RawMessage("1")
			case "content":
				fields["markdown"] = ruleProjectWriteJSON("Changed row")
			case "duplicate":
				rows = append(rows, version)
			case "missing":
				rows = nil
			}
			if len(rows) != 0 {
				rows[0] = ruleProjectWriteJSON(fields)
			}
			if err := (&ruleProjectGenerated{}).deferCoverageVersion(ruleProjectCoverageControlRow(proof), proof, nil, map[string][]json.RawMessage{"artifact_versions": rows}); err == nil {
				t.Fatal("an unmatched complete latest-primary row qualified for identity reuse")
			}
		})
	}
}

func TestRuleProjectGeneratedWritesKeepCacheTimePartitions(t *testing.T) {
	t.Parallel()
	normalize := func(reverse, split, anchor bool) map[string][]json.RawMessage {
		t.Helper()
		var trees, texts []json.RawMessage
		for index, text := range []string{"A cache text.", "B cache text.", "C cache text.", "D cache text.", "E cache text."} {
			sum := pmdoc.TextSum(text)
			tree := pmdoc.DisplayTreeToStore(text, pmdoc.DisplayLatest)
			at := "2026-12-01T00:00:00Z"
			if split && index > 0 {
				at = "2026-12-01T00:00:01Z"
			}
			trees = append(trees, ruleProjectWriteJSON(map[string]any{
				"sum": `\x` + hex.EncodeToString(sum[:]), "tree": `\x` + hex.EncodeToString(tree),
				"mode": int(pmdoc.DisplayLatest), "version": pmdoc.DisplayTreeVersionNow(), "created_at": at,
			}))
			texts = append(texts, ruleProjectWriteJSON(map[string]any{"text": text}))
		}
		if reverse {
			slices.Reverse(trees)
		}
		after := map[string][]json.RawMessage{"text_trees": trees, "texts": texts,
			"shared_time": {json.RawMessage(`{"at":"2026-12-01T00:00:00Z"}`)}}
		g := &ruleProjectGenerated{}
		if anchor {
			g.prime(map[string][]json.RawMessage{"request": {json.RawMessage(`"2026-12-01T00:00:00Z"`)}})
		}
		if err := g.cacheWrites(nil, after, nil, nil); err != nil {
			t.Fatal(err)
		}
		if anchor && g.times["2026-12-01T00:00:00Z"] != "2026-12-01T00:00:00Z" {
			t.Fatal("cache registration overwrote a supplied timestamp anchor")
		}
		return (&ruleProjectBaseline{}).normalizeRowsWith(g, nil, after)
	}
	for _, split := range []bool{false, true} {
		if !reflect.DeepEqual(normalize(false, split, false), normalize(true, split, false)) {
			t.Fatal("concrete cache row order changed timestamp registration")
		}
	}
	if reflect.DeepEqual(normalize(false, false, false), normalize(false, true, false)) {
		t.Fatal("five shared timestamps became a one-plus-four partition")
	}
	normalize(true, true, true)
}

func ruleProjectSnapshotControlRows(snapshot, writer, retainedWriter, otherWriter, at string) (*ruleProjectSnapshotCapture, map[string][]json.RawMessage) {
	queue := func(id int64, xid, project string) ruleProjectSnapshotQueue {
		return ruleProjectSnapshotQueue{Project: &project, Row: ruleProjectWriteJSON(map[string]any{
			"id": id, "xid": xid, "kind": "issue", "issue_key": project + "-1",
			"artifact_id": nil, "item_id": nil, "old_search": nil,
		})}
	}
	before := &ruleProjectSnapshotCapture{
		Queue:            []ruleProjectSnapshotQueue{queue(7, writer, "P"), queue(8, retainedWriter, "P"), queue(9, otherWriter, "OTHER")},
		RestoredSequence: ruleProjectSnapshotSequence{LastValue: "9", IsCalled: true},
		Metadata:         ruleProjectSnapshotSequenceMetadata{CacheSize: 1, Increment: 1},
		route:            ruleProjectSnapshotRoute, project: "P",
	}
	after := map[string][]json.RawMessage{
		"search_term_totals": {ruleProjectWriteJSON(map[string]any{
			"project_key": "P", "items": 1, "snapshot": snapshot, "refreshed_at": at, "snapshot_at": at,
		})},
		"search_term_stats": {json.RawMessage(`{"project_key":"P","lexeme":"distinctive","ndoc":1}`)},
		"search_term_queue": {before.Queue[1].Row, before.Queue[2].Row},
		"writer_anchor":     {ruleProjectWriteJSON(map[string]any{"xid": writer})},
	}
	return before, after
}

func TestRuleProjectGeneratedWritesProveSnapshotCorrespondence(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	base := &ruleProjectBaseline{xids: map[string]map[string]bool{
		"search_term_queue": {"xid": true}, "writer_anchor": {"xid": true},
	}}
	normalize := func(snapshot, writer, retainedWriter, otherWriter, at string) []byte {
		t.Helper()
		before, after := ruleProjectSnapshotControlRows(snapshot, writer, retainedWriter, otherWriter, at)
		g := &ruleProjectGenerated{}
		if err := g.snapshotWrites(t.Context(), database, nil, after, before, before.RestoredSequence); err != nil {
			t.Fatal(err)
		}
		if len(g.xids) != 0 {
			t.Fatal("snapshot boundaries or queue writers acquired an early xid correspondence")
		}
		rows := base.normalizeRowsWith(g, nil, after)
		want := json.RawMessage(`{"valid":true,"non_null":true,"mode_predicate":false,"sequence_unchanged":true,"drained_queue_ids":[7],"retained_project_queue_ids":[8]}`)
		var proof ruleProjectSnapshotProof
		if err := json.Unmarshal(ruleProjectFields(rows["search_term_totals"][0])["snapshot"], &proof); err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(ruleProjectWriteJSON(proof), want) {
			t.Fatalf("the normalized row lost its nonempty drain/retain proof: %s", ruleProjectWriteJSON(proof))
		}
		return ruleProjectWriteJSON([]any{rows, base.normalizeRowsWith(g, nil, before.rows())})
	}
	first := normalize("100:103:100", "101", "100", "99", "2026-12-01T00:00:00Z")
	for _, got := range [][]byte{
		normalize("200:203:200", "201", "200", "199", "2026-12-02T00:00:00Z"),
		normalize("4294967396:4294967399:4294967396", "4294967397", "4294967396", "4294967395", "2026-12-03T00:00:00Z"),
	} {
		if !bytes.Equal(first, got) {
			t.Fatal("corresponding refreshes differ under the shared full-width xid/time maps")
		}
	}
}

func TestRuleProjectGeneratedWritesRejectUnprovenSnapshots(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	validBefore, validAfter := ruleProjectSnapshotControlRows("100:103:100", "101", "100", "99", "2026-12-01T00:00:00Z")
	valid := &ruleProjectGenerated{}
	if err := valid.snapshotWrites(t.Context(), database, nil, validAfter, validBefore, validBefore.RestoredSequence); err != nil {
		t.Fatal(err)
	}
	want := (&ruleProjectBaseline{}).normalizeRowsWith(valid, nil, validAfter)
	for _, name := range []string{
		"visibility-only mutation", "NULL flip", "invalid bounds", "unordered xip", "duplicate xip", "out-of-range xip", "overflow",
		"unequal timestamps", "unobserved drain", "first sequence call", "changed retained row", "missing other-project row", "unobserved explicit id",
		"pre-read allocation", "cache mismatch", "increment mismatch", "cycle mismatch", "artifact removal route",
		"wrong request project", "other-project totals update", "unaccounted removal",
	} {
		t.Run(name, func(t *testing.T) {
			before, after := ruleProjectSnapshotControlRows("100:103:100", "101", "100", "99", "2026-12-01T00:00:00Z")
			sequence := before.RestoredSequence
			fields := ruleProjectFields(after["search_term_totals"][0])
			switch name {
			case "visibility-only mutation":
				fields["snapshot"] = ruleProjectWriteJSON("100:103:100,101")
			case "NULL flip":
				fields["snapshot"] = json.RawMessage("null")
			case "invalid bounds":
				fields["snapshot"] = ruleProjectWriteJSON("103:100:")
			case "unordered xip":
				fields["snapshot"] = ruleProjectWriteJSON("100:103:102,100")
			case "duplicate xip":
				fields["snapshot"] = ruleProjectWriteJSON("100:103:100,100")
			case "out-of-range xip":
				fields["snapshot"] = ruleProjectWriteJSON("100:103:103")
			case "overflow":
				fields["snapshot"] = ruleProjectWriteJSON("100:18446744073709551616:")
			case "unequal timestamps":
				fields["snapshot_at"] = ruleProjectWriteJSON("2026-12-01T00:00:01Z")
			case "unobserved drain", "pre-read allocation":
				sequence.LastValue = "10"
			case "first sequence call":
				before.RestoredSequence.IsCalled = false
			case "changed retained row":
				retained := ruleProjectFields(after["search_term_queue"][0])
				retained["old_search"] = ruleProjectWriteJSON("")
				after["search_term_queue"][0] = ruleProjectWriteJSON(retained)
			case "missing other-project row":
				after["search_term_queue"] = after["search_term_queue"][:1]
			case "unobserved explicit id":
				added := ruleProjectFields(before.Queue[0].Row)
				added["id"] = json.RawMessage("10")
				after["search_term_queue"] = append(after["search_term_queue"], ruleProjectWriteJSON(added))
			case "cache mismatch":
				before.Metadata.CacheSize = 2
			case "increment mismatch":
				before.Metadata.Increment = 2
			case "cycle mismatch":
				before.Metadata.Cycle = true
			case "artifact removal route":
				before.route = "DELETE /api/v2/artifacts/{id}"
			case "wrong request project":
				before.project = "OTHER"
			case "other-project totals update":
				other := ruleProjectFields(after["search_term_totals"][0])
				other["project_key"] = ruleProjectWriteJSON("OTHER")
				after["search_term_totals"] = append(after["search_term_totals"], ruleProjectWriteJSON(other))
			case "unaccounted removal":
				after["search_term_queue"] = after["search_term_queue"][1:]
			}
			after["search_term_totals"][0] = ruleProjectWriteJSON(fields)
			g := &ruleProjectGenerated{}
			proofErr := g.snapshotWrites(t.Context(), database, nil, after, before, sequence)
			rows := (&ruleProjectBaseline{}).normalizeRowsWith(g, nil, after)
			if reflect.DeepEqual(rows, want) {
				t.Fatal("an invalid snapshot transition reached downstream correspondence")
			}
			if proofErr == nil && name != "NULL flip" {
				t.Fatalf("an unproven snapshot was substituted: %s", rows["search_term_totals"][0])
			}
			if len(g.xids) != 0 {
				t.Fatal("an unproven snapshot changed the shared xid map")
			}
		})
	}
}

func TestRuleProjectGeneratedWritesKeepSnapshotStateAndCounts(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	base := &ruleProjectBaseline{xids: map[string]map[string]bool{
		"search_term_queue": {"xid": true}, "writer_anchor": {"xid": true},
	}}
	normalize := func(before *ruleProjectSnapshotCapture, after map[string][]json.RawMessage) []byte {
		t.Helper()
		g := &ruleProjectGenerated{}
		if err := g.snapshotWrites(t.Context(), database, nil, after, before, before.RestoredSequence); err != nil {
			t.Fatal(err)
		}
		return ruleProjectWriteJSON([]any{base.normalizeRowsWith(g, nil, after), base.normalizeRowsWith(g, nil, before.rows())})
	}
	before, after := ruleProjectSnapshotControlRows("100:103:100", "101", "100", "99", "2026-12-02T00:00:00Z")
	want := normalize(before, after)
	for _, name := range []string{"items", "ndoc", "writer xid sharing"} {
		t.Run(name, func(t *testing.T) {
			before, after := ruleProjectSnapshotControlRows("100:103:100", "101", "100", "99", "2026-12-02T00:00:00Z")
			switch name {
			case "items":
				fields := ruleProjectFields(after["search_term_totals"][0])
				fields["items"] = json.RawMessage("2")
				after["search_term_totals"][0] = ruleProjectWriteJSON(fields)
			case "ndoc":
				after["search_term_stats"][0] = json.RawMessage(`{"project_key":"P","lexeme":"distinctive","ndoc":2}`)
			case "writer xid sharing":
				after["writer_anchor"][0] = json.RawMessage(`{"xid":"102"}`)
			}
			if bytes.Equal(want, normalize(before, after)) {
				t.Fatal("snapshot correspondence erased a count or writer-xid relationship")
			}
		})
	}
	prior := json.RawMessage(`{"project_key":"P","items":0,"snapshot":"90:90:","refreshed_at":"2026-12-01T00:00:00Z","snapshot_at":"2026-12-01T00:00:00Z"}`)
	before.Totals = []json.RawMessage{prior}
	g := &ruleProjectGenerated{}
	if err := g.snapshotWrites(t.Context(), database, nil, after, before, before.RestoredSequence); err != nil {
		t.Fatal(err)
	}
	var proof ruleProjectSnapshotProof
	if err := json.Unmarshal(ruleProjectFields(base.normalizeRowsWith(g, nil, after)["search_term_totals"][0])["snapshot"], &proof); err != nil {
		t.Fatal(err)
	}
	if !proof.ModePredicate {
		t.Fatal("the proof lost the pre-state step predicate")
	}
	seed := map[string][]json.RawMessage{"search_term_totals": {prior}}
	unchanged := &ruleProjectSnapshotCapture{Totals: seed["search_term_totals"], RestoredSequence: before.RestoredSequence,
		Metadata: before.Metadata, route: before.route, project: before.project}
	for _, name := range []string{"snapshot", "refreshed_at", "snapshot_at", "items"} {
		fields := ruleProjectFields(prior)
		switch name {
		case "snapshot":
			fields[name] = ruleProjectWriteJSON("90:91:")
		case "items":
			fields[name] = json.RawMessage("1")
		default:
			fields[name] = ruleProjectWriteJSON("2026-12-02T00:00:00Z")
		}
		changed := map[string][]json.RawMessage{"search_term_totals": {ruleProjectWriteJSON(fields)}}
		if err := (&ruleProjectGenerated{}).snapshotWrites(t.Context(), database, seed, changed, unchanged, unchanged.RestoredSequence); err == nil {
			t.Fatalf("a no-op step changed the seed %s", name)
		}
	}
}

func TestRuleProjectGeneratedWritesKeepNullSnapshotsExact(t *testing.T) {
	t.Parallel()
	for _, raw := range []json.RawMessage{
		json.RawMessage(`{"project_key":"P","items":0,"snapshot":null,"refreshed_at":"2026-12-01T00:00:00Z","snapshot_at":null}`),
		json.RawMessage(`{"project_key":"P","items":0,"snapshot":"90:90:","refreshed_at":"2026-12-01T00:00:00Z","snapshot_at":"2026-12-01T00:00:00Z"}`),
	} {
		seed := map[string][]json.RawMessage{"search_term_totals": {raw}}
		before := &ruleProjectSnapshotCapture{Totals: seed["search_term_totals"]}
		g := &ruleProjectGenerated{}
		if err := g.snapshotWrites(t.Context(), nil, seed, seed, before, before.RestoredSequence); err != nil {
			t.Fatal(err)
		}
		fields := ruleProjectFields((&ruleProjectBaseline{}).normalizeRowsWith(g, seed, seed)["search_term_totals"][0])
		for _, column := range []string{"snapshot", "snapshot_at", "refreshed_at", "items"} {
			if !bytes.Equal(fields[column], ruleProjectFields(raw)[column]) {
				t.Fatalf("an unchanged seed field %s was substituted", column)
			}
		}
	}
}

func ruleProjectSnapshotControlOrigin(t *testing.T, database *store.Store, last int64, called bool) *ruleProjectSnapshot {
	t.Helper()
	var name string
	if err := database.Pool.QueryRow(t.Context(), `select relname::text from pg_class
 where oid=pg_get_serial_sequence('public.search_term_queue', 'id')::regclass`).Scan(&name); err != nil {
		t.Fatal(err)
	}
	return &ruleProjectSnapshot{sequences: []ruleProjectSequenceSnapshot{{name: name, last: last, called: called}}}
}

func TestRuleProjectGeneratedWritesCaptureSnapshotState(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedCopiedProjectOwners(t, database)
	ruleProjectComparisonExec(t, database.Pool, `delete from search_term_queue;
 insert into search_term_queue(id, xid, kind, issue_key, old_search)
 values (7, '4294967397'::xid8, 'issue', 'ACME-1', null)`)
	ruleProjectComparisonExec(t, database.Pool, `select setval(pg_get_serial_sequence('public.search_term_queue', 'id'), 7, false)`)
	origin := ruleProjectSnapshotControlOrigin(t, database, 7, false)
	before, err := captureRuleProjectSnapshots(t.Context(), database, origin, ruleProjectSnapshotRoute,
		httptest.NewRequest("POST", "/api/v2/projects/ACME/related-searches", nil))
	if err != nil {
		t.Fatal(err)
	}
	if before.RestoredSequence != (ruleProjectSnapshotSequence{LastValue: "7", IsCalled: false}) ||
		len(before.Queue) != 1 || before.Queue[0].Project == nil || *before.Queue[0].Project != "ACME" {
		t.Fatalf("capture lost the resolved project or origin counter: %+v", before)
	}
	var queued ruleProjectSnapshotQueueIdentity
	if err := json.Unmarshal(before.Queue[0].Row, &queued); err != nil {
		t.Fatal(err)
	}
	if queued.ID != 7 || queued.XID != "4294967397" {
		t.Fatalf("capture changed the stored top-level xid8: %+v", queued)
	}
	sequence, err := before.sequenceAfter(t.Context(), database)
	if err != nil || sequence != before.RestoredSequence {
		t.Fatalf("idle sequence = %+v, %v", sequence, err)
	}
	ruleProjectComparisonExec(t, database.Pool, `select nextval(pg_get_serial_sequence('public.search_term_queue', 'id'))`)
	sequence, err = before.sequenceAfter(t.Context(), database)
	if err != nil || sequence.LastValue != "7" || !sequence.IsCalled || sequence == before.RestoredSequence {
		t.Fatalf("the first allocation was not observed: %+v, %v", sequence, err)
	}
}

func ruleProjectSnapshotControlBase() *ruleProjectBaseline {
	return &ruleProjectBaseline{columns: map[string][]string{
		"search_term_totals": {"project_key", "items", "refreshed_at", "snapshot", "snapshot_at"},
		"search_term_stats":  {"project_key", "lexeme", "ndoc"},
		"search_term_queue":  {"id", "kind", "issue_key", "artifact_id", "item_id", "old_search", "xid"},
	}, xids: map[string]map[string]bool{"search_term_queue": {"xid": true}}}
}

func TestRuleProjectGeneratedWritesSnapshotCaptureFeedsBaseRows(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedCopiedProjectOwners(t, database)
	origin := ruleProjectCapture(t, database, database, t.TempDir())
	if err := origin.restore(t.Context(), database); err != nil {
		t.Fatal(err)
	}
	base := ruleProjectSnapshotControlBase()
	seed := base.rows(t, database.Pool)
	before, err := captureRuleProjectSnapshots(t.Context(), database, origin, ruleProjectSnapshotRoute,
		httptest.NewRequest("POST", "/api/v2/projects/ACME/related-searches", nil))
	if err != nil {
		t.Fatal(err)
	}
	if len(before.Queue) < 2 {
		t.Fatal("the actual capture needs target and other-project queue rows")
	}
	refreshed, err := refreshSearchTermStats(t.Context(), database.Pool, "ACME")
	if err != nil || refreshed.Mode != searchTermModeFull {
		t.Fatalf("full refresh = %+v, %v", refreshed, err)
	}
	after := base.rows(t, database.Pool)
	sequence, err := before.sequenceAfter(t.Context(), database)
	if err != nil {
		t.Fatal(err)
	}
	g := &ruleProjectGenerated{}
	g.prime(seed)
	if err := g.snapshotWrites(t.Context(), database, seed, after, before, sequence); err != nil {
		t.Fatal(err)
	}
	rows := base.normalizeRowsWith(g, seed, after)
	var proof ruleProjectSnapshotProof
	if err := json.Unmarshal(ruleProjectFields(rows["search_term_totals"][0])["snapshot"], &proof); err != nil {
		t.Fatal(err)
	}
	if !proof.Valid || len(proof.DrainedQueueIDs) == 0 || len(after["search_term_queue"]) == 0 {
		t.Fatalf("actual base-row wiring lost its nonempty drain/retain proof: %+v", proof)
	}
}

func TestRuleProjectGeneratedWritesRejectSnapshotDefaultMismatch(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedCopiedProjectOwners(t, database)
	origin := ruleProjectSnapshotControlOrigin(t, database, 6, true)
	request := httptest.NewRequest("POST", "/api/v2/projects/ACME/related-searches", nil)
	before, err := captureRuleProjectSnapshots(t.Context(), database, origin, ruleProjectSnapshotRoute, request)
	if err != nil {
		t.Fatal(err)
	}
	for _, wrong := range []string{"0", "nextval('search_term_queue_wrong_seq'::regclass)"} {
		if strings.Contains(wrong, "wrong_seq") {
			ruleProjectComparisonExec(t, database.Pool, `create sequence search_term_queue_wrong_seq`)
		}
		ruleProjectComparisonExec(t, database.Pool, `alter table search_term_queue alter column id set default `+wrong)
		if _, err := captureRuleProjectSnapshots(t.Context(), database, origin, ruleProjectSnapshotRoute, request); err == nil {
			t.Fatal("capture accepted a default unrelated to its owned sequence")
		}
		if _, err := before.sequenceAfter(t.Context(), database); err == nil {
			t.Fatal("the final sequence read accepted a changed default")
		}
	}
}

func TestRuleProjectGeneratedWritesRejectAllocationBeforePreRead(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedCopiedProjectOwners(t, database)
	ruleProjectComparisonExec(t, database.Pool, `delete from search_term_queue`)
	ruleProjectComparisonExec(t, database.Pool, `select setval(pg_get_serial_sequence('public.search_term_queue', 'id'), 6, true)`)
	origin := ruleProjectSnapshotControlOrigin(t, database, 6, true)
	base := ruleProjectSnapshotControlBase()
	seed := base.rows(t, database.Pool)
	writer, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Rollback(t.Context())
	var id int64
	if err := writer.QueryRow(t.Context(), `insert into search_term_queue(kind, issue_key)
 values ('issue', 'ACME-1') returning id`).Scan(&id); err != nil || id != 7 {
		t.Fatalf("pending allocation = %d, %v", id, err)
	}
	before, err := captureRuleProjectSnapshots(t.Context(), database, origin, ruleProjectSnapshotRoute,
		httptest.NewRequest("POST", "/api/v2/projects/ACME/related-searches", nil))
	if err != nil {
		t.Fatal(err)
	}
	if len(before.Queue) != 0 {
		t.Fatal("the pre-read saw the pending row")
	}
	preReadSequence, err := before.sequenceAfter(t.Context(), database)
	if err != nil {
		t.Fatal(err)
	}
	if err := writer.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	refreshed, err := refreshSearchTermStats(t.Context(), database.Pool, "ACME")
	if err != nil || refreshed.Mode != searchTermModeFull {
		t.Fatalf("full refresh = %+v, %v", refreshed, err)
	}
	after := base.rows(t, database.Pool)
	postSequence, err := before.sequenceAfter(t.Context(), database)
	if err != nil {
		t.Fatal(err)
	}
	if len(after["search_term_queue"]) != 0 || preReadSequence != postSequence || postSequence == before.RestoredSequence {
		t.Fatalf("the fixture did not isolate an inserted-and-drained writer: origin=%+v pre=%+v post=%+v", before.RestoredSequence, preReadSequence, postSequence)
	}
	g := &ruleProjectGenerated{}
	if err := g.snapshotWrites(t.Context(), database, seed, after, before, postSequence); err == nil {
		t.Fatal("an insertion absent from both captures acquired snapshot correspondence")
	}
	rows := base.normalizeRowsWith(g, seed, after)
	if !bytes.Equal(ruleProjectFields(rows["search_term_totals"][0])["snapshot"], ruleProjectFields(after["search_term_totals"][0])["snapshot"]) {
		t.Fatal("the rejected allocation still changed the raw snapshot")
	}
}

func TestRuleProjectGeneratedWritesWithholdSnapshotsOutsideRelatedSearch(t *testing.T) {
	t.Parallel()
	for _, route := range []string{"DELETE /api/v2/artifacts/{id}", "POST /api/v2/issues"} {
		before, err := captureRuleProjectSnapshots(t.Context(), nil, nil, route,
			httptest.NewRequest("POST", "/api/v2/projects/P/related-searches", nil))
		if err != nil || before != nil {
			t.Fatalf("an unclosed route obtained a capture: %s, %+v, %v", route, before, err)
		}
		_, after := ruleProjectSnapshotControlRows("100:103:100", "101", "100", "99", "2026-12-01T00:00:00Z")
		g := &ruleProjectGenerated{}
		if err := g.snapshotWrites(t.Context(), nil, nil, after, before, ruleProjectSnapshotSequence{}); err != nil {
			t.Fatal(err)
		}
		rows := (&ruleProjectBaseline{}).normalizeRowsWith(g, nil, after)
		if !bytes.Equal(ruleProjectFields(rows["search_term_totals"][0])["snapshot"], ruleProjectWriteJSON("100:103:100")) {
			t.Fatal("another route acquired snapshot correspondence")
		}
	}
}
