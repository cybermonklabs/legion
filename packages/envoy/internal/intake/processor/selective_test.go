package processor

//ci:reads packages/envoy/scripts/fixtures/github/** selectiveCorpus reads every golden and recorded webhook body
//ci:reads packages/envoy/internal/contracts/testdata/** selectiveCorpus reads the existing contract payload corpus
//ci:reads packages/envoy/internal/contracts/normalize_test.go slackMapperInputs reads TestSlack inputs from their owning tests
//ci:reads packages/envoy/internal/intake/receiver/testdata/slack/** selectiveCorpus reads the sender's Slack examples

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"log"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/reads"
	"github.com/sjawhar/envoy/testcheckout"
)

// Negative control: change ONLY this line to true to restore the old generic
// decoder in the 25 MiB allocation row. Goldens remain equal; the bound fails.
const selectiveAllocationControl = false

// fullBodyReference is the processor's former whole-body decode, test-only.
func fullBodyReference(body []byte) (map[string]any, error) {
	var payload map[string]any
	err := json.Unmarshal(body, &payload)
	return payload, err
}

type selectiveCase struct {
	name, event string
	route       delivery.Route
	body        []byte
}

type selectiveMapped struct {
	Envelopes, Emitted    []contracts.Envelope
	Observations          []contracts.CIObservation
	Verdicts              []contracts.ReviewerVerdict
	Recordable            []contracts.CIObservation
	Mention               bool
	Action, Type, EventID string
}

func mappedSelective(event string, route delivery.Route, body map[string]any, verdict string, observations []contracts.CIObservation) selectiveMapped {
	result := selectiveMapped{}
	result.Action, _ = body["action"].(string)
	if route == delivery.Slack {
		result.Type, _ = body["type"].(string)
		result.EventID, _ = body["event_id"].(string)
		result.Envelopes = contracts.SlackEnvelopes(contracts.SlackEnvelopeInput{Body: body, EventID: "event", TraceID: "trace"})
		if result.Type == "event_callback" && result.EventID != "" {
			for _, item := range result.Envelopes {
				if item.Validate() == nil {
					result.Emitted = append(result.Emitted, item)
				}
			}
		}
	} else {
		result.Observations = observations
		for _, obs := range result.Observations {
			decision := contracts.ReviewerVerdictDecision(obs.CheckName, obs.AppID, verdict)
			result.Verdicts = append(result.Verdicts, decision)
			if obs.CheckName == "" || decision == contracts.VerdictTrusted || decision == contracts.VerdictNotAVerdict {
				result.Recordable = append(result.Recordable, obs)
			}
		}
		result.Envelopes = contracts.GithubEnvelopes(contracts.GithubEnvelopeInput{Body: body, Event: event, Delivery: "delivery", EventID: "event", TraceID: "trace"}, "@legion")
		if len(result.Observations) == 0 {
			result.Emitted = append(result.Emitted, result.Envelopes...)
		}
		key := "comment"
		wantedAction := "created"
		if event == "pull_request_review" {
			key = "review"
			wantedAction = "submitted"
		}
		if event == "issue_comment" || event == "pull_request_review_comment" || event == "pull_request_review" {
			object, _ := body[key].(map[string]any)
			text, _ := object["body"].(string)
			result.Mention = result.Action == wantedAction && contracts.ContainsMention(text, "@legion")
		}
	}
	for i := range result.Envelopes {
		result.Envelopes[i].IssuedAt = 0
	}
	for i := range result.Emitted {
		result.Emitted[i].IssuedAt = 0
	}
	return result
}

func compareSelective(t testing.TB, c selectiveCase) {
	t.Helper()
	old, oldErr := fullBodyReference(c.body)
	got, gotErr := decodeBody(delivery.Delivery{Body: c.body, Route: c.route, Event: c.event})
	if c.route == delivery.Slack && (oldErr != nil || old == nil) {
		// Slack roots deliberately differ from the old null oracle. All
		// non-object roots, including null, must fail before mapping.
		if gotErr == nil {
			t.Fatalf("%s: a malformed or non-object Slack body decoded", c.name)
		}
		return
	}
	if (oldErr == nil) != (gotErr == nil) {
		t.Fatalf("%s: full decode %v, selective %v", c.name, oldErr, gotErr)
	}
	if oldErr != nil {
		return
	}
	if (old == nil) != (got == nil) {
		t.Fatalf("%s: changed top-level null", c.name)
	}
	for _, verdict := range []string{"", "15368", "98765"} {
		var reference, streamed []contracts.CIObservation
		if c.route == delivery.GitHub {
			reference = contracts.GithubCIObservations(c.event, old, verdict)
			observed, err := visitGithubCIObservations(delivery.Delivery{Event: c.event, Body: c.body}, got, verdict, func(observation contracts.CIObservation) error {
				streamed = append(streamed, observation)
				return nil
			})
			if err != nil || observed != (len(reference) > 0) {
				t.Fatalf("%s: streamed CI gate=%t error=%v; reference has %d observations", c.name, observed, err, len(reference))
			}
		}
		want := mappedSelective(c.event, c.route, old, verdict, reference)
		actual := mappedSelective(c.event, c.route, got, verdict, streamed)
		if !reflect.DeepEqual(want, actual) {
			t.Fatalf("%s (event %s, verdict %s): mapped outputs differ\nold: %#v\nnew: %#v\nbody: %.4000s", c.name, c.event, verdict, want, actual, c.body)
		}
	}
	if c.event == "pull_request" && c.route == delivery.GitHub {
		a, b := reads.NewPulls(), reads.NewPulls()
		a.DeliveredPayload(old)
		b.DeliveredPayload(got)
		// Probe keys derived independently from BOTH maps: a lost or changed identity
		// must fail even when the other identity's row is absent.
		for _, payload := range []map[string]any{old, got} {
			repo, _ := payload["repository"].(map[string]any)
			name, _ := repo["full_name"].(string)
			owner, repository, _ := strings.Cut(name, "/")
			pull, _ := payload["pull_request"].(map[string]any)
			numbers := []string{"", "0", "1", "42", contracts.GithubPRNumber(pull["number"])}
			if n, ok := pull["number"].(float64); ok {
				numbers = append(numbers, strconv.FormatInt(int64(n), 10))
			}
			for _, number := range numbers {
				x, xok, xerr := a.Pull(owner, repository, number)
				y, yok, yerr := b.Pull(owner, repository, number)
				if x != y || xok != yok || (xerr == nil) != (yerr == nil) {
					t.Fatalf("%s: DeliveredPayload changed %s/%s#%s: %#v %t != %#v %t", c.name, owner, repository, number, x, xok, y, yok)
				}
			}
		}
	}
}

func TestSelectiveWebhookMappingMatchesExistingBehavior(t *testing.T) {
	// Not parallel: the allocation row reads process TotalAlloc with GC disabled;
	// the mutation sweep also silences the standard mapper log (log.SetOutput).
	previous := log.Writer()
	log.SetOutput(io.Discard)
	defer log.SetOutput(previous)
	corpus := selectiveCorpus(t)
	total := 0
	for _, c := range corpus {
		t.Run(c.name, func(t *testing.T) {
			compareSelective(t, c)
			var root any
			if err := json.Unmarshal(c.body, &root); err != nil {
				t.Fatal(err)
			}
			sweepLeaves(t, root, func(body []byte, path string) {
				changed := c
				changed.body = body
				changed.name = c.name + path
				compareSelective(t, changed)
				total++
			})
		})
	}
	t.Logf("leaf-mutation sweep: %d variants over %d fixtures", total, len(corpus))
	for _, c := range selectiveBoundaries(t) {
		t.Run(c.name, func(t *testing.T) { compareSelective(t, c) })
	}
	t.Run("recursive Slack pruning", func(t *testing.T) {
		rng := rand.New(rand.NewPCG(847, 123))
		for i := range 600 {
			event := map[string]any{"type": "message", "channel": "C1", "text": "own &amp; words", "blocks": []any{randomSlackTree(rng, 5)}, "attachments": []any{randomSlackTree(rng, 4)}}
			body := encodeSelective(t, map[string]any{"type": "event_callback", "event_id": "ev", "team_id": "T1", "event": event})
			compareSelective(t, selectiveCase{name: fmt.Sprintf("random Slack %d", i), route: delivery.Slack, body: body})
		}
	})
	t.Run("distinct typed CI number rules", selectiveNumberRules)
	t.Run("streamed CI cases and early write failure", selectiveStreamingCI)
	t.Run("unused-container allocation", func(t *testing.T) { selectiveAllocation(t) })
	t.Run("required decode peaks", func(t *testing.T) { selectivePeaks(t) })
}

func encodeSelective(t testing.TB, value any) []byte {
	t.Helper()
	body, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func selectiveModule(t testing.TB) string {
	t.Helper()
	_, here, _, _ := runtime.Caller(0)
	return testcheckout.Runfile(filepath.Join(filepath.Dir(here), "..", "..", ".."))
}

func selectiveCorpus(t testing.TB) []selectiveCase {
	t.Helper()
	module := selectiveModule(t)
	var cases []selectiveCase
	roots := []struct {
		dir   string
		route delivery.Route
	}{
		{"scripts/fixtures/github", delivery.GitHub},
		{"internal/contracts/testdata", delivery.GitHub},
		{"internal/intake/receiver/testdata/slack", delivery.Slack},
	}
	for _, root := range roots {
		count := 0
		err := filepath.WalkDir(filepath.Join(module, root.dir), func(path string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() || !strings.HasSuffix(path, ".json") {
				return nil
			}
			body, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			name := strings.TrimSuffix(filepath.Base(path), ".json")
			event := "unknown"
			for _, kind := range []string{"pull_request_review_comment", "pull_request_review", "pull_request", "issue_comment", "check_suite", "check_run", "workflow_run", "workflow_job", "merge_group", "sub_issues", "issues", "push"} {
				if strings.Contains(strings.ReplaceAll(name, "-", "_"), kind) {
					event = kind
					break
				}
			}
			cases = append(cases, selectiveCase{name: root.dir + "/" + name, event: event, route: root.route, body: body})
			count++
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if count == 0 {
			t.Fatalf("no fixtures in %s", root.dir)
		}
	}
	return append(cases, slackMapperInputs(t, module)...)
}

// Read TestSlack*'s own Go literals rather than copying its cases. The small
// evaluator supports only the literal forms those test inputs use, and fails
// on a newly introduced expression instead of silently losing a corpus row.
func slackMapperInputs(t testing.TB, module string) []selectiveCase {
	t.Helper()
	source := filepath.Join(module, "internal/contracts/normalize_test.go")
	file, err := parser.ParseFile(token.NewFileSet(), source, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var cases []selectiveCase
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || !strings.HasPrefix(fn.Name.Name, "TestSlack") {
			continue
		}
		vars := map[string]any{"longText": strings.Repeat("a", 3000), "ownWords": strings.Repeat("a", 2040)}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			literal, ok := n.(*ast.CompositeLit)
			if !ok {
				return true
			}
			if _, ok := literal.Type.(*ast.MapType); !ok {
				return true
			}
			hasEvent := false
			for _, elt := range literal.Elts {
				if kv, ok := elt.(*ast.KeyValueExpr); ok {
					if key, ok := kv.Key.(*ast.BasicLit); ok {
						text, _ := strconv.Unquote(key.Value)
						hasEvent = hasEvent || text == "event"
					}
				}
			}
			if !hasEvent {
				return true
			}
			value := evalSlackLiteral(t, literal, vars).(map[string]any)
			// Processor gates are exercised too, without changing the mapper's inputs.
			for _, callback := range []bool{false, true} {
				if callback {
					value["type"] = "event_callback"
					value["event_id"] = "ev"
				}
				cases = append(cases, selectiveCase{name: fmt.Sprintf("%s/%d", fn.Name.Name, len(cases)), route: delivery.Slack, body: encodeSelective(t, value)})
			}
			return false
		})
	}
	if len(cases) < 60 {
		t.Fatalf("only %d Slack input variants extracted", len(cases))
	}
	return cases
}

func evalSlackLiteral(t testing.TB, expression ast.Expr, vars map[string]any) any {
	t.Helper()
	switch e := expression.(type) {
	case *ast.BasicLit:
		if e.Kind == token.STRING {
			s, err := strconv.Unquote(e.Value)
			if err != nil {
				t.Fatal(err)
			}
			return s
		}
		n, err := strconv.ParseFloat(e.Value, 64)
		if err != nil {
			t.Fatal(err)
		}
		return n
	case *ast.Ident:
		switch e.Name {
		case "nil":
			return nil
		case "true":
			return true
		case "false":
			return false
		}
		if v, ok := vars[e.Name]; ok {
			return v
		}
	case *ast.CompositeLit:
		if _, ok := e.Type.(*ast.MapType); ok {
			result := map[string]any{}
			for _, elt := range e.Elts {
				kv := elt.(*ast.KeyValueExpr)
				result[evalSlackLiteral(t, kv.Key, vars).(string)] = evalSlackLiteral(t, kv.Value, vars)
			}
			return result
		}
		result := []any{}
		for _, elt := range e.Elts {
			result = append(result, evalSlackLiteral(t, elt, vars))
		}
		return result
	case *ast.CallExpr:
		if f, ok := e.Fun.(*ast.SelectorExpr); ok {
			if pkg, ok := f.X.(*ast.Ident); ok && pkg.Name == "strings" && f.Sel.Name == "Repeat" {
				return strings.Repeat(evalSlackLiteral(t, e.Args[0], vars).(string), int(evalSlackLiteral(t, e.Args[1], vars).(float64)))
			}
		}
	case *ast.BinaryExpr:
		if e.Op == token.ADD {
			return evalSlackLiteral(t, e.X, vars).(string) + evalSlackLiteral(t, e.Y, vars).(string)
		}
	}
	t.Fatalf("unsupported Slack input expression %T: %#v", expression, expression)
	return nil
}

func sweepLeaves(t testing.TB, root any, visit func([]byte, string)) {
	t.Helper()
	var walk func(any, string, func(any), func())
	walk = func(value any, path string, set func(any), remove func()) {
		switch container := value.(type) {
		case map[string]any:
			if len(container) > 0 {
				keys := make([]string, 0, len(container))
				for key := range container {
					keys = append(keys, key)
				}
				slices.Sort(keys)
				for _, key := range keys {
					walk(container[key], path+"/"+key, func(v any) { container[key] = v }, func() { delete(container, key) })
				}
				return
			}
		case []any:
			if len(container) > 0 {
				for i, v := range container {
					walk(v, path+"/"+strconv.Itoa(i), func(v any) { container[i] = v; set(container) }, func() { short := append(append([]any{}, container[:i]...), container[i+1:]...); set(short) })
				}
				return
			}
		}
		changed := any("changed 雪 <>& @legion <!-- legion: -->")
		switch v := value.(type) {
		case string:
			changed = v + " changed 雪 <>&"
		case float64:
			changed = v + 37
		case bool:
			changed = !v
		}
		for _, replacement := range []any{changed, map[string]any{"number": 42, "text": "wrong type", "nested": []any{true, nil, "<&"}}} {
			set(replacement)
			visit(encodeSelective(t, root), path)
			set(value)
		}
		remove()
		visit(encodeSelective(t, root), path+" deleted")
		set(value)
	}
	walk(root, "", func(v any) { root = v }, func() { root = nil })
}

func randomSlackTree(rng *rand.Rand, depth int) any {
	if depth == 0 {
		return map[string]any{"text": fmt.Sprintf("word-%d", rng.IntN(5)), "ignored": "not displayed", "numeric": 17}
	}
	if rng.IntN(3) == 0 {
		return []any{nil, 42, "ignored", randomSlackTree(rng, depth-1), randomSlackTree(rng, depth-1)}
	}
	result := map[string]any{}
	for _, key := range []string{"pretext", "author_name", "author_subname", "title", "text", "alt_text", "value", "footer", "fallback", "type", "arbitrary", "a", "z"} {
		switch rng.IntN(6) {
		case 0:
			result[key] = randomSlackTree(rng, depth-1)
		case 1:
			result[key] = []any{randomSlackTree(rng, depth-1)}
		case 2:
			result[key] = fmt.Sprintf("word-%d", rng.IntN(5))
		case 3:
			result[key] = nil
		case 4:
			result[key] = true
		}
	}
	if rng.IntN(2) == 0 {
		result["type"] = "rich_text"
	}
	return result
}

func selectiveStreamingCI(t *testing.T) {
	for _, event := range []string{"check_run", "check_suite"} {
		for _, action := range []string{"completed", "requested", "rerequested"} {
			for _, app := range []string{"15368", "98765", "17", "null"} {
				for i, array := range []string{
					`[{"number":1},{"number":"0042"},{"number":1},{"number":-0},null,{},17,{"number":false},{"number":2,"number":3}]`,
					`[]`, `null`, `{}`, `"wrong type"`,
					`[null,{},{"number":null},{"number":false},{"number":[]},{"number":1,"number":null}]`,
					`[{"number":9007199254740993},{"number":9223372036854775808},{"number":"0"},{"number":0}]`,
				} {
					body := []byte(`{"action":"` + action + `","repository":{"full_name":"full/name","owner":{"login":"topic"},"name":"other"},"` + event + `":{"id":7,"name":"tester","head_sha":"abc","app":{"id":` + app + `},"head_branch":"refs/pull/99/head","check_suite":{"head_branch":"refs/pull/99/head"},"pull_requests":` + array + `}}`)
					compareSelective(t, selectiveCase{name: fmt.Sprintf("stream %s %s app=%s array=%d", event, action, app, i), event: event, route: delivery.GitHub, body: body})
				}
			}
		}
		for i, body := range []string{
			`{"check_run":{"id":7,"name":"ci","head_sha":"abc","pull_requests":[{"number":1}]},"check_run":null}`,
			`{"check_run":{"id":7,"name":"ci","head_sha":"abc","pull_requests":[{"number":1}],"pull_requests":[{"number":2},{"number":2}]}}`,
			`{"check_suite":{"id":7,"head_sha":"abc","head_branch":"refs/pull/007/head","pull_requests":[]}}`,
			`{"check_suite":{"id":7,"head_sha":"abc","head_branch":"refs/pull/18446744073709551616/head"}}`,
			`{"check_suite":{"id":7,"head_sha":"abc","head_branch":"refs/pull/0/head","pull_requests":[]}}`,
		} {
			compareSelective(t, selectiveCase{name: fmt.Sprintf("stream duplicate/fallback %s %d", event, i), event: event, route: delivery.GitHub, body: []byte(body)})
		}
		body := []byte(`{"` + event + `":{"id":7,"name":"ci","head_sha":"abc","pull_requests":[{"number":1},{"number":2},{"number":3}]}}`)
		payload, err := decodeBody(delivery.Delivery{Route: delivery.GitHub, Event: event, Body: body})
		if err != nil {
			t.Fatal(err)
		}
		stopped := fmt.Errorf("CI write stopped")
		writes := 0
		observed, err := visitGithubCIObservations(delivery.Delivery{Event: event, Body: body}, payload, "", func(observation contracts.CIObservation) error {
			writes++
			if observation.Number != "1" {
				t.Fatalf("first write used number %s", observation.Number)
			}
			return stopped
		})
		if !observed || err != stopped || writes != 1 {
			t.Fatalf("%s: failed write did not stop the stream: observed=%t error=%v writes=%d", event, observed, err, writes)
		}
	}
}
