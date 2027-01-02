package commentcmd

import (
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/cmdtest"
)

const (
	followerRows = `[{"session_id":"s-1","how":"explicit","title":"Fix the build"},{"session_id":"s-2","how":"writer","title":""}]`
	subscriberA  = `{"session_id":"s-a","title":"Fix the build","live":true,"state":"live","last_seen":30,"topics":["dispatch.issue.DSP.DSP-1.>"],"removable":true}`
	subscriberB  = `{"session_id":"s-b","title":"","live":false,"last_seen":20,"topics":null,"removable":false,"unsubscribe_requested":true,"via":"dispatch.issue.DSP.>"}`
)

func TestFollowerListOfACommentPrintsTodaysLinesAndKeepsEachRow(t *testing.T) {
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{"list-comment-follower": {{Status: 200, Body: []byte(`{"followers":` + followerRows + `}`)}}}}
	if err := run(t, x, "dispatch follower list", "--comment", threadID); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(x.Names(), []string{"list-comment-follower"}) || x.Calls[0].In.Path["id"] != threadID || len(x.Calls[0].In.Query) != 0 {
		t.Fatalf("calls %+v", x.Calls)
	}
	want := "Thread of comment " + threadID + ": 2 followers\ns-1 explicit Fix the build\ns-2 writer -"
	if got := printed(t, x); got != want {
		t.Fatalf("text\n%q\nwant\n%q", got, want)
	}
	var sent, listed []json.RawMessage
	_ = json.Unmarshal([]byte(followerRows), &sent)
	var body struct {
		Items []json.RawMessage `json:"items"`
	}
	if err := json.Unmarshal(x.Printed[0].Body, &body); err != nil {
		t.Fatalf("body %s: %v", x.Printed[0].Body, err)
	}
	listed = body.Items
	if len(listed) != len(sent) || string(listed[0]) != string(sent[0]) || string(listed[1]) != string(sent[1]) {
		t.Fatalf("rows %s; want each row as Dispatch sent it", x.Printed[0].Body)
	}
}

func TestFollowerListOfACommentCountsOneFollowerAsToday(t *testing.T) {
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{"list-comment-follower": {cmdtest.JSON(map[string]any{"followers": []map[string]any{{"session_id": "s-1", "how": "spec", "title": "Plan"}}})}}}
	if err := run(t, x, "dispatch follower list", "--comment", threadID); err != nil {
		t.Fatal(err)
	}
	if got, want := printed(t, x), "Thread of comment "+threadID+": 1 followers\ns-1 spec Plan"; got != want {
		t.Fatalf("text %q; want %q", got, want)
	}
}

func TestFollowerListOfACommentStartLooksItUpFirst(t *testing.T) {
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{
		"read-comment":          {cmdtest.JSON(map[string]any{"id": threadID, "issue_key": "DSP-1", "body": "q"})},
		"list-comment-follower": {cmdtest.JSON(map[string]any{"followers": []any{}})},
	}}
	if err := run(t, x, "dispatch follower list", "--comment", "01942af2"); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(x.Names(), []string{"read-comment", "list-comment-follower"}) || x.Calls[1].In.Path["id"] != threadID {
		t.Fatalf("calls %+v", x.Calls)
	}
}

func TestFollowerListOfAnIssueReadsOneBoundedPage(t *testing.T) {
	answer := `{"items":[` + subscriberA + `,` + subscriberB + `],"total":3,"limit":2,"offset":0}`
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{"list-issue-subscriber": {{Status: 200, Body: []byte(answer)}}}}
	if err := run(t, x, "dispatch follower list", "--issue", "DSP-1", "--limit", "2"); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(x.Names(), []string{"list-issue-subscriber"}) || x.Calls[0].In.Path["key"] != "DSP-1" || x.Calls[0].In.Query.Encode() != (url.Values{"limit": {"2"}, "offset": {"0"}}).Encode() {
		t.Fatalf("calls %+v", x.Calls)
	}
	want := "DSP-1: 3 subscribers\ns-a live Fix the build\ns-b - - (unsubscribe requested)\n\nNext page: offset 2."
	if got := printed(t, x); got != want {
		t.Fatalf("text\n%q\nwant\n%q", got, want)
	}
	if string(x.Printed[0].Body) != answer {
		t.Fatalf("body %s; want the answer whole", x.Printed[0].Body)
	}
}

func TestFollowerListOfAnIssueAsksForTheServersDefaultPage(t *testing.T) {
	x := &cmdtest.Exec{Env: map[string]string{"LEGION_ISSUE": "DSP-1"}, Replies: map[string][]cmdtest.Reply{"list-issue-subscriber": {cmdtest.JSON(map[string]any{"items": []any{}, "total": 0, "limit": 50, "offset": 0})}}}
	if err := run(t, x, "dispatch follower list"); err != nil {
		t.Fatal(err)
	}
	if x.Calls[0].In.Path["key"] != "DSP-1" || x.Calls[0].In.Query.Encode() != (url.Values{"limit": {"50"}, "offset": {"0"}}).Encode() {
		t.Fatalf("calls %+v", x.Calls)
	}
	if got := printed(t, x); got != "DSP-1: 0 subscribers" {
		t.Fatalf("text %q", got)
	}
}

func TestFollowerListAllReadsEveryPageAndSortsAsToday(t *testing.T) {
	type row struct {
		id   string
		seen int
	}
	var rows []row
	var raw []string
	for i := range 201 {
		r := row{fmt.Sprintf("s-%03d", 200-i), i % 3}
		rows = append(rows, r)
		raw = append(raw, fmt.Sprintf(`{"session_id":%q,"title":"","live":true,"last_seen":%d,"topics":[],"removable":true}`, r.id, r.seen))
	}
	page := func(from, to int) cmdtest.Reply {
		return cmdtest.Reply{Status: 200, Body: []byte(`{"items":[` + strings.Join(raw[from:to], ",") + `],"total":201,"limit":200,"offset":` + fmt.Sprint(from) + `}`)}
	}
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{"list-issue-subscriber": {page(0, 200), page(199, 201)}}}
	if err := run(t, x, "dispatch follower list", "--issue", "DSP-1", "--all"); err != nil {
		t.Fatal(err)
	}
	if len(x.Calls) != 2 || x.Calls[0].In.Query.Get("limit") != "200" || x.Calls[0].In.Query.Get("offset") != "0" || x.Calls[1].In.Query.Get("offset") != "199" {
		t.Fatalf("calls %+v", x.Calls)
	}
	sort.SliceStable(rows, func(i, j int) bool {
		if rows[i].seen != rows[j].seen {
			return rows[i].seen > rows[j].seen
		}
		return rows[i].id < rows[j].id
	})
	lines := []string{"DSP-1: 201 subscribers"}
	for _, r := range rows {
		lines = append(lines, r.id+" - -")
	}
	if got := printed(t, x); got != strings.Join(lines, "\n") {
		t.Fatalf("text starts %q; want %q", got[:min(len(got), 200)], strings.Join(lines[:4], "\n"))
	}
	var body struct {
		Items []json.RawMessage `json:"items"`
		Total int               `json:"total"`
	}
	if err := json.Unmarshal(x.Printed[0].Body, &body); err != nil || len(body.Items) != 201 || body.Total != 201 {
		t.Fatalf("body of %d rows, total %d (%v)", len(body.Items), body.Total, err)
	}
}

func TestFollowerListResolvesAnExternalReferenceAsToday(t *testing.T) {
	const ref = "acme/infra#12"
	for _, tc := range []struct {
		name, keys, code, detail string
	}{
		{"one", `[{"key":"DSP-9"}]`, "", ""},
		{"none", `[]`, "ISSUE_NOT_FOUND", "no Dispatch issue is linked to acme/infra#12"},
		{"several", `[{"key":"DSP-9"},{"key":"DSP-3"}]`, "AMBIGUOUS_ISSUE_REF", `external issue reference "acme/infra#12" is linked to multiple Dispatch issues: DSP-3, DSP-9`},
	} {
		x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{
			"resolve-issue":         {{Status: 200, Body: []byte(`{"items":` + tc.keys + `,"total":1,"limit":50,"offset":0}`)}},
			"list-issue-subscriber": {cmdtest.JSON(map[string]any{"items": []any{}, "total": 0, "limit": 50, "offset": 0})},
		}}
		err := run(t, x, "dispatch follower list", "--issue", ref)
		if x.Calls[0].Name != "resolve-issue" || x.Calls[0].In.Query.Encode() != (url.Values{"ref": {ref}}).Encode() {
			t.Fatalf("%s: calls %+v", tc.name, x.Calls)
		}
		if tc.code == "" {
			if err != nil || x.Calls[1].In.Path["key"] != "DSP-9" {
				t.Errorf("%s: %v, calls %+v", tc.name, err, x.Calls)
			}
			continue
		}
		exit, p := exitOf(t, err)
		if exit != 1 || p.Code != tc.code || p.Detail != tc.detail || len(x.Calls) != 1 {
			t.Errorf("%s: exit %d problem %+v steps %v", tc.name, exit, p, x.Names())
		}
	}
}

func TestFollowerListNeedsNoSession(t *testing.T) {
	x := &cmdtest.Exec{Identity: dispatchcli.Identity{Source: dispatchcli.NoSession}, Replies: map[string][]cmdtest.Reply{"list-issue-subscriber": {cmdtest.JSON(map[string]any{"items": []any{}, "total": 0, "limit": 50, "offset": 0})}}}
	if err := run(t, x, "dispatch follower list", "--issue", "DSP-1"); err != nil {
		t.Fatal(err)
	}
}

func TestFollowerListDryRunPrintsTheGivenFlagsAsToday(t *testing.T) {
	for _, tc := range []struct {
		argv []string
		env  map[string]string
		want string
	}{
		{[]string{"--comment", "0194-2af2"}, nil, "{\n  \"comment\": \"0194-2af2\"\n}"},
		{[]string{"--issue", "DSP-1"}, nil, "{\n  \"issue\": \"DSP-1\"\n}"},
		{nil, map[string]string{"LEGION_ISSUE": "DSP-1"}, "{}"},
	} {
		x := &cmdtest.Exec{Dry: true, Env: tc.env}
		if err := run(t, x, "dispatch follower list", tc.argv...); err != nil {
			t.Fatalf("%v: %v", tc.argv, err)
		}
		if got := printed(t, x); got != tc.want || len(x.Calls) != 0 {
			t.Errorf("%v: %q, steps %v; want %q", tc.argv, got, x.Names(), tc.want)
		}
	}
}

func TestFollowerListRefusesBadInputBeforeAnyRequest(t *testing.T) {
	for _, tc := range []struct {
		argv []string
		env  map[string]string
		want string
	}{
		{[]string{"--comment", threadID, "--issue", "DSP-1"}, nil, "Name exactly one of comment and issue: comment for the sessions that follow a comment thread, issue for the sessions subscribed to an issue."},
		{nil, nil, "issue is required; supply issue or set LEGION_ISSUE"},
		{nil, map[string]string{"LEGION_ISSUE": "bad"}, "LEGION_ISSUE must be a native issue key (e.g. LEGION-3), an external owner/repo#n reference, or a bare positive issue number"},
		{[]string{"--issue", ""}, nil, "--issue is empty, so the call names no issue: a variable that gives it may be empty or unset"},
		{[]string{"--comment", ""}, nil, "--comment is empty, so the call names no comment: a variable that gives it may be empty or unset"},
		{[]string{"--comment", "01942af"}, nil, "comment must be a bare comment id - a whole uuid, or a prefix of at least 8 hex characters - or a dispatch://.../comment/<id> reference"},
		{[]string{"--comment", "dispatch://LEG-1/comment/01942af2#b-abc"}, nil, "comment must be a bare comment id - a whole uuid, or a prefix of at least 8 hex characters - or a dispatch://.../comment/<id> reference"},
		{[]string{"--issue", "not a key"}, nil, ""},
		{[]string{"--issue", "DSP-1", "--all", "--limit", "10"}, nil, ""},
		{[]string{"--issue", "DSP-1", "--all", "--offset", "10"}, nil, ""},
		{[]string{"--comment", threadID, "--limit", "10"}, nil, ""},
		{[]string{"--issue", "DSP-1", "--limit", "0"}, nil, ""},
		{[]string{"--issue", "DSP-1", "--limit", "201"}, nil, ""},
		{[]string{"--issue", "DSP-1", "--offset", "-1"}, nil, ""},
	} {
		x := &cmdtest.Exec{Env: tc.env}
		if got := usage(t, run(t, x, "dispatch follower list", tc.argv...), x); !strings.Contains(got, tc.want) {
			t.Errorf("%v %v: %q; want %q", tc.argv, tc.env, got, tc.want)
		}
	}
}
