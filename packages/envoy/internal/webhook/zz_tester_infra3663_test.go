package webhook

// TESTER (Legion INFRA-3663 independent check; scratch commit, never for delivery). These tests
// print what the listener stores for issue, comment, review comment and sub-issue deliveries, as
// TESTER-CASE lines that ctx-memory's own reader takes (tester-infra3663/ctx_check.sh), and count
// what GitHub's retry of each reads from the stream, as TESTER-RETRY lines.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/bodybudget"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/ghrename"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
)

type testerRow struct {
	name, event, expect string // expect: projection, deleted, marker or observe
	body                []byte
	max                 int64  // the publisher's max payload; 0 keeps the hub's
	rest                []byte // a marker row's delivery whole, whose object GitHub's REST read answers
	refuse              bool   // the hub refuses the first envelope that carries a whole body as too large
}

func testerE2EFixture(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "dispatch", "e2e", "testdata", "github-provider", "events", name))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func testerDecode(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var body map[string]any
	if err := dec.Decode(&body); err != nil {
		t.Fatalf("decode %.200s: %v", raw, err)
	}
	return body
}

func testerVariant(t *testing.T, raw []byte, change func(map[string]any)) []byte {
	t.Helper()
	body := testerDecode(t, raw)
	change(body)
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}

// testerObject is the object at path in body, or nil.
func testerObject(body map[string]any, path ...string) map[string]any {
	var value any = body
	for _, key := range path {
		object, _ := value.(map[string]any)
		value = object[key]
	}
	object, _ := value.(map[string]any)
	return object
}

// testerPick is the value at the dotted path in body, and whether the body holds it.
func testerPick(body map[string]any, path string) (any, bool) {
	var value any = body
	for _, key := range strings.Split(path, ".") {
		object, ok := value.(map[string]any)
		if !ok {
			return nil, false
		}
		if value, ok = object[key]; !ok {
			return nil, false
		}
	}
	return value, true
}

// testerText is the text of a number or id as GitHub sent it, "" where the body lacks it.
func testerText(body map[string]any, path string) string {
	value, ok := testerPick(body, path)
	if !ok || value == nil {
		return ""
	}
	return fmt.Sprint(value)
}

// testerItem is the object of the delivery ctx-memory builds its record from, and the path of
// the number its subject names.
func testerItem(event string, body map[string]any) (object, number string) {
	switch event {
	case "issues":
		return "issue", "issue.number"
	case "issue_comment":
		return "comment", "issue.number"
	case "pull_request_review_comment":
		return "comment", "pull_request.number"
	case "sub_issues":
		if action, _ := body["action"].(string); strings.HasPrefix(action, "parent_issue_") {
			return "sub_issue", "sub_issue.number"
		}
		return "parent_issue", "parent_issue.number"
	}
	return "", ""
}

func testerRows(t *testing.T) []testerRow {
	t.Helper()
	opened := githubFixtureBody(t, "recorded/issues-opened.json")
	comment := githubFixtureBody(t, "recorded/issue_comment-created.json")
	review := githubFixtureBody(t, "recorded/pull_request_review_comment-created.json")
	subAdded := testerE2EFixture(t, "sub_issues.sub_issue_added.mutated.json")
	parentAdded := testerVariant(t, subAdded, func(b map[string]any) {
		b["action"] = "parent_issue_added"
		b["parent_issue_repo"] = b["sub_issue_repo"]
		delete(b, "sub_issue_repo")
	})
	mention := testerVariant(t, comment, func(b map[string]any) { testerObject(b, "comment")["body"] = "@legion please look" })
	pullRequest := map[string]any{
		"url":      "https://example.invalid/repos/scrubbed-login-1/Hello-World/pulls/1",
		"html_url": "https://example.invalid/scrubbed-login-1/Hello-World/pull/1", "diff_url": "https://example.invalid/scrubbed-login-1/Hello-World/pull/1.diff",
		"patch_url": "https://example.invalid/scrubbed-login-1/Hello-World/pull/1.patch", "merged_at": nil,
	}
	long := strings.Repeat("x", 60000)
	app := map[string]any{"id": json.Number("1000099"), "node_id": "SCRUBBED_NODE_ID_99"}
	rows := []testerRow{
		// Bodies GitHub sends (octokit's recorded examples and the e2e's provider testdata).
		{"recorded issues opened", "issues", "projection", opened, 0, nil, false},
		{"recorded issues edited", "issues", "projection", githubFixtureBody(t, "recorded/issues-edited.json"), 0, nil, false},
		{"recorded issue comment created", "issue_comment", "projection", comment, 0, nil, false},
		{"recorded issue comment edited", "issue_comment", "projection", githubFixtureBody(t, "recorded/issue_comment-edited.json"), 0, nil, false},
		{"recorded issue comment deleted", "issue_comment", "deleted", githubFixtureBody(t, "recorded/issue_comment-deleted.json"), 0, nil, false},
		{"recorded review comment created, sent to an App", "pull_request_review_comment", "projection", review, 0, nil, false},
		{"e2e comment naming a session", "issue_comment", "projection", testerE2EFixture(t, "issue_comment.created.session-id.mutated.json"), 0, nil, false},
		{"e2e comment naming a session after <", "issue_comment", "projection", testerE2EFixture(t, "issue_comment.created.session-after-lt.mutated.json"), 0, nil, false},
		{"e2e comment naming a session past rune 2048", "issue_comment", "projection", testerE2EFixture(t, "issue_comment.created.session-past-cut.mutated.json"), 0, nil, false},
		{"e2e comment of astral characters", "issue_comment", "projection", testerE2EFixture(t, "issue_comment.created.emoji.mutated.json"), 0, nil, false},
		{"e2e sub-issue added", "sub_issues", "projection", subAdded, 0, nil, false},
		{"e2e parent added", "sub_issues", "projection", parentAdded, 0, nil, false},
		{"comment that mentions the trigger", "issue_comment", "projection", mention, 0, nil, false},
		// Bodies as GitHub sends them in other cases: whole.
		{"issue with a null author", "issues", "projection", testerVariant(t, opened, func(b map[string]any) { testerObject(b, "issue")["user"] = nil }), 0, nil, false},
		{"issue with no assignee", "issues", "projection", testerVariant(t, opened, func(b map[string]any) { testerObject(b, "issue")["assignees"] = []any{} }), 0, nil, false},
		{"issue with a null body", "issues", "projection", testerVariant(t, opened, func(b map[string]any) { testerObject(b, "issue")["body"] = nil }), 0, nil, false},
		{"issue sent to an App", "issues", "projection", testerVariant(t, opened, func(b map[string]any) {
			b["installation"] = map[string]any{"id": json.Number("1000099"), "node_id": "SCRUBBED_NODE_ID_99"}
		}), 0, nil, false},
		{"issue closed", "issues", "projection", testerVariant(t, opened, func(b map[string]any) {
			issue := testerObject(b, "issue")
			b["action"], issue["state"], issue["closed_at"] = "closed", "closed", issue["updated_at"]
		}), 0, nil, false},
		{"issue that is a pull request", "issues", "projection", testerVariant(t, opened, func(b map[string]any) { testerObject(b, "issue")["pull_request"] = pullRequest }), 0, nil, false},
		{"comment on a pull request", "issue_comment", "projection", testerVariant(t, comment, func(b map[string]any) { testerObject(b, "issue")["pull_request"] = pullRequest }), 0, nil, false},
		{"comment with a null author", "issue_comment", "projection", testerVariant(t, comment, func(b map[string]any) { testerObject(b, "comment")["user"] = nil }), 0, nil, false},
		{"review comment with a null author", "pull_request_review_comment", "projection", testerVariant(t, review, func(b map[string]any) { testerObject(b, "comment")["user"] = nil }), 0, nil, false},
		{"sub-issue added, its parent with no assignee and a null author", "sub_issues", "projection", testerVariant(t, subAdded, func(b map[string]any) {
			parent := testerObject(b, "parent_issue")
			parent["assignees"], parent["user"] = []any{}, nil
		}), 0, nil, false},
		{"issue deleted", "issues", "deleted", testerVariant(t, opened, func(b map[string]any) { b["action"] = "deleted" }), 0, nil, false},
		// Bodies ctx cannot read: the marker, which names the object ctx then reads.
		{"issue without assignees", "issues", "marker", testerVariant(t, opened, func(b map[string]any) { delete(testerObject(b, "issue"), "assignees") }), 0, nil, false},
		{"comment without html_url", "issue_comment", "marker", testerVariant(t, comment, func(b map[string]any) { delete(testerObject(b, "comment"), "html_url") }), 0, nil, false},
		{"comment whose author has no type", "issue_comment", "marker", testerVariant(t, comment, func(b map[string]any) { delete(testerObject(b, "comment", "user"), "type") }), 0, nil, false},
		{"comment whose id is a string", "issue_comment", "marker", testerVariant(t, comment, func(b map[string]any) {
			object := testerObject(b, "comment")
			object["id"] = fmt.Sprint(object["id"])
		}), 0, nil, false},
		{"review comment whose number is a string", "pull_request_review_comment", "marker", testerVariant(t, review, func(b map[string]any) {
			object := testerObject(b, "pull_request")
			object["number"] = fmt.Sprint(object["number"])
		}), 0, nil, false},
		{"sub-issue added, its parent without updated_at", "sub_issues", "marker", testerVariant(t, subAdded, func(b map[string]any) { delete(testerObject(b, "parent_issue"), "updated_at") }), 0, nil, false},
		{"parent added, the sub-issue's author with no type", "sub_issues", "marker", testerVariant(t, parentAdded, func(b map[string]any) { delete(testerObject(b, "sub_issue", "user"), "type") }), 0, nil, false},
		{"mention without the comment's created_at", "issue_comment", "marker", testerVariant(t, mention, func(b map[string]any) { delete(testerObject(b, "comment"), "created_at") }), 0, nil, false},
		// Past the hub's max payload less 8 KiB: the marker.
		{"comment of 60,000 characters on a 32 KiB hub", "issue_comment", "marker", testerVariant(t, comment, func(b map[string]any) { testerObject(b, "comment")["body"] = long }), 32 << 10, nil, false},
		{"issue of 60,000 characters on a 32 KiB hub", "issues", "marker", testerVariant(t, opened, func(b map[string]any) { testerObject(b, "issue")["body"] = long }), 32 << 10, nil, false},
		{"mention of 60,000 characters on a 32 KiB hub", "issue_comment", "marker", testerVariant(t, comment, func(b map[string]any) { testerObject(b, "comment")["body"] = "@legion " + long }), 32 << 10, nil, false},
		{"sub-issue added, its parent of 60,000 characters on a 32 KiB hub", "sub_issues", "marker", testerVariant(t, subAdded, func(b map[string]any) { testerObject(b, "parent_issue")["body"] = long }), 32 << 10, nil, false},
		// Bodies GitHub does not send: the TESTER-CTX line records what ctx does with them.
		{"comment without issue.number", "issue_comment", "observe", testerVariant(t, comment, func(b map[string]any) { delete(testerObject(b, "issue"), "number") }), 0, nil, false},
		{"comment without comment.id", "issue_comment", "observe", testerVariant(t, comment, func(b map[string]any) { delete(testerObject(b, "comment"), "id") }), 0, nil, false},
		{"comment on issue number 1.5", "issue_comment", "observe", testerVariant(t, comment, func(b map[string]any) { testerObject(b, "issue")["number"] = json.Number("1.5") }), 0, nil, false},
		{"hand-made fixture issue-comment-created", "issue_comment", "observe", githubFixtureBody(t, "issue-comment-created.json"), 0, nil, false},
		{"hand-made fixture pull-request-review-comment-created", "pull_request_review_comment", "observe", githubFixtureBody(t, "pull-request-review-comment-created.json"), 0, nil, false},
		{"hand-made fixture sub-issues-added", "sub_issues", "observe", githubFixtureBody(t, "sub-issues-added.json"), 0, nil, false},
		// Round 3 rows (fresh reader's gaps): other actions, an installation on each kind, mentions on
		// a pull request, a refusal as too large, and forged values GitHub does not send.
		{"comment sent to an App", "issue_comment", "projection", testerVariant(t, comment, func(b map[string]any) { b["installation"] = app }), 0, nil, false},
		{"sub-issue added, sent to an App", "sub_issues", "projection", testerVariant(t, subAdded, func(b map[string]any) { b["installation"] = app }), 0, nil, false},
		{"parent added, sent to an App", "sub_issues", "projection", testerVariant(t, parentAdded, func(b map[string]any) { b["installation"] = app }), 0, nil, false},
		{"sub-issue removed", "sub_issues", "projection", testerVariant(t, subAdded, func(b map[string]any) { b["action"] = "sub_issue_removed" }), 0, nil, false},
		{"parent removed", "sub_issues", "projection", testerVariant(t, parentAdded, func(b map[string]any) { b["action"] = "parent_issue_removed" }), 0, nil, false},
		{"sub-issue added, its parent carrying pull_request", "sub_issues", "projection", testerVariant(t, subAdded, func(b map[string]any) { testerObject(b, "parent_issue")["pull_request"] = pullRequest }), 0, nil, false},
		{"review comment that mentions the trigger", "pull_request_review_comment", "projection", testerVariant(t, review, func(b map[string]any) { testerObject(b, "comment")["body"] = "@legion please look" }), 0, nil, false},
		{"review comment edited", "pull_request_review_comment", "projection", testerVariant(t, review, func(b map[string]any) { b["action"] = "edited" }), 0, nil, false},
		{"review comment deleted", "pull_request_review_comment", "deleted", testerVariant(t, review, func(b map[string]any) { b["action"] = "deleted" }), 0, nil, false},
		{"comment on a pull request that mentions the trigger", "issue_comment", "projection", testerVariant(t, mention, func(b map[string]any) { testerObject(b, "issue")["pull_request"] = pullRequest }), 0, nil, false},
		{"comment refused once as too large", "issue_comment", "marker", comment, 0, comment, true},
		{"mention refused once as too large", "issue_comment", "marker", mention, 0, mention, true},
		{"issue of number 2^64", "issues", "observe", testerVariant(t, opened, func(b map[string]any) { testerObject(b, "issue")["number"] = json.Number("18446744073709551616") }), 0, nil, false},
		{"issue whose updated_at is no time", "issues", "observe", testerVariant(t, opened, func(b map[string]any) { testerObject(b, "issue")["updated_at"] = "invalid" }), 0, nil, false},
		{"comment whose created_at is no time", "issue_comment", "observe", testerVariant(t, comment, func(b map[string]any) { testerObject(b, "comment")["created_at"] = "invalid" }), 0, nil, false},
	}
	// A marker row's whole delivery, whose object GitHub's REST read answers.
	for i, row := range rows {
		if row.expect != "marker" || row.rest != nil {
			continue
		}
		switch {
		case strings.HasPrefix(row.name, "mention"):
			rows[i].rest = mention
		case strings.HasPrefix(row.name, "issue"):
			rows[i].rest = opened
		case strings.HasPrefix(row.name, "comment"):
			rows[i].rest = comment
		case strings.HasPrefix(row.name, "review comment"):
			rows[i].rest = review
		case strings.HasPrefix(row.name, "sub-issue added"):
			rows[i].rest = subAdded
		case strings.HasPrefix(row.name, "parent added"):
			rows[i].rest = parentAdded
		}
	}
	return rows
}

// testerRefusingFirstWhole is the hub that refuses the first envelope carrying a whole body as too
// large (bus.ErrTooLarge), as a hub whose limit fell answers, and stores the rest.
type testerRefusingFirstWhole struct {
	Publisher
	refused bool
}

func (p *testerRefusingFirstWhole) PublishEachWithin(ctx context.Context, item contracts.Envelope, published func(topic string, duplicate, resent bool)) error {
	if !p.refused && item.GithubBody != "" {
		p.refused = true
		return bus.ErrTooLarge
	}
	return p.Publisher.PublishEachWithin(ctx, item, published)
}

func testerLastSeq(t *testing.T, rig *ciLaneRig) uint64 {
	t.Helper()
	info, err := rig.js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("read the stream: %v", err)
	}
	return info.State.LastSeq
}

// Every envelope the listener stores for a delivery of the four kinds, read back from the stream,
// printed for ctx-memory's reader and checked here against the delivery GitHub sent.
func TestTesterEnvelopesOfTheFourKinds(t *testing.T) {
	rig := newCILaneRig(t, nil)
	budget := bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil)
	production := ghrename.Publishing(rig.client, ghrename.Renames{}, logging.New("test"))
	rows := testerRows(t)
	for i, row := range rows {
		var publisher Publisher = production
		if row.max > 0 {
			publisher = loweredPayload{Publisher: production, max: row.max}
		}
		if row.refuse {
			publisher = &testerRefusingFirstWhole{Publisher: publisher}
		}
		handler := GitHubHandler("s", "@legion", "", publisher, &mockRecorder{}, budget, WithBodies(true))
		before := testerLastSeq(t, rig)
		delivery := uuid.NewString()
		rec := serveSigned(handler, row.event, delivery, row.body, "", "")
		after := testerLastSeq(t, rig)
		var stored []map[string]string
		var items []contracts.Envelope
		for seq := before + 1; seq <= after; seq++ {
			msg, err := rig.js.GetMsg(bus.Stream, seq, testnats.MaxWait(t))
			if err != nil {
				t.Fatalf("%s: read message %d: %v", row.name, seq, err)
			}
			stored = append(stored, map[string]string{"subject": msg.Subject, "data": string(msg.Data)})
			var item contracts.Envelope
			if err := json.Unmarshal(msg.Data, &item); err != nil {
				t.Fatalf("%s: decode message %d: %v", row.name, seq, err)
			}
			item.Topic = msg.Subject
			items = append(items, item)
		}
		line, err := json.Marshal(map[string]any{"label": row.name, "event": row.event, "expect": row.expect, "mode": "listener", "http": rec.Code,
			"raw": json.RawMessage(row.body), "rest": json.RawMessage(testerOr(row.rest, row.body)), "stored": stored})
		if err != nil {
			t.Fatal(err)
		}
		fmt.Printf("TESTER-CASE %02d %s\n", i, line)
		var states []string
		for _, item := range items {
			state := "none"
			switch {
			case item.GithubBodyOmitted != nil:
				state = fmt.Sprintf("marker(number=%q object=%q bytes=%d reason=%q)", item.GithubBodyOmitted.Number, item.GithubBodyOmitted.ObjectID,
					item.GithubBodyOmitted.BodyBytes, item.GithubBodyOmitted.BodyOmitted)
			case item.GithubBody != "":
				state = fmt.Sprintf("whole(%d bytes)", len(item.GithubBody))
			}
			states = append(states, item.Topic+"="+state)
		}
		fmt.Printf("TESTER-ROW %02d %s | %s | http=%d | %s\n", i, row.name, row.expect, rec.Code, strings.Join(states, " ; "))
		if rec.Code != http.StatusOK {
			t.Errorf("%s: HTTP %d %q, want 200", row.name, rec.Code, rec.Body.String())
		}
		if len(items) == 0 {
			t.Errorf("%s: the stream holds no envelope of the delivery", row.name)
			continue
		}
		testerCheck(t, row, items, delivery)
	}
	fmt.Printf("TESTER-CASES %d\n", len(rows))
}

// testerCheck checks each envelope of one delivery against the body GitHub sent.
func testerOr(a, b []byte) []byte {
	if a != nil {
		return a
	}
	return b
}

func testerCheck(t *testing.T, row testerRow, items []contracts.Envelope, delivery string) {
	t.Helper()
	raw := testerDecode(t, row.body)
	object, numberPath := testerItem(row.event, raw)
	number := testerText(raw, numberPath)
	id := testerText(raw, object+".id")
	parent, _, _ := strings.Cut(numberPath, ".")
	// The fields ctx-memory reads (the context file's list): repository.full_name and an issue's id
	// are not on it, ctx takes the payload's repository and the subject's number.
	paths := []string{"action", "repository.id", "repository.full_name", "installation.id", numberPath}
	for _, field := range []string{"body", "html_url", "updated_at", "user", "user.login", "user.id", "user.type"} {
		paths = append(paths, object+"."+field)
	}
	if object == "comment" {
		paths = append(paths, "comment.id", "comment.created_at")
	} else {
		paths = append(paths, object+".number", object+".title", object+".state")
	}
	for _, item := range items {
		if strings.HasSuffix(item.Topic, "."+contracts.GithubBodyKind) {
			t.Errorf("%s: an envelope on the body subject %s", row.name, item.Topic)
		}
		switch row.expect {
		case "projection", "deleted":
			if item.GithubEvent != row.event || item.GithubBody == "" || item.GithubBodyOmitted != nil {
				t.Errorf("%s: %s carries event %q, %d bytes of body and marker %+v, want the whole body", row.name, item.Topic, item.GithubEvent, len(item.GithubBody), item.GithubBodyOmitted)
				continue
			}
			if item.GithubBody != items[0].GithubBody {
				t.Errorf("%s: %s carries another body than %s", row.name, item.Topic, items[0].Topic)
			}
			got := testerDecode(t, []byte(item.GithubBody))
			for _, path := range paths {
				sent, inRaw := testerPick(raw, path)
				kept, inBody := testerPick(got, path)
				if path == object+".user" && sent != nil {
					continue // an author GitHub sent is kept to its login, id and type
				}
				if inRaw != inBody || !reflect.DeepEqual(sent, kept) {
					t.Errorf("%s: %s carries %s = %v (%t), want %v (%t) as GitHub sent it", row.name, item.Topic, path, kept, inBody, sent, inRaw)
				}
			}
			if object != "comment" {
				_, sentPR := testerPick(raw, object+".pull_request")
				_, keptPR := testerPick(got, object+".pull_request")
				if sentPR != keptPR {
					t.Errorf("%s: %s carries %s.pull_request %t, want %t as GitHub sent it", row.name, item.Topic, object, keptPR, sentPR)
				}
				_, sentList := testerPick(raw, object+".assignees")
				_, keptList := testerPick(got, object+".assignees")
				if sentList != keptList {
					t.Errorf("%s: %s carries %s.assignees %t, want %t as GitHub sent it", row.name, item.Topic, object, keptList, sentList)
				}
			}
			var sentLogins, keptLogins []any
			if list, ok := testerPick(raw, object+".assignees"); ok {
				for _, a := range list.([]any) {
					sentLogins = append(sentLogins, a.(map[string]any)["login"])
				}
			}
			if list, ok := testerPick(got, object+".assignees"); ok {
				for _, a := range list.([]any) {
					keptLogins = append(keptLogins, a.(map[string]any)["login"])
				}
			}
			if object != "comment" && !reflect.DeepEqual(sentLogins, keptLogins) {
				t.Errorf("%s: %s carries assignees %v, want %v", row.name, item.Topic, keptLogins, sentLogins)
			}
			for _, absent := range []string{"sender", "changes"} {
				if _, ok := got[absent]; ok {
					t.Errorf("%s: %s carries the delivery's %s", row.name, item.Topic, absent)
				}
			}
			if row.event == "sub_issues" {
				other := map[string]string{"parent_issue": "sub_issue", "sub_issue": "parent_issue"}[object]
				if _, ok := got[other]; ok {
					t.Errorf("%s: %s carries the other issue, %s", row.name, item.Topic, other)
				}
			} else if object == "comment" {
				if _, ok := testerPick(got, parent+".title"); ok {
					t.Errorf("%s: %s carries the %s's title", row.name, item.Topic, parent)
				}
			}
		case "marker":
			marker := item.GithubBodyOmitted
			if item.GithubBody != "" || marker == nil || item.GithubEvent != row.event {
				t.Errorf("%s: %s carries event %q, %d bytes of body and marker %+v, want the marker", row.name, item.Topic, item.GithubEvent, len(item.GithubBody), marker)
				continue
			}
			repository := testerText(raw, "repository.full_name")
			action := testerText(raw, "action")
			if marker.Action != action || marker.Delivery != delivery || marker.BodyOmitted == "" {
				t.Errorf("%s: %s carries the marker's action %q, delivery %q and reason %q, want action %q and delivery %q", row.name, item.Topic, marker.Action, marker.Delivery, marker.BodyOmitted, action, delivery)
			}
			if marker.Event != row.event || marker.Number != number || marker.ObjectID != id || marker.BodyBytes != int64(len(row.body)) || marker.Repository != repository {
				t.Errorf("%s: %s carries the marker %+v, want event %s, number %q, object %q, %d bytes, repository %s", row.name, item.Topic, *marker, row.event, number, id, len(row.body), repository)
			}
		}
	}
}

// GitHub's retry of a delivery of the four kinds, with bodies off and on, reads nothing the stream
// holds, and the TESTER-RETRY lines give the messages its connection sent and received, to compare
// with the same test at main. Control: a pull request with bodies on owes its body copy, whose
// retry reads the stream once.
func TestTesterARetryOfTheFourKindsReadsNothingTheStreamHolds(t *testing.T) {
	rig := newCILaneRig(t, nil)
	budget := bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil)
	refusing := &refusingStoredRead{Client: rig.client}
	conn := rig.client.ConnectedConn()
	if conn == nil {
		t.Fatal("the rig's bus has no connection")
	}
	production := func() *ghrename.Publisher {
		return ghrename.Publishing(rig.client, ghrename.Renames{}, logging.New("test"))
	}
	retrying := func() *ghrename.Publisher {
		return ghrename.Publishing(refusing, ghrename.Renames{}, logging.New("test"))
	}
	wrap := func(p *ghrename.Publisher, max int64) Publisher {
		if max > 0 {
			return loweredPayload{Publisher: p, max: max}
		}
		return p
	}
	opened := githubFixtureBody(t, "recorded/issues-opened.json")
	comment := githubFixtureBody(t, "recorded/issue_comment-created.json")
	subAdded := testerE2EFixture(t, "sub_issues.sub_issue_added.mutated.json")
	long := strings.Repeat("x", 60000)
	rows := []struct {
		name, event string
		body        []byte
		max         int64
	}{
		{"issue opened", "issues", opened, 0},
		{"issue comment", "issue_comment", comment, 0},
		{"comment that mentions the trigger", "issue_comment", testerVariant(t, comment, func(b map[string]any) { testerObject(b, "comment")["body"] = "@legion please look" }), 0},
		{"review comment", "pull_request_review_comment", githubFixtureBody(t, "recorded/pull_request_review_comment-created.json"), 0},
		{"sub-issue added", "sub_issues", subAdded, 0},
		{"parent added", "sub_issues", testerVariant(t, subAdded, func(b map[string]any) {
			b["action"], b["parent_issue_repo"] = "parent_issue_added", b["sub_issue_repo"]
			delete(b, "sub_issue_repo")
		}), 0},
		{"comment deleted", "issue_comment", githubFixtureBody(t, "recorded/issue_comment-deleted.json"), 0},
		{"comment without html_url", "issue_comment", testerVariant(t, comment, func(b map[string]any) { delete(testerObject(b, "comment"), "html_url") }), 0},
		{"issue without assignees", "issues", testerVariant(t, opened, func(b map[string]any) { delete(testerObject(b, "issue"), "assignees") }), 0},
		{"comment of 60,000 characters on a 32 KiB hub", "issue_comment", testerVariant(t, comment, func(b map[string]any) { testerObject(b, "comment")["body"] = long }), 32 << 10},
		{"mention of 60,000 characters on a 32 KiB hub", "issue_comment", testerVariant(t, comment, func(b map[string]any) { testerObject(b, "comment")["body"] = "@legion " + long }), 32 << 10},
	}
	retry := func(name, event string, body []byte, max int64, bodies bool) (int, int) {
		delivery := uuid.NewString()
		first := GitHubHandler("s", "@legion", "", wrap(production(), max), &mockRecorder{}, budget, WithBodies(bodies))
		if rec := serveSigned(first, event, delivery, body, "", ""); rec.Code != http.StatusOK {
			t.Fatalf("%s, bodies %v: the first attempt: HTTP %d %q, want 200", name, bodies, rec.Code, rec.Body.String())
		}
		reads, before := refusing.reads, conn.Stats()
		second := GitHubHandler("s", "@legion", "", wrap(retrying(), max), &mockRecorder{}, budget, WithBodies(bodies))
		rec := serveSigned(second, event, delivery, body, "", "")
		after := conn.Stats()
		n := refusing.reads - reads
		fmt.Printf("TESTER-RETRY %s | bodies=%v | http=%d | stream_reads=%d | out_msgs=%d | in_msgs=%d\n", name, bodies, rec.Code, n,
			after.OutMsgs-before.OutMsgs, after.InMsgs-before.InMsgs)
		return rec.Code, n
	}
	for _, bodies := range []bool{false, true} {
		for _, row := range rows {
			if code, n := retry(row.name, row.event, row.body, row.max, bodies); code != http.StatusOK || n != 0 {
				t.Errorf("%s, bodies %v: GitHub's retry answered HTTP %d after %d reads of the stream, want 200 after none", row.name, bodies, code, n)
			}
		}
	}
	pullRequest := githubFixtureBody(t, "recorded/pull_request-opened.json")
	// Observation only: a pull request whose first attempt stored its body copy.
	retry("observe: a pull request", "pull_request", pullRequest, 0, true)
	// Control, as main's own test: a pull request whose body copy failed owes the read on its retry.
	delivery := uuid.NewString()
	first := GitHubHandler("s", "@legion", "", &refusingBodyCopy{Publisher: production()}, &mockRecorder{}, budget, WithBodies(true))
	if rec := serveSigned(first, "pull_request", delivery, pullRequest, "", ""); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("control: the attempt whose body copy is refused: HTTP %d %q, want 503", rec.Code, rec.Body.String())
	}
	reads, before := refusing.reads, conn.Stats()
	second := GitHubHandler("s", "@legion", "", retrying(), &mockRecorder{}, budget, WithBodies(true))
	rec := serveSigned(second, "pull_request", delivery, pullRequest, "", "")
	after := conn.Stats()
	fmt.Printf("TESTER-RETRY control: a pull request whose body copy failed | bodies=true | http=%d | stream_reads=%d | out_msgs=%d | in_msgs=%d\n", rec.Code,
		refusing.reads-reads, after.OutMsgs-before.OutMsgs, after.InMsgs-before.InMsgs)
	if rec.Code != http.StatusServiceUnavailable || refusing.reads-reads != 1 {
		t.Errorf("control: the retry that owes the body copy: HTTP %d after %d reads, want 503 after 1", rec.Code, refusing.reads-reads)
	}
}

// The hub's size limit at its edge, for one envelope of each kind: an envelope of exactly the hub's
// max payload less the documented 8 KiB goes whole, and one byte past it goes as the marker. The
// envelope's size is measured on a first delivery to a publisher that knows no max payload.
func TestTesterTheSizeEdge(t *testing.T) {
	rig := newCILaneRig(t, nil)
	budget := bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil)
	production := ghrename.Publishing(rig.client, ghrename.Renames{}, logging.New("test"))
	for _, row := range []struct{ name, event, file string }{
		{"issue opened", "issues", "recorded/issues-opened.json"},
		{"issue comment", "issue_comment", "recorded/issue_comment-created.json"},
		{"review comment", "pull_request_review_comment", "recorded/pull_request_review_comment-created.json"},
	} {
		body := githubFixtureBody(t, row.file)
		measure := &mockPublisher{}
		rec := serveSigned(GitHubHandler("s", "@legion", "", measure, &mockRecorder{}, budget, WithBodies(true)), row.event, uuid.NewString(), body, "", "")
		if rec.Code != http.StatusOK || len(measure.published) != 1 || measure.published[0].GithubBody == "" {
			t.Fatalf("%s: measuring: HTTP %d, %d envelopes", row.name, rec.Code, len(measure.published))
		}
		encoded, err := json.Marshal(measure.published[0])
		if err != nil {
			t.Fatal(err)
		}
		size := int64(len(encoded))
		for _, edge := range []struct {
			max   int64
			whole bool
		}{{size + 8192, true}, {size + 8191, false}} {
			before := testerLastSeq(t, rig)
			rec := serveSigned(GitHubHandler("s", "@legion", "", loweredPayload{Publisher: production, max: edge.max}, &mockRecorder{}, budget, WithBodies(true)),
				row.event, uuid.NewString(), body, "", "")
			after := testerLastSeq(t, rig)
			if rec.Code != http.StatusOK || after != before+1 {
				t.Errorf("%s at max %d: HTTP %d and %d stored envelopes, want 200 and 1", row.name, edge.max, rec.Code, after-before)
				continue
			}
			msg, err := rig.js.GetMsg(bus.Stream, after, testnats.MaxWait(t))
			if err != nil {
				t.Fatal(err)
			}
			var item contracts.Envelope
			if err := json.Unmarshal(msg.Data, &item); err != nil {
				t.Fatal(err)
			}
			whole := item.GithubBody != "" && item.GithubBodyOmitted == nil
			fmt.Printf("TESTER-EDGE %s | envelope=%d max=%d | stored=%d bytes | whole=%v marker=%v\n", row.name, size, edge.max, len(msg.Data), whole, item.GithubBodyOmitted != nil)
			if whole != edge.whole || (!edge.whole && item.GithubBodyOmitted == nil) {
				t.Errorf("%s: an envelope of %d bytes on a hub of %d bytes went whole %v, want whole %v", row.name, size, edge.max, whole, edge.whole)
			}
		}
	}
}
