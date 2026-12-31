package webhook

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/githubbody"
	"github.com/sjawhar/envoy/internal/bodybudget"
	"github.com/sjawhar/envoy/internal/contracts"
)

//nolint:paralleltest // captureLog changes the process-wide logger.
func TestTheRouteProjectsRecordedGitHubBodies(t *testing.T) {
	logged := captureLog(t)
	for _, row := range []struct {
		event, fixture, object, drop string
		decode                       func(githubbody.Body) (any, error)
	}{
		{"pull_request", "pull_request-closed.json", "pull_request", "changed_files", func(b githubbody.Body) (any, error) { return githubbody.PullRequestOf(b) }},
		{"pull_request_review", "pull_request_review-submitted.json", "review", "commit_id", func(b githubbody.Body) (any, error) { return githubbody.ReviewOf(b) }},
		{"push", "push.json", "", "before", func(b githubbody.Body) (any, error) { return githubbody.PushOf(b) }},
	} {
		t.Run(row.event, func(t *testing.T) {
			logged.Reset()
			raw := githubFixtureBody(t, "recorded/"+row.fixture)
			publisher := &bodyPublisher{maxPayload: 1 << 20}
			handler := GitHubHandler("s", "@legion", "", publisher, &mockRecorder{}, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil), WithBodies(true))
			if rec := serveSigned(handler, row.event, uuid.NewString(), raw, "", ""); rec.Code != http.StatusOK || len(publisher.published) != 2 {
				t.Fatalf("status = %d %q, published %d envelopes, want 200, the delivery's envelope and its body copy", rec.Code, rec.Body.String(), len(publisher.published))
			}
			item, copied := publisher.published[0], publisher.published[1]
			if item.GithubEvent != row.event || item.GithubBody == "" || item.GithubBodyOmitted != nil {
				t.Fatalf("event = %q, body = %d bytes, marker = %v", item.GithubEvent, len(item.GithubBody), item.GithubBodyOmitted)
			}
			whole, err := githubbody.Project(row.event, raw)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.HasSuffix(copied.Topic, ".body") || copied.GithubBody != whole || copied.GithubEvent != row.event {
				t.Fatalf("the last envelope is on %s with %d bytes of %q, want the body subject with the whole projection", copied.Topic, len(copied.GithubBody), copied.GithubEvent)
			}
			decode := func(envelope contracts.Envelope) any {
				t.Helper()
				body, err := githubbody.Of(envelope)
				if err != nil {
					t.Fatal(err)
				}
				view, err := row.decode(body)
				if err != nil {
					t.Fatal(err)
				}
				return view
			}
			original := copied
			original.GithubBody = string(raw)
			want := decode(original)

			projected := bodyObject(t, []byte(copied.GithubBody))
			object := projected
			if row.object != "" {
				object = bodyObject(t, projected[row.object])
			}
			if _, ok := object[row.drop]; !ok {
				t.Fatalf("negative control: field %s is absent before removal", row.drop)
			}
			delete(object, row.drop)
			if row.object != "" {
				projected[row.object] = encodeBodyObject(t, object)
			}
			missing := copied
			missing.GithubBody = string(encodeBodyObject(t, projected))
			if reflect.DeepEqual(decode(missing), want) {
				t.Fatalf("negative control did not detect removal of %s", row.drop)
			}
			t.Logf("negative control detected removal of %s", row.drop)
			if !reflect.DeepEqual(decode(copied), want) {
				t.Error("decoder returned different data from the body copy's projection and the original body")
			}

			t.Logf("%s github_body: %d -> %d bytes on its own envelope, %d on its body copy", row.event, len(raw), len(item.GithubBody), len(copied.GithubBody))
			for _, envelope := range []contracts.Envelope{item, copied} {
				if len(envelope.GithubBody) >= len(raw)/4 {
					t.Errorf("%s stored %d bytes, want less than a quarter of the %d-byte webhook", envelope.Topic, len(envelope.GithubBody), len(raw))
				}
			}
			repository := bodyObject(t, projected["repository"])
			if _, ok := repository["url"]; ok {
				t.Error("the projection retains repository.url, which no decoder reads")
			}
			lines := bodyLines(logged.String())
			if len(lines) != 2 {
				t.Fatalf("github published lines = %q, want the delivery's and its body copy's", lines)
			}
			for i, line := range lines {
				if !slices.Contains(line, "body=projected") || !slices.Contains(line, "body_projection_bytes="+strconv.Itoa(len(publisher.published[i].GithubBody))) {
					t.Errorf("github published line %q, want one that reports the size of its envelope's projection", line)
				}
			}
		})
	}
}

func TestTheProjectionPreservesRepositoryFallbackAndFoldedKeys(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, event, raw string
		decode           func(githubbody.Body) (any, error)
	}{
		{
			"repository fallback", "pull_request",
			`{"action":"opened","number":7,"repository":{"name":"widgets","owner":{"login":"acme","id":42}},"pull_request":{"number":7,"base":{"repo":{"full_name":"acme/widgets"}}}}`,
			func(b githubbody.Body) (any, error) { return githubbody.PullRequestOf(b) },
		},
		{
			"Unicode case folding", "pull_request_review",
			`{"action":"submitted","repository":{"full_name":"acme/widgets"},"pull_request":{"number":7},"review":{"id":70,"\u017ftate":"approved"}}`,
			func(b githubbody.Body) (any, error) { return githubbody.ReviewOf(b) },
		},
		{
			"lookalike ID must not override", "pull_request_review",
			`{"action":"submitted","repository":{"full_name":"acme/widgets"},"pull_request":{"number":7},"review":{"id":70,"\u0130d":71}}`,
			func(b githubbody.Body) (any, error) { return githubbody.ReviewOf(b) },
		},
		{
			"last folded match wins", "pull_request_review",
			`{"action":"submitted","repository":{"full_name":"acme/widgets"},"pull_request":{"number":7},"review":{"state":"commented","\u017ftate":"approved"}}`,
			func(b githubbody.Body) (any, error) { return githubbody.ReviewOf(b) },
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			publisher := &bodyPublisher{}
			handler := GitHubHandler("s", "@legion", "", publisher, &mockRecorder{}, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil), WithBodies(true))
			rec := serveSigned(handler, row.event, uuid.NewString(), []byte(row.raw), "", "")
			if rec.Code != http.StatusOK || len(publisher.published) != 2 {
				t.Fatalf("status = %d, published %d envelopes, want 200, the delivery's envelope and its body copy", rec.Code, len(publisher.published))
			}
			own, bodyCopy := publisher.published[0], publisher.published[1]
			if want := "notifications.github.acme.widgets." + contracts.GithubBodyKind; bodyCopy.Topic != want {
				t.Errorf("the body copy went to %s, want %s", bodyCopy.Topic, want)
			}
			whole, err := githubbody.Project(row.event, []byte(row.raw))
			if err != nil {
				t.Fatal(err)
			}
			if bodyCopy.GithubBody != whole {
				t.Errorf("the body copy carries %s, want the whole projection %s", bodyCopy.GithubBody, whole)
			}
			bodyCopy.Topic, bodyCopy.GithubBody = own.Topic, own.GithubBody
			if !reflect.DeepEqual(bodyCopy, own) {
				t.Errorf("the body copy differs from the delivery's envelope beyond its subject and body:\n copy %+v\n own  %+v", bodyCopy, own)
			}
			decode := func(item contracts.Envelope) (any, error) {
				body, err := githubbody.Of(item)
				if err != nil {
					return nil, err
				}
				return row.decode(body)
			}
			original := own
			original.GithubBody = row.raw
			want, err := decode(original)
			if err != nil {
				t.Fatalf("decode original: %v", err)
			}
			// These bodies hold only fields the cut keeps, so the delivery's own envelope decodes
			// as its body copy does.
			for _, projected := range []contracts.Envelope{own, publisher.published[1]} {
				got, err := decode(projected)
				if err != nil || !reflect.DeepEqual(got, want) {
					t.Errorf("decode the projection on %s = %+v, %v; want %+v", projected.Topic, got, err, want)
				}
			}
		})
	}
}

func TestTheRouteProjectsABranchPushWithoutChangingRawCommits(t *testing.T) {
	t.Parallel()
	const commits = `[ { "id":"1", "message":"<test>", "added":[], "modified":[".github/CODEOWNERS"], "removed":[] } ]`
	raw := []byte(`{"ref":"refs/heads/main","action":"test","forced":false,"commits":` + commits + `,
		"head_commit":{"message":"a push","url":"unused"},"repository":{"id":987654321,"full_name":"acme/widgets",
		"pushed_at":1700000000,"url":"unused"},"sender":{"login":"octocat","id":123}}`)
	publisher := &bodyPublisher{}
	handler := GitHubHandler("s", "@legion", "", publisher, &mockRecorder{}, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil), WithBodies(true), WithRepositoryCache(true))
	if rec := serveSigned(handler, "push", uuid.NewString(), raw, "", ""); rec.Code != http.StatusOK || len(publisher.published) != 3 {
		t.Fatalf("status = %d %q, published %d envelopes, want 200 and the push, cache notification and body copy", rec.Code, rec.Body.String(), len(publisher.published))
	}
	if got := publisher.published[2].Topic; got != "notifications.github.acme.widgets.body" {
		t.Fatalf("last topic = %s, want the body copy", got)
	}
	own, copied := publisher.published[0], publisher.published[2]
	fields := bodyObject(t, []byte(copied.GithubBody))
	if string(fields["action"]) != `"test"` || string(fields["commits"]) != commits {
		t.Error("the body copy's projection changed the action or the bytes of the commits")
	}
	for _, object := range []string{"head_commit", "repository", "sender"} {
		nested := bodyObject(t, fields[object])
		if _, ok := nested["url"]; ok {
			t.Errorf("the projection retains %s.url", object)
		}
		if _, ok := nested["id"]; ok && object != "repository" {
			t.Errorf("the projection retains %s.id", object)
		}
	}
	// The copy keeps repository.id, as sent: ctx-memory reads it (bus.rs:625-629).
	if id := string(bodyObject(t, fields["repository"])["id"]); id != "987654321" {
		t.Errorf("the body copy carries repository.id %q, want 987654321 as the delivery sent it", id)
	}
	// The push's own envelope keeps of each commit the paths the merge window reads.
	if cut := bodyObject(t, []byte(own.GithubBody)); string(cut["commits"]) != `[{"added":[],"modified":[".github/CODEOWNERS"],"removed":[]}]` {
		t.Errorf("the own envelope carries commits %s, want each commit's added, modified and removed paths alone", cut["commits"])
	}
}

func TestTheRouteOmitsBodiesOfOtherGitHubEvents(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		event, fixture string
		topics         int
	}{
		{"merge_group", "recorded/merge_group-checks_requested.json", 1},
		{"workflow_run", "workflow-run-default-branch-push.json", 2},
		{"check_run", "check-run-actions-job-without-pr.json", 1},
	} {
		t.Run(row.event, func(t *testing.T) {
			t.Parallel()
			publisher := &bodyPublisher{tooLarge: true}
			handler := GitHubHandler("s", "@legion", "", publisher, &mockRecorder{}, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil), WithBodies(true))
			raw := githubFixtureBody(t, row.fixture)
			if rec := serveSigned(handler, row.event, uuid.NewString(), raw, "", ""); rec.Code != http.StatusOK || len(publisher.published) != row.topics {
				t.Fatalf("status = %d %q, published %d envelopes, want 200 and %d envelopes", rec.Code, rec.Body.String(), len(publisher.published), row.topics)
			}
			if publisher.refused != 0 {
				t.Errorf("the publisher refused %d envelopes with a body, want none", publisher.refused)
			}
			for _, item := range publisher.published {
				if item.GithubEvent != "" || item.GithubBody != "" || item.GithubBodyOmitted != nil || item.Payload == "" {
					t.Errorf("%s carries %q, %d body bytes, marker %v, payload %q, want just the payload", item.Topic, item.GithubEvent, len(item.GithubBody), item.GithubBodyOmitted, item.Payload)
				}
			}
		})
	}
}

// ctxShape is what ctx-memory reads of one kind's body, in dotted paths: a name followed by []
// stands for each item of that array, and a path that ends in {} for a field read only for being
// there. fields are the paths a projection keeps; required are the paths whose absence makes the
// listener send the github_body_omitted marker rather than a body that ctx would take for whole.
// The lists are those CTX gave (Envoy e414ad63, 30 Dec 2026), as ctx-memory v0.4.32-15 reads them:
// Event::parse (src/source/github/bus.rs:556-650) the action, the repository and the
// installation; Item::new (src/source/github/bus/changes.rs:270-310) the item's number, a comment's
// id and, of a sub_issues delivery, the issue of the delivery's own repository; issue_built,
// pull_as_issue, comment_built, review_built and review_comment_built
// (src/source/github/records.rs:61-254, 476-525) the rest.
type ctxShape struct {
	fields, required []string
}

func (s ctxShape) with(more ...ctxShape) ctxShape {
	out := ctxShape{fields: slices.Clone(s.fields), required: slices.Clone(s.required)}
	for _, m := range more {
		out.fields = append(out.fields, m.fields...)
		out.required = append(out.required, m.required...)
	}
	return out
}

// ctxCommon is what ctx reads of every kind (Event::parse, src/source/github/bus.rs:556-634).
var ctxCommon = ctxShape{
	fields:   []string{"action", "repository.id", "repository.full_name", "installation.id"},
	required: []string{"action"},
}

func ctxIssue(at string) ctxShape {
	s := ctxShape{fields: []string{at + ".pull_request{}"}, required: []string{at + ".user", at + ".assignees"}}
	for _, field := range []string{"number", "title", "body", "html_url", "state", "updated_at", "user.login", "user.id", "user.type", "assignees[].login"} {
		s.fields = append(s.fields, at+"."+field)
		s.required = append(s.required, at+"."+field)
	}
	return s
}

func ctxComment(parent string) ctxShape {
	s := ctxShape{fields: []string{parent + ".number"}, required: []string{parent + ".number", "comment.user"}}
	for _, field := range []string{"id", "body", "html_url", "created_at", "updated_at", "user.login", "user.id", "user.type"} {
		s.fields = append(s.fields, "comment."+field)
		s.required = append(s.required, "comment."+field)
	}
	return s
}

// decodeNumbers decodes JSON with each number as GitHub sent it, so that an id that became a
// string, or a number re-encoded, compares unequal.
func decodeNumbers(t *testing.T, raw []byte) any {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var value any
	if err := dec.Decode(&value); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
	return value
}

func ctxVariant(t *testing.T, raw []byte, change func(map[string]any)) []byte {
	t.Helper()
	body, ok := decodeNumbers(t, raw).(map[string]any)
	if !ok {
		t.Fatalf("the body %s is no object", raw)
	}
	change(body)
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}

// ctxExpected keeps fields of raw, a delivery or a projection of one: each field as raw holds it,
// an array's items each with the fields kept of it, and {} for a field read for being there where
// raw holds an object.
func ctxExpected(raw any, fields []string) any {
	object, ok := raw.(map[string]any)
	if !ok {
		return raw
	}
	rests := map[string][]string{}
	for _, field := range fields {
		name, rest, _ := strings.Cut(field, ".")
		rests[name] = append(rests[name], rest)
	}
	out := map[string]any{}
	for name, below := range rests {
		key, presence := strings.CutSuffix(name, "{}")
		key, items := strings.CutSuffix(key, "[]")
		value, ok := object[key]
		if !ok {
			continue
		}
		switch list, isList := value.([]any); {
		case presence:
			if _, isObject := value.(map[string]any); isObject {
				value = map[string]any{}
			}
		case items && isList:
			kept := make([]any, len(list))
			for i, item := range list {
				kept[i] = ctxExpected(item, below)
			}
			value = kept
		case !slices.Contains(below, ""):
			value = ctxExpected(value, below)
		}
		out[key] = value
	}
	return out
}

// ctxPick is the value at path in raw, the first item's for a name followed by [].
func ctxPick(raw any, path string) (any, bool) {
	value := raw
	for name := range strings.SplitSeq(strings.TrimSuffix(path, "{}"), ".") {
		key, items := strings.CutSuffix(name, "[]")
		object, ok := value.(map[string]any)
		if !ok {
			return nil, false
		}
		if value, ok = object[key]; !ok {
			return nil, false
		}
		if items {
			list, ok := value.([]any)
			if !ok || len(list) == 0 {
				return nil, false
			}
			value = list[0]
		}
	}
	return value, true
}

// ctxDelete takes the field at path out of raw, of the first item for a name followed by [].
func ctxDelete(raw any, path string) bool {
	parent, name := "", strings.TrimSuffix(path, "{}")
	if at := strings.LastIndex(name, "."); at >= 0 {
		parent, name = name[:at], name[at+1:]
	}
	holder := raw
	if parent != "" {
		var ok bool
		if holder, ok = ctxPick(raw, parent); !ok {
			return false
		}
	}
	object, ok := holder.(map[string]any)
	if _, there := object[name]; !ok || !there {
		return false
	}
	delete(object, name)
	return true
}

// ctxSet sets the field at path in raw, which holds the field's parent, to value.
func ctxSet(t *testing.T, raw any, path string, value any) {
	t.Helper()
	if !ctxDelete(raw, path) {
		t.Fatalf("the delivery holds no %s to change", path)
	}
	parent, name := "", path
	if at := strings.LastIndex(path, "."); at >= 0 {
		parent, name = path[:at], path[at+1:]
	}
	holder := raw
	if parent != "" {
		holder, _ = ctxPick(raw, parent)
	}
	holder.(map[string]any)[name] = value
}

// ctxDiffers names each of fields whose value differs between raw and projected, or that one of
// them holds and the other does not.
func ctxDiffers(raw, projected any, fields []string) []string {
	var differ []string
	for _, field := range fields {
		sent, inRaw := ctxPick(raw, field)
		kept, inProjection := ctxPick(projected, field)
		if inRaw != inProjection || !reflect.DeepEqual(sent, kept) {
			differ = append(differ, field)
		}
	}
	return differ
}

// subIssuesDelivery is a sub_issues delivery of the action, as GitHub sends one where both issues
// are in the delivery's repository: octokit/webhooks holds no sub_issues example, so its parent is
// the issue of octokit's issues opened example and its sub-issue that issue numbered 2.
func subIssuesDelivery(t *testing.T, action string) []byte {
	t.Helper()
	opened := githubFixtureBody(t, "recorded/issues-opened.json")
	parent, _ := decodeNumbers(t, opened).(map[string]any)
	sub, _ := decodeNumbers(t, opened).(map[string]any)
	child, _ := sub["issue"].(map[string]any)
	htmlURL, _ := child["html_url"].(string)
	child["number"], child["id"], child["title"] = json.Number("2"), json.Number("1000009"), "A sub-issue"
	child["html_url"] = strings.TrimSuffix(htmlURL, "/1") + "/2"
	issue, _ := parent["issue"].(map[string]any)
	body, err := json.Marshal(map[string]any{
		"action": action, "parent_issue_id": issue["id"], "parent_issue": issue, "sub_issue_id": child["id"], "sub_issue": child,
		"repository": parent["repository"], "sender": parent["sender"],
	})
	if err != nil {
		t.Fatal(err)
	}
	return body
}

type ctxKindRow struct {
	name, event string
	body        []byte
	shape       ctxShape
	own         []string // the delivery's own subjects, after the repository's, before its body copy
	number      string   // the path of the number the subject and a marker name
	object      string   // the path of the id a marker names
}

func ctxKindRows(t *testing.T) []ctxKindRow {
	t.Helper()
	comment := githubFixtureBody(t, "recorded/issue_comment-created.json")
	return []ctxKindRow{
		{"an issue opened", "issues", githubFixtureBody(t, "recorded/issues-opened.json"), ctxCommon.with(ctxIssue("issue")), []string{"issue.1"}, "issue.number", "issue.id"},
		{"an issue comment", "issue_comment", comment, ctxCommon.with(ctxComment("issue")), []string{"issue.1.comment"}, "issue.number", "comment.id"},
		{"an issue comment that mentions the trigger", "issue_comment", ctxVariant(t, comment, func(body map[string]any) {
			body["comment"].(map[string]any)["body"] = "@legion please look"
		}), ctxCommon.with(ctxComment("issue")), []string{"issue.1.mention", "mention", "issue.1.comment"}, "issue.number", "comment.id"},
		{"a review comment", "pull_request_review_comment", githubFixtureBody(t, "recorded/pull_request_review_comment-created.json"), ctxCommon.with(ctxComment("pull_request")), []string{"pr.2.comment"}, "pull_request.number", "comment.id"},
		{"a sub-issue added, read for its parent", "sub_issues", subIssuesDelivery(t, "sub_issue_added"), ctxCommon.with(ctxIssue("parent_issue")), []string{"issue.1.sub_issue"}, "parent_issue.number", "parent_issue.id"},
		{"a parent added, read for its sub-issue", "sub_issues", subIssuesDelivery(t, "parent_issue_added"), ctxCommon.with(ctxIssue("sub_issue")), []string{"issue.2.sub_issue"}, "sub_issue.number", "sub_issue.id"},
	}
}

// ctxServe serves the delivery and answers its envelopes, which it checks are on the delivery's own
// subjects (after its repository's), or, for own nil, on some subjects, and never on its body copy's:
// these kinds carry the whole projection on their own envelopes, so a copy would repeat them.
func ctxServe(t *testing.T, event string, body []byte, own []string) []contracts.Envelope {
	t.Helper()
	return ctxServeWithin(t, event, body, own, 1<<20)
}

// ctxServeWithin is ctxServe on a hub whose max payload is maxPayload bytes.
func ctxServeWithin(t *testing.T, event string, body []byte, own []string, maxPayload int64) []contracts.Envelope {
	t.Helper()
	const repository = "notifications.github.scrubbed-login-1.Hello-World."
	publisher := &bodyPublisher{maxPayload: maxPayload}
	handler := GitHubHandler("s", "@legion", "", publisher, &mockRecorder{}, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil), WithBodies(true))
	if rec := serveSigned(handler, event, uuid.NewString(), body, "", ""); rec.Code != http.StatusOK {
		t.Fatalf("status = %d %q, want 200", rec.Code, rec.Body.String())
	}
	var got []string
	for _, item := range publisher.published {
		got = append(got, item.Topic)
	}
	want := make([]string, 0, len(own))
	for _, subject := range own {
		want = append(want, repository+subject)
	}
	if len(got) == 0 {
		t.Fatal("published nothing, want the delivery's own envelopes")
	}
	if own == nil && !slices.Contains(got, repository+contracts.GithubBodyKind) {
		want = got
	}
	if !slices.Equal(got, want) {
		t.Fatalf("published on %q, want the delivery's own subjects and no body copy, %q", got, want)
	}
	return publisher.published
}

// Each envelope of an issue, issue comment, review comment or sub-issue delivery, its own and its
// mention copies, carries each field CTX listed of the body, and the repository's full_name, which
// ctx reads too (Event::parse, src/source/github/bus.rs:606-617), with the value GitHub sent
// (ctxShape). The test checks those fields one by one, not the whole body, so that its expected
// value does not copy shapes.go's list. That the body holds nothing more, it checks with literal
// fields the delivery holds and no reader needs (the sender, the repository's name and owner, an
// issue's labels and reactions, a comment's reactions and node id), and of a sub_issues delivery
// that the body keeps the issue of the delivery's repository alone, the one ctx reads, and not the
// other, which can be another repository's.
func TestTheRouteProjectsTheFieldsCTXListedOfIssuesAndComments(t *testing.T) {
	t.Parallel()
	rows := ctxKindRows(t)
	issue := rows[0].body
	rows = append(rows,
		ctxKindRow{"an issue with no author, no assignee, an installation and a pull request", "issues", ctxVariant(t, issue, func(body map[string]any) {
			fields := body["issue"].(map[string]any)
			fields["user"], fields["assignees"] = nil, []any{}
			fields["pull_request"] = map[string]any{"url": "https://example.invalid/repos/o/r/pulls/1", "merged_at": nil}
			body["installation"] = map[string]any{"id": json.Number("1000099"), "node_id": "SCRUBBED_NODE_ID_99"}
		}), rows[0].shape, rows[0].own, rows[0].number, rows[0].object},
		ctxKindRow{"a sub-issue of another repository added", "sub_issues", ctxVariant(t, subIssuesDelivery(t, "sub_issue_added"), func(body map[string]any) {
			body["sub_issue"].(map[string]any)["title"] = "A title of another repository"
			body["sub_issue_repo"] = map[string]any{"full_name": "scrubbed-login-1/private-elsewhere", "id": json.Number("1000098")}
		}), rows[4].shape, rows[4].own, rows[4].number, rows[4].object},
	)
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			raw := decodeNumbers(t, row.body)
			want := ctxExpected(raw, row.shape.fields)
			side, _, _ := strings.Cut(row.number, ".")
			absent := []string{"sender", "repository.name", "repository.owner"}
			if strings.HasSuffix(side, "issue") {
				absent = append(absent, side+".labels", side+".reactions")
			}
			if strings.HasPrefix(row.object, "comment.") {
				absent = append(absent, "comment.reactions", "comment.node_id")
			}
			switch side {
			case "parent_issue":
				absent = append(absent, "sub_issue", "sub_issue_id")
			case "sub_issue":
				absent = append(absent, "parent_issue", "parent_issue_id")
			}
			// Unread fields that only some deliveries hold: the sub-issue's repository, and the
			// variant's installation node id and pull request url.
			for _, path := range []string{"sub_issue_repo", "installation.node_id", side + ".pull_request.url"} {
				if _, ok := ctxPick(raw, path); ok {
					absent = append(absent, path)
				}
			}
			for _, path := range absent {
				if _, ok := ctxPick(raw, path); !ok {
					t.Fatalf("the delivery holds no %s, so the check that no envelope carries it could not fail", path)
				}
			}
			for _, item := range ctxServe(t, row.event, row.body, row.own) {
				if item.GithubEvent != row.event || item.GithubBodyOmitted != nil || item.GithubBody == "" {
					t.Fatalf("%s carries event %q, marker %+v and %d bytes of body, want the projection", item.Topic, item.GithubEvent, item.GithubBodyOmitted, len(item.GithubBody))
				}
				got := decodeNumbers(t, []byte(item.GithubBody))
				if kept := ctxExpected(got, row.shape.fields); !reflect.DeepEqual(kept, want) {
					keptJSON, _ := json.Marshal(kept)
					expected, _ := json.Marshal(want)
					t.Errorf("%s carries, of the listed fields,\n%s\nwant each as GitHub sent it:\n%s", item.Topic, keptJSON, expected)
				}
				if strings.Contains(item.GithubBody, "another repository") {
					t.Errorf("%s carries the other repository's issue: %s", item.Topic, item.GithubBody)
				}
				for _, path := range absent {
					if value, ok := ctxPick(got, path); ok {
						t.Errorf("%s carries the delivery's %s: %v", item.Topic, path, value)
					}
				}
				// Negative control: the comparison sees an author's type go, and an array of assignees.
				for _, path := range row.shape.required {
					if !strings.HasSuffix(path, ".user.type") && !strings.HasSuffix(path, ".assignees") {
						continue
					}
					mutated := decodeNumbers(t, []byte(item.GithubBody))
					if ctxDelete(mutated, path) && reflect.DeepEqual(ctxExpected(mutated, row.shape.fields), want) {
						t.Errorf("negative control: the comparison missed %s taken out of %s", path, item.Topic)
					}
				}
			}
		})
	}
}

// A delivery of one of those kinds that lacks a field ctx reads goes as the github_body_omitted
// marker on each of its envelopes, never as a body that ctx would take for whole. The marker names
// the delivery's object, as ctx's read of it from GitHub takes it: the item's number, and the
// comment's or issue's id. Where the delivery lacks the number, or a comment its id, a marker would
// name nothing ctx can read in its place, and ctx fails its read of the repository on such a marker
// (src/source/github/bus/changes.rs:145-147, 257-262): the envelopes carry neither a body nor a
// marker then, as on main, and ctx reads the repository from GitHub. A field ctx reads where GitHub
// sends it, such as the installation's id, leaves the body whole when the delivery lacks it.
func TestABodyThatLacksAFieldCtxReadsGoesAsTheMarker(t *testing.T) {
	t.Parallel()
	for _, row := range ctxKindRows(t) {
		raw := decodeNumbers(t, row.body)
		number, _ := ctxPick(raw, row.number)
		object, _ := ctxPick(raw, row.object)
		for _, path := range row.shape.required {
			t.Run(row.name+" without "+path, func(t *testing.T) {
				t.Parallel()
				body := ctxVariant(t, row.body, func(body map[string]any) {
					if !ctxDelete(body, path) {
						t.Fatalf("the delivery holds no %s to take out", path)
					}
				})
				// The number names the subject, and a sub_issues delivery's action picks the issue
				// whose number it names: without either, the subject is another, which this test leaves
				// to the normalizer's. Without its action, a sub_issues delivery names its parent, as
				// one GitHub sends to the parent's repository does. A comment mentions the trigger only
				// where its action is created and its body names the trigger
				// (contracts.githubCommentBody): without either, it has no mention copies. A marker
				// names no object the delivery lacks.
				own, wantNumber, wantObject, unnamed := row.own, fmt.Sprint(number), fmt.Sprint(object), false
				switch {
				case path == row.number:
					own, unnamed = nil, true
				case path == "action" && row.event == "sub_issues":
					parent, _ := ctxPick(raw, "parent_issue.number")
					parentID, _ := ctxPick(raw, "parent_issue.id")
					own, wantNumber, wantObject = nil, fmt.Sprint(parent), fmt.Sprint(parentID)
				case (path == "action" || path == "comment.body") && len(row.own) > 1:
					own = row.own[len(row.own)-1:]
				case path == row.object:
					wantObject, unnamed = "", strings.HasPrefix(path, "comment.")
				}
				for _, item := range ctxServe(t, row.event, body, own) {
					marker := item.GithubBodyOmitted
					if unnamed {
						if item.GithubBody != "" || item.GithubEvent != "" || marker != nil {
							t.Errorf("%s carries %d bytes of body, event %q and marker %+v, want neither, as on main", item.Topic, len(item.GithubBody), item.GithubEvent, marker)
						}
						continue
					}
					if item.GithubBody != "" || item.GithubEvent != row.event || marker == nil {
						t.Fatalf("%s carries %d bytes of body %s, event %q and marker %+v, want the marker alone", item.Topic, len(item.GithubBody), item.GithubBody, item.GithubEvent, marker)
					}
					if marker.Event != row.event || marker.Number != wantNumber || marker.ObjectID != wantObject ||
						marker.BodyBytes != int64(len(body)) || marker.Repository != "scrubbed-login-1/Hello-World" || !strings.Contains(marker.BodyOmitted, path) {
						t.Errorf("%s carries the marker %+v, want event %s, number %q, object %q, %d body bytes and a reason that names %s", item.Topic, *marker, row.event, wantNumber, wantObject, len(body), path)
					}
				}
			})
		}
	}
	for _, row := range []struct {
		name, path string
		row        int
	}{
		{"an issue without its repository's id", "repository.id", 0},
		{"a review comment without its installation", "installation.id", 3},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			kind := ctxKindRows(t)[row.row]
			body := ctxVariant(t, kind.body, func(body map[string]any) {
				if !ctxDelete(body, row.path) {
					t.Fatalf("the delivery holds no %s to take out", row.path)
				}
			})
			want := ctxExpected(decodeNumbers(t, body), kind.shape.fields)
			for _, item := range ctxServe(t, kind.event, body, kind.own) {
				if item.GithubBodyOmitted != nil || !reflect.DeepEqual(decodeNumbers(t, []byte(item.GithubBody)), want) {
					t.Errorf("%s carries marker %+v and body %s, want the projection without %s", item.Topic, item.GithubBodyOmitted, item.GithubBody, row.path)
				}
			}
		})
	}
}

// A delivery of one of those kinds that holds a field ctx reads in a form ctx cannot read goes as
// the marker too: as another JSON type, as a number that is not a whole one of 64 bits, or as null
// where GitHub sends no null. ctx takes the item as an object and its number as an unsigned
// integer, and otherwise fails its whole read of the lane (Item::new,
// src/source/github/bus/changes.rs:286-292), where the marker has it read the one object from
// GitHub. Where the item then has no number ctx can read, or a comment no id, the envelopes carry
// neither a body nor a marker, as on main. An author, and an issue's body, that GitHub sends as null
// stay null: the control is a body with them null, which goes whole.
func TestABodyThatHoldsAFieldCtxReadsInAnotherFormGoesAsTheMarker(t *testing.T) {
	t.Parallel()
	type form struct {
		name, path string
		value      any
		unnamed    bool // the item has no number ctx can read, or a comment no id
	}
	for _, row := range ctxKindRows(t) {
		item, _, _ := strings.Cut(row.number, ".")
		number, _ := ctxPick(decodeNumbers(t, row.body), row.number)
		changes := []form{
			{"its action a number", "action", json.Number("1"), false},
			{"its number a string", row.number, fmt.Sprint(number), false},
			{"its number negative", row.number, json.Number("-" + fmt.Sprint(number)), true},
			{"its number a fraction", row.number, json.Number(fmt.Sprint(number) + ".5"), true},
			{"its number past 64 bits", row.number, json.Number("18446744073709551616"), true},
			{"its " + item + " null", item, nil, true},
		}
		nulls := []string{item + ".user", item + ".body"}
		if strings.HasPrefix(row.object, "comment.") {
			changes = append(changes, form{"its comment null", "comment", nil, true})
			nulls = []string{"comment.user"}
		}
		for _, change := range changes {
			t.Run(row.name+" with "+change.name, func(t *testing.T) {
				t.Parallel()
				body := ctxVariant(t, row.body, func(body map[string]any) { ctxSet(t, body, change.path, change.value) })
				for _, envelope := range ctxServe(t, row.event, body, nil) {
					marker := envelope.GithubBodyOmitted
					switch {
					case change.unnamed:
						if envelope.GithubBody != "" || envelope.GithubEvent != "" || marker != nil {
							t.Errorf("%s carries %d bytes of body %s, event %q and marker %+v, want neither, as on main", envelope.Topic, len(envelope.GithubBody), envelope.GithubBody, envelope.GithubEvent, marker)
						}
					case envelope.GithubBody != "" || marker == nil || marker.Event != row.event || !strings.Contains(marker.BodyOmitted, change.path):
						t.Errorf("%s carries %d bytes of body %s and marker %+v, want the marker, its reason naming %s", envelope.Topic, len(envelope.GithubBody), envelope.GithubBody, marker, change.path)
					}
				}
			})
		}
		t.Run(row.name+" with "+strings.Join(nulls, " and ")+" null", func(t *testing.T) {
			t.Parallel()
			body := ctxVariant(t, row.body, func(body map[string]any) {
				for _, path := range nulls {
					ctxSet(t, body, path, nil)
				}
			})
			for _, envelope := range ctxServe(t, row.event, body, row.own) {
				if envelope.GithubBodyOmitted != nil || envelope.GithubBody == "" {
					t.Fatalf("%s carries marker %+v and %d bytes of body, want the projection", envelope.Topic, envelope.GithubBodyOmitted, len(envelope.GithubBody))
				}
				projected := decodeNumbers(t, []byte(envelope.GithubBody))
				for _, path := range nulls {
					if value, ok := ctxPick(projected, path); !ok || value != nil {
						t.Errorf("%s carries %s = %v (%t), want null as GitHub sent it", envelope.Topic, path, value, ok)
					}
				}
			}
		})
	}
}

// A sub_issues delivery whose action key is not exactly "action", or is there twice, goes as the
// marker of the issue its subject names: the listener names the subject's issue by the key
// "action" alone (contracts.GithubSubIssueSide), and ctx reads the key "action", so a body that
// names the action otherwise could carry the other issue, which can be another repository's, on
// this issue's subject. The marker names the parent, as the subject does.
func TestASubIssueChangeThatNamesItsActionOtherwiseGoesAsTheMarker(t *testing.T) {
	t.Parallel()
	added := subIssuesDelivery(t, "sub_issue_added")
	raw := decodeNumbers(t, added)
	parent, _ := ctxPick(raw, "parent_issue.number")
	parentID, _ := ctxPick(raw, "parent_issue.id")
	const named = `"action":"sub_issue_added"`
	if !bytes.Contains(added, []byte(named)) || !bytes.HasSuffix(added, []byte("}")) {
		t.Fatalf("the delivery %s holds no %s, or does not end its object last", added, named)
	}
	// Without the key "action" the subject is the normalizer's, which this test leaves to it.
	for _, row := range []struct {
		name, body string
		own        []string
	}{
		{"a second action named Action", strings.TrimSuffix(string(added), "}") + `,"Action":"parent_issue_added"}`, []string{"issue.1.sub_issue"}},
		{"its action named Action", strings.Replace(string(added), named, `"Action":"parent_issue_added"`, 1), nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			for _, envelope := range ctxServe(t, "sub_issues", []byte(row.body), row.own) {
				marker := envelope.GithubBodyOmitted
				if envelope.GithubBody != "" || marker == nil || marker.Number != fmt.Sprint(parent) || marker.ObjectID != fmt.Sprint(parentID) || !strings.Contains(marker.BodyOmitted, "action") {
					t.Errorf("%s carries %d bytes of body %s and marker %+v, want the marker of issue %v (id %v), its reason naming action", envelope.Topic, len(envelope.GithubBody), envelope.GithubBody, marker, parent, parentID)
				}
			}
		})
	}
}

// githubBodyMaxRunes is the longest body GitHub takes for an issue or a comment: 65,536 code points
// (its answer to a longer one: "Body is too long (maximum is 65536 characters)").
const githubBodyMaxRunes = 65536

// The longest body GitHub allows, of a character that takes the most bytes once escaped twice (< is
// \u003c in GitHub's JSON, and \\u003c in the envelope, which holds the projection as a string),
// leaves each envelope of an issue, a comment, a mention and a sub-issue change under the hub's
// default max payload of 1 MiB less the 8 KiB the docs keep for its headers and a session relay's
// frame (docs/site/src/content/docs/dispatch/envoy.md), with the body whole: the projection cuts no
// body, and the payload caps its own copy of it. The mention's three envelopes carry the most
// beside it. Control: on a hub with half that room, each envelope carries the marker in place of
// the body, so the hub refuses none.
func TestTheLongestBodyGitHubAllowsFitsTheHubOrGoesAsTheMarker(t *testing.T) {
	t.Parallel()
	rows := ctxKindRows(t)
	for _, row := range []struct {
		kind       ctxKindRow
		path, lead string
	}{
		{rows[0], "issue.body", ""},
		{rows[1], "comment.body", ""},
		{rows[2], "comment.body", "@legion "},
		{rows[3], "comment.body", ""},
		{rows[4], "parent_issue.body", ""},
	} {
		t.Run(row.kind.name, func(t *testing.T) {
			t.Parallel()
			text := row.lead + strings.Repeat("<", githubBodyMaxRunes-len(row.lead))
			body := ctxVariant(t, row.kind.body, func(body map[string]any) {
				parent, name, _ := strings.Cut(row.path, ".")
				body[parent].(map[string]any)[name] = text
			})
			if !bytes.Contains(body, []byte(`\u003c`)) {
				t.Fatalf("the delivery holds its body's < unescaped, want GitHub's longest escape \\u003c")
			}
			const hub, room = 1 << 20, 8 << 10
			var largest int64
			for _, item := range ctxServeWithin(t, row.kind.event, body, row.kind.own, hub) {
				size := marshalledSize(t, item)
				largest = max(largest, size)
				t.Logf("%s: %d bytes", item.Topic, size)
				if item.GithubBodyOmitted != nil || strings.Count(item.GithubBody, `\u003c`) != githubBodyMaxRunes-len(row.lead) {
					t.Errorf("%s carries marker %+v and %d escaped < of the body's %d, want the body whole", item.Topic, item.GithubBodyOmitted, strings.Count(item.GithubBody, `\u003c`), githubBodyMaxRunes-len(row.lead))
				}
				if size > hub-room {
					t.Errorf("%s is %d bytes, past the hub's %d less the %d kept for its headers", item.Topic, size, hub, room)
				}
			}
			small := largest / 2
			for _, item := range ctxServeWithin(t, row.kind.event, body, row.kind.own, small) {
				marker := item.GithubBodyOmitted
				if item.GithubBody != "" || marker == nil || marker.BodyBytes != int64(len(body)) {
					t.Errorf("on a hub of %d bytes %s carries %d bytes of body and marker %+v, want the marker of %d body bytes", small, item.Topic, len(item.GithubBody), marker, len(body))
				}
				if size := marshalledSize(t, item); size > small {
					t.Errorf("on a hub of %d bytes %s is %d bytes", small, item.Topic, size)
				}
			}
		})
	}
}

// The body copy of a pull request, a review and a push carries each field ctx-memory reads of it,
// as GitHub sent it. ctx takes a body without the pull request's or the review's html_url, or the
// push's compare, for a cut one and builds nothing from it (Event::parse,
// src/source/github/bus.rs:592-604), and from v0.4.32-17 it reads a pull request again from GitHub
// where its body has no assignees key, or an author no type, so GitHub's empty list of assignees
// stays [] and an author GitHub sends as null stays null.
func TestTheBodyCopyCarriesWhatCtxReadsOfAPullRequestAReviewAndAPush(t *testing.T) {
	t.Parallel()
	pullRequest := ctxCommon.with(ctxShape{fields: []string{"pull_request.number", "pull_request.title", "pull_request.body", "pull_request.html_url", "pull_request.url",
		"pull_request.state", "pull_request.updated_at", "pull_request.user.login", "pull_request.user.id", "pull_request.user.type", "pull_request.assignees[].login"}})
	review := ctxCommon.with(ctxShape{fields: []string{"pull_request.number", "review.id", "review.state", "review.submitted_at", "review.body", "review.html_url",
		"review.user.login", "review.user.id", "review.user.type"}})
	push := ctxCommon.with(ctxShape{fields: []string{"ref", "before", "after", "compare", "forced", "commits"}})
	opened := githubFixtureBody(t, "recorded/pull_request-opened.json")
	submitted := githubFixtureBody(t, "recorded/pull_request_review-submitted.json")
	for _, row := range []struct {
		name, event string
		body        []byte
		shape       ctxShape
		whole       string   // the field without which ctx takes the body for a cut one
		control     []string // fields whose removal from the copy this test must see
		null        string   // a field GitHub sent as null, which the copy keeps as null
	}{
		{"a pull request", "pull_request", opened, pullRequest, "pull_request.html_url", []string{"pull_request.assignees", "pull_request.user.type", "pull_request.user.id"}, ""},
		{"a pull request with no assignee and no author", "pull_request", ctxVariant(t, opened, func(body map[string]any) {
			fields := body["pull_request"].(map[string]any)
			fields["assignees"], fields["user"] = []any{}, nil
		}), pullRequest, "pull_request.html_url", []string{"pull_request.assignees"}, "pull_request.user"},
		{"a review", "pull_request_review", submitted, review, "review.html_url", []string{"review.user.type", "review.user.id", "review.html_url"}, ""},
		{"a review with no author", "pull_request_review", ctxVariant(t, submitted, func(body map[string]any) {
			body["review"].(map[string]any)["user"] = nil
		}), review, "review.html_url", []string{"review.html_url"}, "review.user"},
		{"a push", "push", githubFixtureBody(t, "recorded/push.json"), push, "compare", []string{"compare", "commits"}, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			publisher := &bodyPublisher{maxPayload: 1 << 20}
			handler := GitHubHandler("s", "@legion", "", publisher, &mockRecorder{}, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil), WithBodies(true))
			if rec := serveSigned(handler, row.event, uuid.NewString(), row.body, "", ""); rec.Code != http.StatusOK || len(publisher.published) == 0 {
				t.Fatalf("status = %d %q, %d envelopes, want 200 and the delivery's envelopes", rec.Code, rec.Body.String(), len(publisher.published))
			}
			copied := publisher.published[len(publisher.published)-1]
			if !strings.HasSuffix(copied.Topic, "."+contracts.GithubBodyKind) || copied.GithubBody == "" {
				t.Fatalf("the last envelope is on %s with %d bytes of body, want the body copy", copied.Topic, len(copied.GithubBody))
			}
			raw := decodeNumbers(t, row.body)
			// faults names what keeps ctx from taking projected for the whole of raw's fields.
			faults := func(projected any) []string {
				differ := ctxDiffers(raw, projected, row.shape.fields)
				if _, ok := ctxPick(projected, row.whole); !ok {
					differ = append(differ, row.whole+" (ctx takes the body for a cut one)")
				}
				if value, ok := ctxPick(projected, row.null); row.null != "" && (!ok || value != nil) {
					differ = append(differ, row.null+" (null where GitHub sent null)")
				}
				sent, _ := ctxPick(raw, "pull_request.assignees")
				kept, _ := ctxPick(projected, "pull_request.assignees")
				sentList, _ := sent.([]any)
				if keptList, isList := kept.([]any); row.event == "pull_request" && (!isList || len(keptList) != len(sentList)) {
					differ = append(differ, "pull_request.assignees (GitHub's list, [] for none)")
				}
				return differ
			}
			if differ := faults(decodeNumbers(t, []byte(copied.GithubBody))); len(differ) > 0 {
				t.Errorf("the body copy differs from the delivery in %q: %s", differ, copied.GithubBody)
			}
			// Negative control: the check sees each of these fields go from the copy.
			for _, path := range row.control {
				mutated := decodeNumbers(t, []byte(copied.GithubBody))
				if !ctxDelete(mutated, path) {
					t.Fatalf("negative control: the body copy holds no %s", path)
				}
				if len(faults(mutated)) == 0 {
					t.Errorf("negative control: the check missed %s taken out of the copy", path)
				}
			}
		})
	}
}

func bodyObject(t *testing.T, raw []byte) map[string]json.RawMessage {
	t.Helper()
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
		t.Fatalf("decode body object: %v", err)
	}
	return fields
}

func encodeBodyObject(t *testing.T, fields map[string]json.RawMessage) []byte {
	t.Helper()
	raw, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}
