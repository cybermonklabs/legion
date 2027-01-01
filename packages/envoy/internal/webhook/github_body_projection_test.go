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

	"github.com/cybermonklabs/legion/packages/envoy/githubbody"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bodybudget"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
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

// subIssuesDelivery is a sub_issues delivery of the action, as GitHub sends one where both issues
// are in the delivery's repository: octokit/webhooks holds no sub_issues example, so its parent is
// the issue of octokit's issues opened example and its sub-issue that issue numbered 2. Its
// installation is recordedInstallation's, as GitHub sends one to an App.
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
		"repository": parent["repository"], "sender": parent["sender"], "installation": recordedInstallation(t),
	})
	if err != nil {
		t.Fatal(err)
	}
	return body
}

// recordedInstallation is the installation of octokit's recorded review comment example, as GitHub
// sends one to an App. octokit's issue comment and issues examples hold none, and a check that an
// envelope carries the delivery's installation.id cannot fail on a delivery without one.
func recordedInstallation(t *testing.T) map[string]any {
	t.Helper()
	body, _ := decodeNumbers(t, githubFixtureBody(t, "recorded/pull_request_review_comment-created.json")).(map[string]any)
	installation, ok := body["installation"].(map[string]any)
	if !ok || installation["id"] == nil {
		t.Fatal("octokit's recorded review comment holds no installation id")
	}
	return installation
}

type ctxKindRow struct {
	name, event string
	body        []byte
	reads       string   // the key in ctxReads of what ctx reads of the delivery
	own         []string // the delivery's own subjects, after the repository's, before its body copy
	number      string   // the path of the number the subject and a marker name
	object      string   // the path of the id a marker names
}

func ctxKindRows(t *testing.T) []ctxKindRow {
	t.Helper()
	comment := ctxVariant(t, githubFixtureBody(t, "recorded/issue_comment-created.json"), func(body map[string]any) {
		body["installation"] = recordedInstallation(t)
	})
	return []ctxKindRow{
		{"an issue opened", "issues", githubFixtureBody(t, "recorded/issues-opened.json"), "issues", []string{"issue.1"}, "issue.number", "issue.id"},
		{"an issue comment", "issue_comment", comment, "issue_comment", []string{"issue.1.comment"}, "issue.number", "comment.id"},
		{"an issue comment that mentions the trigger", "issue_comment", ctxVariant(t, comment, func(body map[string]any) {
			body["comment"].(map[string]any)["body"] = "@legion please look"
		}), "issue_comment", []string{"issue.1.mention", "mention", "issue.1.comment"}, "issue.number", "comment.id"},
		{"a review comment", "pull_request_review_comment", githubFixtureBody(t, "recorded/pull_request_review_comment-created.json"), "pull_request_review_comment", []string{"pr.2.comment"}, "pull_request.number", "comment.id"},
		{"a sub-issue added, read for its parent", "sub_issues", subIssuesDelivery(t, "sub_issue_added"), "sub_issues", []string{"issue.1.sub_issue"}, "parent_issue.number", "parent_issue.id"},
		{"a parent added, read for its sub-issue", "sub_issues", subIssuesDelivery(t, "parent_issue_added"), "sub_issues/sub_issue", []string{"issue.2.sub_issue"}, "sub_issue.number", "sub_issue.id"},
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
// mention copies, carries each field ctx-memory reads of it (ctxReads), with the value GitHub sent.
// That the body holds nothing more, the test checks with literal fields the delivery holds and no
// reader needs (the sender, the repository's name and owner, an issue's labels and reactions, a
// comment's reactions and node id, and an edit's old title and body), and of a sub_issues delivery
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
		}), rows[0].reads, rows[0].own, rows[0].number, rows[0].object},
		ctxKindRow{"a sub-issue of another repository added", "sub_issues", ctxVariant(t, subIssuesDelivery(t, "sub_issue_added"), func(body map[string]any) {
			body["sub_issue"].(map[string]any)["title"] = "A title of another repository"
			body["sub_issue_repo"] = map[string]any{"full_name": "scrubbed-login-1/private-elsewhere", "id": json.Number("1000098")}
		}), rows[4].reads, rows[4].own, rows[4].number, rows[4].object},
		ctxKindRow{"an issue whose title and body were edited", "issues", ctxVariant(t, githubFixtureBody(t, "recorded/issues-edited.json"), func(body map[string]any) {
			body["changes"] = map[string]any{"title": oldText("An old title"), "body": oldText("An old body")}
		}), rows[0].reads, rows[0].own, rows[0].number, rows[0].object},
	)
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			raw := decodeNumbers(t, row.body)
			want := ctxReadsOf(t, row.reads, row.body)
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
			// Unread fields that only some deliveries hold: the sub-issue's repository, the
			// installation's node id, an issue's pull request url, and an edit's old texts.
			for _, path := range []string{"sub_issue_repo", "installation.node_id", side + ".pull_request.url", "changes.title.from", "changes.body.from"} {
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
				got := ctxReadsOf(t, row.reads, []byte(item.GithubBody))
				for _, path := range ctxReads[row.reads] {
					if !reflect.DeepEqual(got[path], want[path]) {
						t.Errorf("%s carries %s = %v, want %v as GitHub sent it", item.Topic, path, got[path], want[path])
					}
				}
				if strings.Contains(item.GithubBody, "another repository") {
					t.Errorf("%s carries the other repository's issue: %s", item.Topic, item.GithubBody)
				}
				projected := decodeNumbers(t, []byte(item.GithubBody))
				for _, path := range absent {
					if value, ok := ctxPick(projected, path); ok {
						t.Errorf("%s carries the delivery's %s: %v", item.Topic, path, value)
					}
				}
			}
		})
	}
}

// What ctx-memory v0.5.7 reads of an issue or a pull request to tell its old text from new
// (sjawhar/ctx-memory#331): each envelope of an issue or sub-issue delivery, and a pull request's
// body copy, carries the item's created_at as GitHub sent it, and an edited delivery's changes with
// the name of each field ctx reads that the edit changed, the title or the body, as {}: no old text.
// A pull request's edit of its base alone carries changes that name neither, which ctx reads as no
// edit of the text. A delivery without changes carries none.
func TestTheRouteCarriesWhenAnItemWasOpenedAndWhichTextAnEditChanged(t *testing.T) {
	t.Parallel()
	opened := githubFixtureBody(t, "recorded/issues-opened.json")
	edited := githubFixtureBody(t, "recorded/issues-edited.json")
	editedWith := func(changes map[string]any) []byte {
		return ctxVariant(t, edited, func(body map[string]any) { body["changes"] = changes })
	}
	labeled := ctxVariant(t, opened, func(body map[string]any) {
		body["action"] = "labeled"
		body["label"] = map[string]any{"id": json.Number("1000010"), "name": "bug", "color": "d73a4a"}
	})
	for _, row := range []struct {
		name, event string
		body        []byte
		own         []string // an issue's or sub-issue's own subjects; nil for a pull request, which ctx reads from its body copy
		item        string   // the object whose created_at ctx reads
		changes     string   // the changes ctx reads, as JSON; empty for none
	}{
		{"an issue opened", "issues", opened, []string{"issue.1"}, "issue", ""},
		{"an issue labeled", "issues", labeled, []string{"issue.1"}, "issue", ""},
		{"an issue edited, with the changes octokit recorded", "issues", edited, []string{"issue.1"}, "issue", `{}`},
		{"an issue whose title alone was edited", "issues", editedWith(map[string]any{"title": oldText("An old title")}), []string{"issue.1"}, "issue", `{"title":{}}`},
		{"an issue whose title and body were edited", "issues", editedWith(map[string]any{"title": oldText("An old title"), "body": oldText("An old body")}), []string{"issue.1"}, "issue", `{"title":{},"body":{}}`},
		{"a sub-issue added, read for its parent", "sub_issues", subIssuesDelivery(t, "sub_issue_added"), []string{"issue.1.sub_issue"}, "parent_issue", ""},
		{"a parent added, read for its sub-issue", "sub_issues", subIssuesDelivery(t, "parent_issue_added"), []string{"issue.2.sub_issue"}, "sub_issue", ""},
		{"a pull request opened", "pull_request", githubFixtureBody(t, "recorded/pull_request-opened.json"), nil, "pull_request", ""},
		{"a pull request whose title alone was edited", "pull_request", pullRequestEdited(t, map[string]any{"title": oldText("An old title")}), nil, "pull_request", `{"title":{}}`},
		{"a pull request whose base alone was edited", "pull_request", pullRequestEdited(t, map[string]any{"base": map[string]any{"ref": oldText("An old base")}}), nil, "pull_request", `{}`},
		{"a pull request whose body alone was edited", "pull_request", pullRequestEdited(t, map[string]any{"body": oldText("An old body")}), nil, "pull_request", `{"body":{}}`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			opening, _ := ctxPick(decodeNumbers(t, row.body), row.item+".created_at")
			if text, _ := opening.(string); text == "" {
				t.Fatalf("the delivery holds %s.created_at %v, want the time GitHub sent, so the check that the body carries it can fail", row.item, opening)
			}
			var read, all []contracts.Envelope
			if row.own != nil {
				read = ctxServe(t, row.event, row.body, row.own)
				all = read
			} else {
				publisher := &mockPublisher{}
				own, copied, _ := cutPublished(t, publisher, publisher, row.event, row.body)
				read, all = []contracts.Envelope{copied}, append(slices.Clone(own), copied)
			}
			for _, item := range all {
				if strings.Contains(item.GithubBody, "An old") {
					t.Errorf("%s carries an old text of the edit: %s", item.Topic, item.GithubBody)
				}
			}
			for _, item := range read {
				if item.GithubBodyOmitted != nil || item.GithubBody == "" {
					t.Fatalf("%s carries marker %+v and %d bytes of body, want the projection", item.Topic, item.GithubBodyOmitted, len(item.GithubBody))
				}
				projected := decodeNumbers(t, []byte(item.GithubBody))
				if got, ok := ctxPick(projected, row.item+".created_at"); !ok || got != opening {
					t.Errorf("%s carries %s.created_at %v (held: %v), want %v as GitHub sent it", item.Topic, row.item, got, ok, opening)
				}
				fields, _ := projected.(map[string]any)
				changes, ok := fields["changes"]
				switch {
				case row.changes == "" && ok:
					t.Errorf("%s carries changes %v, want none: the delivery holds none", item.Topic, changes)
				case row.changes != "" && (!ok || !reflect.DeepEqual(changes, decodeNumbers(t, []byte(row.changes)))):
					t.Errorf("%s carries changes %v (held: %v), want %s", item.Topic, changes, ok, row.changes)
				}
			}
		})
	}
}

// A delivery of one of those kinds that lacks a field ctx-memory requires goes as the
// github_body_omitted marker on each of its envelopes, never as a body that ctx would take for
// whole. The marker names the item's number and the comment's or issue's id, which ctx reads from
// GitHub in place of the body. A field ctx reads where GitHub sends it, such as the repository's
// id or the installation's, leaves the body whole when the delivery lacks it, and so does an issue's
// created_at, without which ctx reads the issue from GitHub itself (Omitted::partial).
func TestABodyThatLacksAFieldCtxReadsGoesAsTheMarker(t *testing.T) {
	t.Parallel()
	rows := ctxKindRows(t)
	for _, row := range []struct {
		name, path string
		kind       ctxKindRow
		marker     bool
	}{
		{"an issue without its action", "action", rows[0], true},
		{"an issue without its state", "issue.state", rows[0], true},
		{"an issue without an assignee's login", "issue.assignees[].login", rows[0], true},
		{"a comment without its html_url", "comment.html_url", rows[1], true},
		{"an issue without its repository's id", "repository.id", rows[0], false},
		{"a review comment without its installation", "installation.id", rows[3], false},
		{"an issue without its created_at", "issue.created_at", rows[0], false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			raw := decodeNumbers(t, row.kind.body)
			number, _ := ctxPick(raw, row.kind.number)
			object, _ := ctxPick(raw, row.kind.object)
			body := ctxVariant(t, row.kind.body, func(body map[string]any) {
				if !ctxDelete(body, row.path) {
					t.Fatalf("the delivery holds no %s to take out", row.path)
				}
			})
			for _, item := range ctxServe(t, row.kind.event, body, row.kind.own) {
				marker := item.GithubBodyOmitted
				switch {
				case !row.marker:
					if marker != nil || item.GithubBody == "" || !reflect.DeepEqual(ctxReadsOf(t, row.kind.reads, []byte(item.GithubBody)), ctxReadsOf(t, row.kind.reads, body)) {
						t.Errorf("%s carries marker %+v and body %s, want the projection without %s", item.Topic, marker, item.GithubBody, row.path)
					}
				case item.GithubBody != "" || item.GithubEvent != row.kind.event || marker == nil:
					t.Fatalf("%s carries %d bytes of body %s, event %q and marker %+v, want the marker alone", item.Topic, len(item.GithubBody), item.GithubBody, item.GithubEvent, marker)
				case marker.Event != row.kind.event || marker.Number != fmt.Sprint(number) || marker.ObjectID != fmt.Sprint(object) ||
					marker.BodyBytes != int64(len(body)) || marker.Repository != "scrubbed-login-1/Hello-World" || !strings.Contains(marker.BodyOmitted, row.path):
					t.Errorf("%s carries the marker %+v, want event %s, number %v, object %v, %d body bytes and a reason that names %s", item.Topic, *marker, row.kind.event, number, object, len(body), row.path)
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
// beside it. An edit of an issue whose old body was as long carries no old text (changes keeps the
// names of the fields it changed), so its envelope is no larger. Control: on a hub with half that
// room, each envelope carries the marker in place of the body, so the hub refuses none.
func TestTheLongestBodyGitHubAllowsFitsTheHubOrGoesAsTheMarker(t *testing.T) {
	t.Parallel()
	rows := ctxKindRows(t)
	edited := rows[0]
	edited.name, edited.body = "an issue whose body was edited", ctxVariant(t, githubFixtureBody(t, "recorded/issues-edited.json"), func(body map[string]any) {
		body["changes"] = map[string]any{"body": oldText("")}
	})
	for _, row := range []struct {
		kind       ctxKindRow
		path, lead string
		old        bool // the edit's old body, changes.body.from, is as long
	}{
		{rows[0], "issue.body", "", false},
		{rows[1], "comment.body", "", false},
		{rows[2], "comment.body", "@legion ", false},
		{rows[3], "comment.body", "", false},
		{rows[4], "parent_issue.body", "", false},
		{edited, "issue.body", "", true},
	} {
		t.Run(row.kind.name, func(t *testing.T) {
			t.Parallel()
			text := row.lead + strings.Repeat("<", githubBodyMaxRunes-len(row.lead))
			body := ctxVariant(t, row.kind.body, func(body map[string]any) {
				parent, name, _ := strings.Cut(row.path, ".")
				body[parent].(map[string]any)[name] = text
				if row.old {
					body["changes"].(map[string]any)["body"] = oldText(text)
				}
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
