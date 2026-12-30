//go:build testhooks

package routes_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/apptest/callerfixture"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const (
	callerAnswersBaseCommit = "66864c278c0cd2c45f7ea766f56c32b17fc9751b"
	callerAnswersCommand    = "DISPATCH_TEST_DATABASE_URL=<a database of your own> go test -tags testhooks -count=1 -json " +
		"-run '^TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmit$' ./internal/dispatch/api/tests/routes/ -args -capture-caller-answers"
	callerAnswersPath = "../../testdata/caller_answers_base.json"
)

func parseCallerReply(text string) (callerfixture.CallerReply, error) {
	var reply callerfixture.CallerReply
	if at := strings.LastIndex(text, ", Cache-Control: "); at >= 0 {
		text, reply.CacheControl = text[:at], text[at+len(", Cache-Control: "):]
	}
	text, reply.NamesExpiry = strings.CutSuffix(text, callerfixture.CallerNamesExpiry)
	text, reply.NamesKey = strings.CutSuffix(text, callerfixture.CallerNamesKey)
	if at := strings.LastIndex(text, ", Connection: "); at >= 0 {
		text, reply.Connection = text[:at], text[at+len(", Connection: "):]
	}
	if at := strings.Index(text, ", WWW-Authenticate: "); at >= 0 {
		text, reply.Challenge = text[:at], text[at+len(", WWW-Authenticate: "):]
	}
	status, code, _ := strings.Cut(text, " ")
	number, err := strconv.Atoi(status)
	if err != nil {
		return callerfixture.CallerReply{}, fmt.Errorf("the answer %q opens with no status: %w", text, err)
	}
	reply.Status, reply.Code = number, code
	return reply, nil
}

func callerReplyLeavesItsTarget(reply callerfixture.CallerReply) bool {
	switch reply.Status {
	case http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound:
		return true
	}
	return false
}

type callerAnswer struct {
	Method, Pattern                                 string
	Hooks, IssueCreateScope, Projects, Caller       string
	Status                                          int
	Code, WWWAuthenticate, Connection, CacheControl string
	NamesKey, NamesExpiry                           bool
	NamedCaller                                     string
}

func callerReplyWithCaller(reply callerfixture.CallerReply) string {
	if reply.Caller == "" {
		return reply.String()
	}
	return reply.String() + ", naming " + reply.Caller
}

func (answer callerAnswer) naming(got callerAnswer) callerAnswer {
	answer.NamedCaller = got.NamedCaller
	switch {
	case got.NamedCaller == "" || got.Status == http.StatusSwitchingProtocols || strings.Contains(answer.CacheControl, "no-store"):
	case got.Status >= http.StatusBadRequest && got.Method == http.MethodGet:
		answer.CacheControl = "private, no-store"
	default:
		answer.CacheControl = api.TaggedAnswerCacheControlForTest
	}
	return answer
}

type callerRow struct{ pattern, method, hooks, issueCreateScope, projects, caller string }

func (answer callerAnswer) row() callerRow {
	return callerRow{answer.Pattern, answer.Method, answer.Hooks, answer.IssueCreateScope, answer.Projects, answer.Caller}
}

func (answer callerAnswer) Reply() callerfixture.CallerReply {
	return callerfixture.CallerReply{Status: answer.Status, Code: answer.Code, Challenge: answer.WWWAuthenticate, Connection: answer.Connection,
		CacheControl: answer.CacheControl, NamesKey: answer.NamesKey, NamesExpiry: answer.NamesExpiry, Caller: answer.NamedCaller}
}

func (answer callerAnswer) where() string {
	where := fmt.Sprintf("%s %s as %s, on a server with test hooks %s", answer.Method, answer.Pattern, answer.Caller, answer.Hooks)
	if answer.IssueCreateScope != "" {
		where += " and the issue-create scope " + answer.IssueCreateScope
	}
	if answer.Projects != "" {
		where += ", its projects " + answer.Projects
	}
	return where
}

type callerAnswers struct {
	BaseCommit string               `json:"base_commit"`
	Command    string               `json:"command"`
	Callers    []callerEntry        `json:"callers"`
	Mounts     []callerMountAnswers `json:"mounts"`
}

type callerMountAnswers struct {
	Method           string            `json:"method"`
	Pattern          string            `json:"pattern"`
	Hooks            string            `json:"hooks"`
	IssueCreateScope string            `json:"issue_create_scope,omitempty"`
	Projects         string            `json:"projects,omitempty"`
	Answers          map[string]string `json:"answers"`
}

func (table callerAnswers) Rows(t *testing.T) []callerAnswer {
	t.Helper()
	var rows []callerAnswer
	for _, mount := range table.Mounts {
		for _, caller := range slices.Sorted(maps.Keys(mount.Answers)) {
			reply, err := parseCallerReply(mount.Answers[caller])
			if err != nil {
				t.Fatalf("%s holds %s %s's answer to %s as %v", callerAnswersPath, mount.Method, mount.Pattern, caller, err)
			}
			rows = append(rows, callerAnswer{
				Method: mount.Method, Pattern: mount.Pattern, Hooks: mount.Hooks, IssueCreateScope: mount.IssueCreateScope, Projects: mount.Projects,
				Caller: caller, Status: reply.Status, Code: reply.Code, WWWAuthenticate: reply.Challenge, Connection: reply.Connection,
				CacheControl: reply.CacheControl, NamesKey: reply.NamesKey, NamesExpiry: reply.NamesExpiry,
			})
		}
	}
	return rows
}

type callerEntry struct {
	ID   string `json:"id"`
	What string `json:"what"`
}

func (table callerAnswers) byRow(t *testing.T) map[callerRow]callerAnswer {
	t.Helper()
	want := map[callerRow]callerAnswer{}
	for _, row := range table.Rows(t) {
		if _, twice := want[row.row()]; twice {
			t.Fatalf("%s holds two rows for %+v", callerAnswersPath, row.row())
		}
		want[row.row()] = row
	}
	return want
}

func (table callerAnswers) Write(t *testing.T) {
	t.Helper()
	head, err := exec.CommandContext(t.Context(), "git", "rev-parse", "--verify", "HEAD^{commit}").CombinedOutput()
	if err != nil {
		t.Fatalf("resolve the capture checkout's HEAD: %v: %s", err, head)
	}
	table.BaseCommit = strings.TrimSpace(string(head))
	line := func(value any) []byte {
		var encoded bytes.Buffer
		encoder := json.NewEncoder(&encoded)
		encoder.SetEscapeHTML(false)
		if err := encoder.Encode(value); err != nil {
			t.Fatalf("encode %T for %s: %v", value, callerAnswersPath, err)
		}
		return bytes.TrimSuffix(encoded.Bytes(), []byte("\n"))
	}
	comma := func(at, count int) string {
		if at == count-1 {
			return ""
		}
		return ","
	}
	var file bytes.Buffer
	fmt.Fprintf(&file, "{\n  \"base_commit\": %s,\n  \"command\": %s,\n  \"callers\": [\n", line(table.BaseCommit), line(table.Command))
	for at, entry := range table.Callers {
		fmt.Fprintf(&file, "    %s%s\n", line(entry), comma(at, len(table.Callers)))
	}
	file.WriteString("  ],\n  \"mounts\": [\n")
	for at, mount := range table.Mounts {
		fmt.Fprintf(&file, "%s%s\n", line(mount), comma(at, len(table.Mounts)))
	}
	file.WriteString("  ]\n}\n")
	if err := os.WriteFile(callerAnswersPath, file.Bytes(), 0o644); err != nil {
		t.Fatalf("write %s: %v", callerAnswersPath, err)
	}
}

func callerTableOf(rows []callerAnswer) callerAnswers {
	byMount := map[[5]string]map[string]string{}
	for _, row := range rows {
		name := [5]string{row.Pattern, row.Method, row.Hooks, row.IssueCreateScope, row.Projects}
		if byMount[name] == nil {
			byMount[name] = map[string]string{}
		}
		byMount[name][row.Caller] = row.Reply().String()
	}
	table := callerAnswers{Command: callerAnswersCommand, Callers: callerEntries()}
	for _, name := range slices.SortedFunc(maps.Keys(byMount), func(a, b [5]string) int { return slices.Compare(a[:], b[:]) }) {
		table.Mounts = append(table.Mounts, callerMountAnswers{
			Pattern: name[0], Method: name[1], Hooks: name[2], IssueCreateScope: name[3], Projects: name[4], Answers: byMount[name],
		})
	}
	return table
}

func callerEntries() []callerEntry {
	entries := make([]callerEntry, len(callerfixture.CapturedCallers))
	for at, kind := range callerfixture.CapturedCallers {
		entries[at] = callerEntry{ID: kind.Id, What: kind.What}
	}
	return entries
}

func readCallerAnswers(t *testing.T) callerAnswers {
	t.Helper()
	var table callerAnswers
	readCallerAnswerJSON(t, callerAnswersPath, &table)
	return table
}

func readCallerAnswerJSON(t *testing.T, path string, target any) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read caller answers from %s: %v", path, err)
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		t.Fatalf("decode %s: %v", path, err)
	}
}
