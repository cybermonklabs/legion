package processor

import (
	"bytes"
	"fmt"
	"runtime"
	"runtime/debug"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/intake/cilane"
	"github.com/sjawhar/envoy/internal/intake/delivery"
)

func selectiveBoundaries(t testing.TB) []selectiveCase {
	t.Helper()
	var cases []selectiveCase
	add := func(name, event, body string) {
		cases = append(cases, selectiveCase{name: name, event: event, route: delivery.GitHub, body: []byte(body)})
	}
	for i, body := range []string{``, ` `, `null`, `[]`, `"text"`, `true`, `17`, `{"unused":1e999}`, `{"unused":1e999,"unused":0}`, `{"unused":[{"a":1e999}]}`, `{"s":"\u12xz"}`, `{"s":"\uD800"}`, `{"s":"\uD800\uDC00"}`, `{} {}`, `{"action":"x",}`} {
		for _, event := range []string{"unknown", "workflow_job", "pull_request"} {
			add(fmt.Sprintf("malformed gate %s %d", event, i), event, body)
		}
	}
	for i, body := range []string{``, ` `, `null`, `[]`, `"text"`, `true`, `false`, `17`, `{"type":`} {
		cases = append(cases, selectiveCase{name: fmt.Sprintf("Slack root gate %d", i), route: delivery.Slack, body: []byte(body)})
	}
	add("exact key case", "pull_request", `{"Action":"opened","Repository":{"full_name":"bad/repo"},"repository":{"full_name":"full/repo","name":"topic","owner":{"login":"different"}},"pull_request":{"number":"42","title":"<&>\"\\ 雪","state":"closed","head":{"sha":"abc"}}}`)
	add("duplicate keys replace, not merge", "pull_request", `{"action":"opened","pull_request":{"title":"old","number":7},"pull_request":{"title":"new"},"repository":{"name":"old"},"repository":null}`)
	add("escaped duplicate key", "issues", `{"action":"opened","issue":{"number":42,"title":"old","\u0074itle":"new\uD800\ufffd"}}`)
	add("numeric fallback containers", "workflow_run", `{"action":"completed","workflow_run":{"path":".github/workflows/ci-results.yaml","id":{"a":[1,true,"x"]},"run_attempt":[false,null],"pull_requests":[{"number":{"nested":[1,2]}},0,null,{},"ignored",{"number":"3"}]}}`)
	add("stack type and all fields", "pull_request", `{"action":"closed","before":"before","sender":{"login":"sender"},"repository":{"full_name":"full/name","owner":{"login":"topic"},"name":"other"},"pull_request":{"number":"42","title":"title","body":"body","state":"closed","draft":true,"merged":true,"merged_at":"now","merged_by":{"login":"merger"},"merge_commit_sha":"sha","updated_at":"then","head":{"sha":"abc","ref":"feature","repo":{"full_name":"fork/repo"}},"base":{"ref":"main"},"stack":{"number":{"x":[1,2]},"base":{"ref":"base"},"position":[1,2],"size":false}}}`)
	add("sub issue parent action", "sub_issues", `{"action":"parent_issue_added","parent_issue":{"number":3,"title":"parent","html_url":"parent url"},"sub_issue":{"number":4,"title":"child","html_url":"child url"},"parent_issue_repo":{"full_name":"a/b"},"sub_issue_repo":{"full_name":"c/d"},"sender":{"login":"s"}}`)
	for _, number := range []string{`9007199254740991`, `9007199254740992`, `9007199254740993`, `9223372036854775807`, `9223372036854775808`, `18446744073709551615`, `-0`, `1.5`, `1e-999`, `"42"`, `"0042"`, `null`, `[]`, `{}`} {
		add("PR number "+number, "pull_request", `{"repository":{"full_name":"a/b"},"pull_request":{"number":`+number+`,"state":"open","head":{"sha":"abc"}}}`)
		add("CI number "+number, "check_run", `{"action":"completed","repository":{"full_name":"a/b"},"check_run":{"id":`+number+`,"name":"tester","head_sha":"abc","app":{"id":98765},"pull_requests":[{"number":`+number+`},{"number":42}],"check_suite":{"head_branch":"refs/pull/7/head"}}}`)
	}
	for _, event := range []string{"issue_comment", "pull_request_review_comment", "pull_request_review"} {
		key, action := "comment", "created"
		if event == "pull_request_review" {
			key, action = "review", "submitted"
		}
		add("late mention and footer "+event, event, `{"action":"`+action+`","issue":{"number":42,"pull_request":{}},"pull_request":{"number":42},"`+key+`":{"body":"`+strings.Repeat("x", 4096)+` @legion <!-- legion: footer -->"}}`)
	}
	add("complete required array", "workflow_run", `{"action":"completed","workflow_run":{"path":".github/workflows/ci-results.yaml","pull_requests":[`+strings.TrimSuffix(strings.Repeat(`{"number":42,"unused":[{},{}]},`, 1000), ",")+`]}}`)
	add("complete CI observations array", "check_run", `{"check_run":{"name":"ci","id":7,"head_sha":"abc","pull_requests":[`+strings.TrimSuffix(strings.Repeat(`{"number":42,"unused":[{},{}]},`, 1000), ",")+`]}}`)
	for _, size := range []int{delivery.InlineLimit - 1, delivery.InlineLimit, delivery.InlineLimit + 1, 25 << 20} {
		body := sizedSelectiveBody(size, `{"action":"opened","pull_request":{"number":42,"title":"boundary"},"unused":"`, "x", `"}`)
		cases = append(cases, selectiveCase{name: fmt.Sprintf("GitHub exact body bytes %d", size), event: "pull_request", route: delivery.GitHub, body: body})
	}
	for _, size := range []int{delivery.InlineLimit - 1, delivery.InlineLimit, delivery.InlineLimit + 1, 1 << 20} {
		body := sizedSelectiveBody(size, `{"type":"event_callback","event_id":"ev","event":{"type":"message","text":"雪 <&>"},"unused":"`, "x", `"}`)
		cases = append(cases, selectiveCase{name: fmt.Sprintf("Slack exact body bytes %d", size), route: delivery.Slack, body: body})
	}
	for i, body := range []string{
		`{"type":"event_callback","event_id":"ev","event":{"type":"message","text":"own words","attachments":[{"type":"rich_text","fallback":"child","a":{"text":"child"},"z":{"fallback":{"text":"last"}},"ignored":"invisible"}]}}`,
		`{"type":"event_callback","event_id":"ev","event":{"type":"message","subtype":"message_changed","files":[{"title":"outer","name":"outer","filetype":"txt"}],"attachments":[{"text":"outer"}],"message":{"files":[],"attachments":[],"blocks":[{"text":"nested"}],"edited":{"user":"editor"}}}}`,
		`{"type":"event_callback","event_id":"ev","event":{"files":[null,{},7,{"name":"first"},{},{},{},{},{},{},{},{"name":"tenth"},{"name":"must not be read"}],"blocks":[{"text":{"title":"old"},"text":42,"a":{"text":"yes"},"a":"ignored","fallback":{"text":"fallback container"}}]}}`,
		`{"type":"event_callback","event_id":"ev","event":{"message":{"text":"wrong subtype"},"subtype":"message_changed","message":false,"edited":{"user":"outer editor"},"text":"outer"}}`,
		"{\"type\":\"event_callback\",\"event_id\":\"ev\",\"event\":{\"text\":\"\xff\xfe\"}}",
	} {
		cases = append(cases, selectiveCase{name: fmt.Sprintf("Slack boundary %d", i), route: delivery.Slack, body: []byte(body)})
	}
	const depth = 9995
	deep := sizedSelectiveBody(1<<20,
		`{"type":"event_callback","event_id":"ev","event":{"type":"message","blocks":[`+strings.Repeat("[", depth)+`{"text":"`,
		`雪\u003c\u0026\"`, `"}`+strings.Repeat("]", depth)+`]}}`)
	cases = append(cases, selectiveCase{name: "Slack deep recursive containers at body limit", route: delivery.Slack, body: deep})
	return cases
}

// sizedSelectiveBody repeats complete elements, then pads with JSON whitespace
// (or repeats x inside a string), so encoded size is exactly the admitted limit.
func sizedSelectiveBody(size int, prefix, element, suffix string) []byte {
	out := make([]byte, size)
	at := copy(out, prefix)
	for at+len(element)+len(suffix) <= size {
		at += copy(out[at:], element)
	}
	at += copy(out[at:], suffix)
	for at < len(out) {
		out[at] = ' '
		at++
	}
	return out
}

func selectiveAllocation(t *testing.T) {
	const size = 25 << 20
	// A valid, exact-size array dominated by the smallest nested object shape.
	body := sizedSelectiveBody(size, `{"intake_unused":[`, `{"":0},`, `{}]}`)
	decode := func() map[string]any {
		var payload map[string]any
		var err error
		if selectiveAllocationControl {
			payload, err = fullBodyReference(body)
		} else {
			payload, err = decodeBody(delivery.Delivery{Body: body, Route: delivery.GitHub, Event: "unknown"})
		}
		if err != nil {
			t.Fatal(err)
		}
		_ = mappedSelective("unknown", delivery.GitHub, payload, "", nil)
		return payload
	}
	_ = decode()
	runtime.GC()
	previous := debug.SetGCPercent(-1)
	defer debug.SetGCPercent(previous)
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	payload := decode()
	runtime.ReadMemStats(&after)
	runtime.KeepAlive(payload)
	runtime.KeepAlive(body)
	allocated := after.TotalAlloc - before.TotalAlloc
	combined := uint64(len(body)) + allocated
	bound := uint64(4*len(body) + (1 << 20))
	t.Logf("B=%d TotalAlloc=%d TotalAlloc/B=%.9f (B+TotalAlloc)/B=%.9f limit=%d", len(body), allocated, float64(allocated)/float64(len(body)), float64(combined)/float64(len(body)), bound)
	fmt.Printf("selective unused containers: B=%d TotalAlloc=%d TotalAlloc/B=%.9f combined/B=%.9f bound=%d\n", len(body), allocated, float64(allocated)/float64(len(body)), float64(combined)/float64(len(body)), bound)
	if combined > bound {
		t.Fatalf("raw input plus decode/map allocation %d exceeds %d", combined, bound)
	}
}

// With GC disabled, the heap reading after each stage includes ALL temporaries
// allocated during it. It is a conservative peak for materializing one body,
// not a production-concurrency or retained-heap proof.
func selectivePeak(t *testing.T, name string, d delivery.Delivery) {
	t.Helper()
	runtime.GC()
	previous := debug.SetGCPercent(-1)
	defer debug.SetGCPercent(previous)
	var before, decoded, mapped runtime.MemStats
	runtime.ReadMemStats(&before)
	payload, err := decodeBody(d)
	if err != nil {
		t.Fatal(err)
	}
	runtime.ReadMemStats(&decoded)
	// Exercise the mapper without the differential oracle's duplicate capture
	// slices: the real processor streams each observation to its recorder.
	visited := 0
	if d.Route == delivery.Slack {
		runtime.KeepAlive(contracts.SlackEnvelopes(contracts.SlackEnvelopeInput{Body: payload}))
	} else {
		observed, err := visitGithubCIObservations(d, payload, "", func(observation contracts.CIObservation) error {
			visited++
			_ = contracts.ReviewerVerdictDecision(observation.CheckName, observation.AppID, "")
			runtime.KeepAlive(observation)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if !observed {
			runtime.KeepAlive(contracts.GithubEnvelopes(contracts.GithubEnvelopeInput{Event: d.Event, Body: payload}, "@legion"))
		}
	}
	runtime.ReadMemStats(&mapped)
	runtime.KeepAlive(payload)
	runtime.KeepAlive(d.Body)
	if expected := bytes.Count(d.Body, []byte(`{"number":0}`)); expected > 0 {
		if d.Event == "check_run" || d.Event == "check_suite" {
			if visited != expected {
				t.Fatalf("%s: visited %d of %d required numbers", name, visited, expected)
			}
		} else if d.Event == "workflow_run" {
			run := payload["workflow_run"].(map[string]any)
			prs := run["pull_requests"].([]any)
			joined := prs[0].(map[string]any)["number"].(string)
			if len(joined) != 2*expected-1 {
				t.Fatalf("%s: incomplete joined PR numbers: %d bytes for %d numbers", name, len(joined), expected)
			}
		}
	}
	t.Logf("%s B=%d decode TotalAlloc=%d decode heap delta=%d decode+map TotalAlloc=%d no-GC heap delta=%d", name, len(d.Body), decoded.TotalAlloc-before.TotalAlloc, decoded.HeapAlloc-before.HeapAlloc, mapped.TotalAlloc-before.TotalAlloc, mapped.HeapAlloc-before.HeapAlloc)
	fmt.Printf("selective peak %s: B=%d decode_alloc=%d decode_map_alloc=%d noGC_heap_delta=%d\n", name, len(d.Body), decoded.TotalAlloc-before.TotalAlloc, mapped.TotalAlloc-before.TotalAlloc, mapped.HeapAlloc-before.HeapAlloc)
}

func selectivePeaks(t *testing.T) {
	// The most compact required number entries maximize the number of retained
	// per-element maps. They are intentionally NOT capped by the decoder.
	for _, event := range []string{"workflow_run", "check_run", "check_suite"} {
		prefix := `{"action":"completed","` + event + `":{"path":".github/workflows/ci-results.yaml","name":"ci","id":7,"head_sha":"abc","pull_requests":[`
		body := sizedSelectiveBody(25<<20, prefix, `{"number":0},`, `{}]}}`)
		selectivePeak(t, event+" maximum required PR array", delivery.Delivery{Route: delivery.GitHub, Event: event, Body: body})
	}
	for _, kind := range []string{"blocks", "attachments", "files"} {
		body := sizedSelectiveBody(1<<20, `{"type":"event_callback","event_id":"ev","event":{"type":"message","`+kind+`":[`, `{"a":{"text":"雪 <&>"}},`, `{}]}}`)
		selectivePeak(t, "Slack maximum "+kind+" array", delivery.Delivery{Route: delivery.Slack, Body: body})
	}
	// Each fully read field's maximal string is measured separately, never only
	// an average across fields. Repeated JSON/HTML escaping and non-ASCII remain
	// encoded input bytes, not an estimated decoded-size multiplier.
	fields := map[string][]string{
		"issue_comment":               {"comment.body", "comment.user.login", "comment.html_url", "issue.title"},
		"pull_request_review_comment": {"comment.body", "comment.line", "comment.original_line", "comment.path", "comment.html_url", "comment.user.login", "pull_request.title", "pull_request.head.sha"},
		"pull_request_review":         {"review.body", "review.state", "review.submitted_at", "review.commit_id", "review.user.login", "review.html_url", "pull_request.title", "pull_request.head.sha"},
		"pull_request":                {"pull_request.body", "pull_request.title", "pull_request.head.sha", "pull_request.head.ref", "pull_request.head.repo.full_name", "pull_request.base.ref", "pull_request.state", "pull_request.merge_commit_sha", "pull_request.merged_at", "pull_request.merged_by.login", "pull_request.updated_at", "pull_request.user.login", "pull_request.html_url", "pull_request.stack.number", "pull_request.stack.position", "pull_request.stack.size", "pull_request.stack.base.ref", "sender.login", "before"},
		"issues":                      {"issue.body", "issue.title", "issue.user.login", "issue.html_url"},
		"sub_issues":                  {"parent_issue.title", "parent_issue.html_url", "sub_issue.title", "sub_issue.html_url", "parent_issue_repo.full_name", "sub_issue_repo.full_name", "sender.login"},
		"push":                        {"ref", "after", "before", "pusher.name", "sender.login", "head_commit.message", "compare"},
		"workflow_run":                {"workflow_run.name", "workflow_run.path", "workflow_run.head_branch", "workflow_run.status", "workflow_run.conclusion", "workflow_run.event", "workflow_run.id", "workflow_run.run_attempt", "workflow_run.head_sha", "workflow_run.run_started_at", "workflow_run.updated_at", "workflow_run.html_url", "workflow_run.head_repository.full_name", "repository.default_branch"},
		"check_run":                   {"check_run.name", "check_run.head_sha", "check_run.status", "check_run.conclusion", "check_run.html_url", "check_run.completed_at", "check_run.started_at", "check_run.app.id", "check_run.app.slug", "check_run.check_suite.head_branch", "check_run.details_url", "repository.default_branch"},
		"check_suite":                 {"check_suite.head_branch", "check_suite.head_sha", "check_suite.app.id", "check_suite.id", "check_suite.status", "check_suite.conclusion", "check_suite.updated_at"},
		"merge_group":                 {"merge_group.head_sha", "merge_group.head_ref", "merge_group.base_sha", "merge_group.base_ref", "reason"},
		"unknown":                     {"action", "repository.owner.login", "repository.name", "repository.full_name"},
	}
	events := make([]string, 0, len(fields))
	for event := range fields {
		events = append(events, event)
	}
	slices.Sort(events)
	for _, event := range events {
		for _, path := range fields[event] {
			body := maximalSelectiveString(t, 25<<20, event, path)
			selectivePeak(t, event+"/"+path, delivery.Delivery{Route: delivery.GitHub, Event: event, Body: body})
		}
	}
	for _, path := range []string{"type", "team_id", "event_id", "event.type", "event.subtype", "event.channel", "event.channel_type", "event.user", "event.bot_id", "event.ts", "event.thread_ts", "event.text", "event.event_ts", "event.username", "event.bot_profile.name", "event.deleted_ts", "event.root.ts", "event.edited.user", "event.message.text", "event.message.edited.user"} {
		selectivePeak(t, "Slack/"+path, delivery.Delivery{Route: delivery.Slack, Body: maximalSelectiveString(t, 1<<20, "", path)})
	}
	// CI labels are a distinct raw typed projection and must not be fed through
	// normal float64/map rules. This measures its actual Envelope construction.
	labels := sizedSelectiveBody(25<<20, `{"action":"queued","repository":{"id":1,"full_name":"a/b"},"workflow_job":{"id":1,"run_id":2,"labels":[`, `"雪<&>",`, `null]}}`)
	runtime.GC()
	previous := debug.SetGCPercent(-1)
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	item, err := cilane.Envelope("workflow_job", "delivery", labels)
	runtime.ReadMemStats(&after)
	debug.SetGCPercent(previous)
	if err != nil {
		t.Fatal(err)
	}
	runtime.KeepAlive(item)
	runtime.KeepAlive(labels)
	fmt.Printf("selective CI labels raw projection: B=%d TotalAlloc=%d noGC_heap_delta=%d\n", len(labels), after.TotalAlloc-before.TotalAlloc, after.HeapAlloc-before.HeapAlloc)
}

func maximalSelectiveString(t testing.TB, size int, event, path string) []byte {
	t.Helper()
	root := map[string]any{
		"action":     "completed",
		"repository": map[string]any{"full_name": "a/b", "owner": map[string]any{"login": "a"}, "name": "b", "default_branch": "main"},
		"ref":        "refs/heads/main",
	}
	if event == "" {
		root["type"], root["event_id"], root["team_id"] = "event_callback", "ev", "T1"
		root["event"] = map[string]any{"type": "message", "channel": "C1", "text": "own", "subtype": "message_changed", "message": map[string]any{"text": "edited"}}
	} else {
		root[event] = map[string]any{
			"id": 7, "number": 42, "name": "ci", "head_sha": "abc",
			"head": map[string]any{"sha": "abc"}, "path": ".github/workflows/ci-results.yaml",
			"pull_requests": []any{map[string]any{"number": 42}},
		}
		switch event {
		case "issue_comment", "pull_request_review_comment":
			root["action"] = "created"
		case "pull_request_review":
			root["action"] = "submitted"
		case "merge_group":
			root["action"] = "checks_requested"
		}
	}
	parts := strings.Split(path, ".")
	current := root
	for _, part := range parts[:len(parts)-1] {
		next, ok := current[part].(map[string]any)
		if !ok {
			next = map[string]any{}
			current[part] = next
		}
		current = next
	}
	const marker = "selective-maximal-string"
	current[parts[len(parts)-1]] = marker
	template := encodeSelective(t, root)
	before, after, found := bytes.Cut(template, []byte(marker))
	if !found {
		t.Fatal("maximal string marker missing")
	}
	// Repeat complete escape sequences. Leftover bytes are JSON whitespace
	// after the document, never a partial escape or UTF-8 rune inside it.
	return sizedSelectiveBody(size, string(before), `雪\u003c\u0026\"`, string(after))
}

// Keep the normal mapper's number behavior visibly separate from typed CI IDs.
func selectiveNumberRules(t *testing.T) {
	body := []byte(`{"action":"completed","repository":{"id":1,"full_name":"full/name","owner":{"login":"topic"},"name":"other"},"workflow_run":{"id":"42","path":"x","pull_requests":[]}}`)
	normal, err := decodeBody(delivery.Delivery{Route: delivery.GitHub, Event: "workflow_run", Body: body})
	if err != nil {
		t.Fatal(err)
	}
	envelopes := contracts.GithubEnvelopes(contracts.GithubEnvelopeInput{Event: "workflow_run", Body: normal}, "@legion")
	if len(envelopes) != 1 || !strings.Contains(envelopes[0].Payload, `"run_id":"42"`) || !strings.Contains(envelopes[0].Topic, "topic.other") {
		t.Fatalf("normal map conversion/preference changed: %#v", envelopes)
	}
	if _, err := cilane.Envelope("workflow_run", "delivery", body); err == nil {
		t.Fatal("typed CI projection accepted a string ID")
	}
}
