package delivery

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"text/scanner"
)

func windowWritersOnly(query string, nodes []any, readers map[string]bool) []any {
	if !strings.Contains(query, "writersOnly:true") {
		return nodes
	}
	kept := []any{}
	for _, node := range nodes {
		review, _ := node.(map[string]any)
		author, _ := review["author"].(map[string]any)
		if login, _ := author["login"].(string); readers[login] {
			continue
		}
		kept = append(kept, node)
	}
	return kept
}

type windowQuerySelection []windowQueryField

type windowQueryField struct {
	name, responseName, onType, text string
	children                         windowQuerySelection
}

type windowQueryParser struct {
	source string
	scan   scanner.Scanner
	token  rune
	err    error
}

func parseWindowQuery(source string) (windowQuerySelection, error) {
	p := windowQueryParser{source: source}
	p.scan.Init(strings.NewReader(source))
	p.scan.Mode = scanner.ScanIdents | scanner.ScanStrings
	p.scan.Whitespace |= 1 << ','
	p.scan.Error = func(_ *scanner.Scanner, message string) { p.fail(message) }
	p.next()
	if p.token == scanner.Ident && p.scan.TokenText() == "query" {
		p.next()
		if p.token == scanner.Ident {
			p.next()
		}
		p.arguments()
	}
	selection := p.selection()
	if p.token != scanner.EOF {
		p.fail("expected end of query")
	}
	return selection, p.err
}

func (p *windowQueryParser) fail(message string) {
	if p.err == nil {
		p.err = fmt.Errorf("fixture GraphQL at %s: %s, got %q", p.scan.Position, message, p.scan.TokenText())
	}
}

func (p *windowQueryParser) next() {
	p.token = p.scan.Scan()
	switch p.token {
	case '@':
		p.fail("directives are unsupported")
	case '#':
		p.fail("comments are unsupported")
	}
}

func (p *windowQueryParser) consume(token rune) bool {
	if p.token != token {
		p.fail("expected " + scanner.TokenString(token))
		return false
	}
	p.next()
	return p.err == nil
}

func (p *windowQueryParser) name() string {
	name := p.scan.TokenText()
	if !p.consume(scanner.Ident) {
		return ""
	}
	return name
}

func (p *windowQueryParser) arguments() {
	if p.token != '(' {
		return
	}
	p.next()
	for depth := 1; p.err == nil && depth > 0; p.next() {
		switch p.token {
		case '(':
			depth++
		case ')':
			depth--
		case scanner.EOF:
			p.fail("unterminated arguments")
		}
	}
}

func (p *windowQueryParser) selection() windowQuerySelection {
	if !p.consume('{') {
		return nil
	}
	var fields windowQuerySelection
	for p.err == nil && p.token != '}' {
		start := p.scan.Position.Offset
		var field windowQueryField
		if p.token == '.' {
			if !p.consume('.') || !p.consume('.') || !p.consume('.') || p.name() != "on" {
				p.fail("only inline fragments with a type condition are supported")
				break
			}
			field.onType = p.name()
			field.children = p.selection()
		} else {
			field.responseName = p.name()
			field.name = field.responseName
			if p.token == ':' {
				p.next()
				field.name = p.name()
			}
			p.arguments()
			if p.token == '{' {
				field.children = p.selection()
			}
		}
		if p.err == nil {
			field.text = p.source[start:p.scan.Position.Offset]
			fields = append(fields, field)
		}
	}
	p.consume('}')
	return fields
}

func windowFixtureQuery(t *testing.T, w http.ResponseWriter, source string) windowQuerySelection {
	t.Helper()
	selection, err := parseWindowQuery(source)
	if err != nil {
		t.Error(err)
		http.Error(w, err.Error(), http.StatusBadRequest)
		return nil
	}
	return selection
}

func (s windowQuerySelection) field(name string) windowQueryField {
	for _, field := range s {
		if field.responseName == name {
			return field
		}
	}
	return windowQueryField{}
}

func (s windowQuerySelection) at(path ...string) windowQuerySelection {
	for _, name := range path {
		s = s.field(name).children
	}
	return s
}

func (s windowQuerySelection) selectedFields(object map[string]any, fields map[string]windowQueryField) {
	for _, field := range s {
		if field.onType != "" {
			if field.onType == object["__typename"] || field.onType == "Node" && object["id"] != nil {
				field.children.selectedFields(object, fields)
			}
			continue
		}
		if prior, exists := fields[field.responseName]; exists {
			field.children = slices.Concat(prior.children, field.children)
		}
		fields[field.responseName] = field
	}
}

func (s windowQuerySelection) projectObject(object map[string]any, readers map[string]bool) map[string]any {
	if object == nil {
		return nil
	}
	fields := make(map[string]windowQueryField, len(s))
	s.selectedFields(object, fields)
	answered := make(map[string]any, len(fields))
	for _, field := range fields {
		value, present := object[field.name]
		if !present {
			continue
		}
		value = windowFixtureFieldValue(field, value, readers)
		answered[field.responseName] = field.children.project(value, readers)
	}
	return answered
}

func windowFixtureFieldValue(field windowQueryField, value any, readers map[string]bool) any {
	record, _ := value.(map[string]any)
	nodes, ok := record["nodes"].([]any)
	if !ok {
		return value
	}
	switch field.name {
	case "latestOpinionatedReviews":
		nodes = windowWritersOnly(field.text, nodes, readers)
	default:
		return value
	}
	filtered := maps.Clone(record)
	filtered["nodes"] = nodes
	return filtered
}

func (s windowQuerySelection) project(value any, readers map[string]bool) any {
	switch value := value.(type) {
	case map[string]any:
		return s.projectObject(value, readers)
	case []any:
		answered := slices.Clone(value)
		for i, node := range value {
			answered[i] = s.project(node, readers)
		}
		return answered
	case []map[string]any:
		answered := slices.Clone(value)
		for i, node := range value {
			answered[i] = s.projectObject(node, readers)
		}
		return answered
	default:
		return value
	}
}

func TestWindowFixtureProjectsPullRequestFields(t *testing.T) {
	query := `query {
		repository(owner:"acme",name:"widgets") {
			p0:pullRequest(number:7) {
				number potentialMergeCommit{oid}
				readinessHead:statusCheckRollup{contexts{nodes{... on StatusContext{state}}}}
			}
			p1:pullRequest(number:8) { state }
		}
	}`
	fields, err := parseWindowQuery(query)
	if err != nil {
		t.Fatal(err)
	}
	pull := map[string]any{
		"number": 7, "potentialMergeCommit": nil, "state": "OPEN", "readinessHead": "wrong source",
		"statusCheckRollup": map[string]any{"contexts": map[string]any{"nodes": []any{
			map[string]any{"__typename": "StatusContext", "state": "SUCCESS", "id": "unselected"},
			map[string]any{"__typename": "CheckRun", "state": "wrong type"},
		}}},
	}
	got := fields.at("repository", "p0").projectObject(pull, nil)
	want := `{"number":7,"potentialMergeCommit":null,"readinessHead":{"contexts":{"nodes":[{"state":"SUCCESS"},{}]}}}`
	encoded, err := json.Marshal(got)
	if err != nil || string(encoded) != want {
		t.Fatalf("pull request projection = %v, want number, explicit null test merge and readinessHead", got)
	}
	sibling := fields.at("repository", "p1").projectObject(pull, nil)
	if len(sibling) != 1 || sibling["state"] != "OPEN" {
		t.Fatalf("sibling projection = %v, want state", sibling)
	}
}

func TestWindowFixtureProjectsNestedFieldsAndAliases(t *testing.T) {
	query := `query{repository{p0:pullRequest(number:7){
		state:mergeable baseRef{target{oid}} baseRef{target{short:oid}} labels{edges{item:node{name}}}
	}}}`
	pull := map[string]any{
		"state": "OPEN", "mergeable": "MERGEABLE",
		"baseRef": map[string]any{"name": "main", "target": map[string]any{"oid": "base", "message": "extra"}},
		"labels": map[string]any{"edges": []any{
			map[string]any{"cursor": "next", "node": map[string]any{"name": "ready", "color": "green"}},
			nil,
		}},
	}
	fields, err := parseWindowQuery(query)
	if err != nil {
		t.Fatal(err)
	}
	got := fields.at("repository", "p0").projectObject(pull, nil)
	if got["state"] != "MERGEABLE" {
		t.Errorf("alias state = %v, want source field mergeable", got["state"])
	}
	want := `{"baseRef":{"target":{"oid":"base","short":"base"}},"labels":{"edges":[{"item":{"name":"ready"}},null]},"state":"MERGEABLE"}`
	encoded, err := json.Marshal(got)
	if err != nil || string(encoded) != want {
		t.Errorf("nested projection = %s (%v), want %s", encoded, err, want)
	}
	for _, sample := range []struct{ query, errorText string }{
		{`{pullRequest{number ...Other state}}`, "only inline fragments"},
		{`{pullRequest{number @skip(if:true) state}}`, "directives are unsupported"},
		{"{pullRequest{number # skipped\n state}}", "comments are unsupported"},
	} {
		if _, err := parseWindowQuery(sample.query); err == nil || !strings.Contains(err.Error(), sample.errorText) {
			t.Errorf("parse %q: %v, want %q", sample.query, err, sample.errorText)
		}
	}
}

// A newer event fences the list's write. A retained subject then gets a fresh
// direct read during the same pass; a nonretained subject does not.
func TestAFencedListWriteOnlyRereadsRetainedSubjects(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		decision any
		retained bool
	}{
		{"approved", "APPROVED", true},
		{"no review decision", nil, true},
		{"no readiness observation", nil, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, fake := newReadinessTestReconcile(t)
			fixture := readinessTestPull("MERGEABLE", "base")
			fixture["reviewDecision"] = row.decision
			fake.pulls = []map[string]any{fixture}
			if row.retained {
				primeReadiness(t, r)
				want := row.decision
				if want == nil {
					want = "NONE"
				}
				if got := readGitHubReadinessTest(t, r)["review"]; got != want {
					t.Fatalf("setup: readiness review = %v, want %v", got, want)
				}
			} else if err := r.Pass(t.Context()); err != nil {
				t.Fatal(err)
			}

			fresh := windowTestPull(7, "main")
			fresh["reviewDecision"], fresh["isDraft"] = row.decision, true
			fresh["stack"] = map[string]any{"number": 80, "baseRefName": "main"}
			fake.direct[7] = fresh
			fake.beforeList = sync.OnceFunc(func() {
				if _, err := RecordWindowEnvelope(t.Context(), r.pool, []string{"acme/widgets"}, `{"kind":"pr","action":"converted_to_draft","repo":"acme/widgets","number":"7","head_sha":"head-7"}`); err != nil {
					t.Error(err)
				}
			})
			before := fake.directReads
			if err := r.Pass(t.Context()); err != nil {
				t.Fatal(err)
			}
			var draft bool
			var stack int
			if err := r.pool.QueryRow(t.Context(), `select draft, coalesce(stack_number, 0)
				from pull_request_window_facts where repo = 'acme/widgets' and number = 7`).Scan(&draft, &stack); err != nil {
				t.Fatal(err)
			}
			wantReads, wantStack := 0, 0
			if row.retained {
				wantReads, wantStack = 1, 80
			}
			if got := fake.directReads - before; !draft || stack != wantStack || got != wantReads {
				t.Fatalf("after fenced list: draft=%t stack=%d direct reads=%d; want draft=true stack=%d direct reads=%d", draft, stack, got, wantStack, wantReads)
			}
		})
	}
}

// A dismissal invalidates the observed approval immediately. A refused
// targeted read must not restore it; the next complete readiness sweep can
// record GitHub's answer even though it is no longer an approving decision.
func TestARefusedReadinessRepairLeavesADismissedApprovalUnread(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newReadinessTestReconcile(t)
	fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
	primeReadiness(t, r)
	requireReview := func(step, want string) {
		t.Helper()
		got := readGitHubReadinessTest(t, r)["review"]
		if got != want {
			t.Fatalf("%s: observed review=%v, want %q", step, got, want)
		}
	}
	requireReview("setup", "APPROVED")
	in := &Intake{pool: r.pool, github: r.github, attributor: NewAttributor(),
		windowRepos: []string{"acme/widgets"}, heldDurable: heldDurable{tuning: tuningFor(t)}}
	body := windowReviewBody(7, 701, "bob", "dismissed", "head-7", "head-7", "2026-09-03T12:03:00Z")
	body["action"] = "dismissed"
	wake := listenConn(t, ctx, r.pool, MergeWindowRefreshChannel)
	event := windowBodyEnvelope(t, "dismissed", "pr.7.review", "pull_request_review", body)
	if _, err := in.route(ctx, nil, event); err != nil {
		t.Fatal(err)
	}
	nextNotification(t, wake, "the committed dismissal's refresh wake")
	requireReview("dismissal before repair", "")
	fake.directRefused = true
	if _, err := r.refreshGitHubReadiness(ctx); err == nil {
		t.Fatal("the refused readiness repair reported success")
	}
	requireReview("after refusal", "")

	pull := readinessTestPull("MERGEABLE", "base")
	pull["reviewDecision"] = "REVIEW_REQUIRED"
	fake.directRefused = false
	fake.pulls, fake.direct[7] = []map[string]any{pull}, pull
	if err := r.sweepGitHubReadiness(ctx); err != nil {
		t.Fatal(err)
	}
	requireReview("after the sweep", "REVIEW_REQUIRED")
}
