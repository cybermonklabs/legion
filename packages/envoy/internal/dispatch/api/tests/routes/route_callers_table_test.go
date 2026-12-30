//go:build testhooks

package routes_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/callerheadertest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

const (
	callerAnswersBaseCommit = "1a701dfbe2c74cef3108465d2bb2387057d38d89"
	callerAnswersCommand    = "DISPATCH_TEST_DATABASE_URL=<a database of your own> go test -tags testhooks -count=1 -json " +
		"-run '^TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmit$' ./internal/dispatch/api/ -args -capture-caller-answers"
	callerAnswersPath = "../../testdata/caller_answers_base.json"
)

type callerReply struct {
	status                                    int
	code, challenge, connection, cacheControl string
	namesKey, namesExpiry                     bool
	caller                                    string
}

func callerReplyOf(t *testing.T, sent string, status int, header http.Header, body io.Reader, key string) callerReply {
	t.Helper()
	keys := header.Values(contracts.IdempotencyKeyHeader)
	named := key != "" && len(keys) == 1 && keys[0] == key
	if len(keys) > 0 && !named {
		t.Errorf("%s answered %d with the Idempotency-Key values %q to a request that sent %q: an answer names the request's own key back, once, or carries none",
			sent, status, keys, key)
	}
	callers := header.Values(callerheadertest.Header)
	if len(callers) > 1 {
		t.Errorf("%s answered %d with the %s values %q: an answer names one caller, or none", sent, status, callerheadertest.Header, callers)
	}
	reply := callerReply{status: status, challenge: header.Get("WWW-Authenticate"), connection: header.Get("Connection"),
		cacheControl: header.Get("Cache-Control"), namesKey: named, namesExpiry: header.Get(core.TokenExpiresHeaderForTest) != "",
		caller: header.Get(callerheadertest.Header)}
	if status < http.StatusBadRequest {
		return reply
	}
	decoder := json.NewDecoder(body)
	if open, err := decoder.Token(); err != nil || open != json.Delim('{') {
		return reply
	}
	for decoder.More() {
		name, err := decoder.Token()
		if err != nil {
			return reply
		}
		if name == "code" {
			if code, err := decoder.Token(); err == nil {
				reply.code, _ = code.(string)
			}
			return reply
		}
		var skipped json.RawMessage
		if err := decoder.Decode(&skipped); err != nil {
			return reply
		}
	}
	return reply
}

// String is the reply as the table writes it: its status, then its code where it carries one, then
// each header the table holds that it carries, ", WWW-Authenticate: " and ", Connection: " before
// each, then callerNamesKey where it names the request's key back, callerNamesExpiry where it
// names a personal token's expiry, then ", Cache-Control: " and that header (parseCallerReply
// reads it back).
func (reply callerReply) String() string {
	text := strconv.Itoa(reply.status)
	if reply.code != "" {
		text += " " + reply.code
	}
	if reply.challenge != "" {
		text += ", WWW-Authenticate: " + reply.challenge
	}
	if reply.connection != "" {
		text += ", Connection: " + reply.connection
	}
	if reply.namesKey {
		text += callerNamesKey
	}
	if reply.namesExpiry {
		text += callerNamesExpiry
	}
	if reply.cacheControl != "" {
		text += ", Cache-Control: " + reply.cacheControl
	}
	return text
}

const callerNamesKey = ", Idempotency-Key: named back"

const callerNamesExpiry = ", " + core.TokenExpiresHeaderForTest + ": named"

func parseCallerReply(text string) (callerReply, error) {
	var reply callerReply
	if at := strings.LastIndex(text, ", Cache-Control: "); at >= 0 {
		text, reply.cacheControl = text[:at], text[at+len(", Cache-Control: "):]
	}
	text, reply.namesExpiry = strings.CutSuffix(text, callerNamesExpiry)
	text, reply.namesKey = strings.CutSuffix(text, callerNamesKey)
	if at := strings.LastIndex(text, ", Connection: "); at >= 0 {
		text, reply.connection = text[:at], text[at+len(", Connection: "):]
	}
	if at := strings.Index(text, ", WWW-Authenticate: "); at >= 0 {
		text, reply.challenge = text[:at], text[at+len(", WWW-Authenticate: "):]
	}
	status, code, _ := strings.Cut(text, " ")
	number, err := strconv.Atoi(status)
	if err != nil {
		return callerReply{}, fmt.Errorf("the answer %q opens with no status: %w", text, err)
	}
	reply.status, reply.code = number, code
	return reply, nil
}

func (reply callerReply) leavesItsTarget() bool {
	switch reply.status {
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

func (reply callerReply) withCaller() string {
	if reply.caller == "" {
		return reply.String()
	}
	return reply.String() + ", naming " + reply.caller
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

func (answer callerAnswer) Reply() callerReply {
	return callerReply{status: answer.Status, code: answer.Code, challenge: answer.WWWAuthenticate, connection: answer.Connection,
		cacheControl: answer.CacheControl, namesKey: answer.NamesKey, namesExpiry: answer.NamesExpiry, caller: answer.NamedCaller}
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
				Caller: caller, Status: reply.status, Code: reply.code, WWWAuthenticate: reply.challenge, Connection: reply.connection,
				CacheControl: reply.cacheControl, NamesKey: reply.namesKey, NamesExpiry: reply.namesExpiry,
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
	entries := make([]callerEntry, len(capturedCallers))
	for at, kind := range capturedCallers {
		entries[at] = callerEntry{ID: kind.id, What: kind.what}
	}
	return entries
}

const callerAnswersNewRoutesPath = "../../testdata/caller_answers_new_routes.json"
const callerAnswersCodegraphPath = "../../testdata/caller_answers_codegraph.json"
const callerAnswersCodegraphCommit = "1af16d14cdc5b68cb3ef9b2987c1a61331bd4f63"

func readCallerAnswers(t *testing.T) callerAnswers {
	t.Helper()
	var table callerAnswers
	readCallerAnswerJSON(t, callerAnswersPath, &table)
	// The base capture predates these six operations. The separate answers hold their
	// full wire contract from the c8cfea40 run, including refusals and both project settings.
	// Evidence: dispatch://INFRA-3570/artifact/c8cfea40-dispatch-api-baseline-tar-zst@v1.
	var newRoutes []struct {
		Method, Pattern string
		Private, Public map[string]string
	}
	readCallerAnswerJSON(t, callerAnswersNewRoutesPath, &newRoutes)
	if len(newRoutes) == 0 {
		t.Fatalf("%s holds no mounts", callerAnswersNewRoutesPath)
	}
	for _, route := range newRoutes {
		private := callerAnswersByCaller(t, route.Pattern, route.Private)
		public := maps.Clone(private)
		for caller, reply := range callerAnswersByCaller(t, route.Pattern, route.Public) {
			if _, ok := private[caller]; !ok {
				t.Fatalf("%s: %s has a public override for %s without a private answer", callerAnswersNewRoutesPath, route.Pattern, caller)
			}
			public[caller] = reply
		}
		table.Mounts = append(table.Mounts,
			callerMountAnswers{Method: route.Method, Pattern: route.Pattern, Hooks: callerSetting(false), Answers: private},
			callerMountAnswers{Method: route.Method, Pattern: route.Pattern, Hooks: callerSetting(false),
				Projects: callerServer{public: true}.projectsSetting(), Answers: public},
		)
	}
	var codegraph callerAnswers
	readCallerAnswerJSON(t, callerAnswersCodegraphPath, &codegraph)
	if codegraph.BaseCommit != callerAnswersCodegraphCommit || codegraph.Command != callerAnswersCommand || len(codegraph.Mounts) == 0 {
		t.Fatalf("%s must contain CodeGraph mounts captured at %s with %q", callerAnswersCodegraphPath, callerAnswersCodegraphCommit, callerAnswersCommand)
	}
	table.Mounts = append(table.Mounts, codegraph.Mounts...)
	return table
}

func callerAnswersByCaller(t *testing.T, pattern string, groups map[string]string) map[string]string {
	t.Helper()
	answers := map[string]string{}
	for reply, group := range groups {
		for _, caller := range strings.Fields(group) {
			if _, twice := answers[caller]; twice {
				t.Fatalf("%s: %s has two answers for %s in the same project setting", callerAnswersNewRoutesPath, pattern, caller)
			}
			answers[caller] = reply
		}
	}
	return answers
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
