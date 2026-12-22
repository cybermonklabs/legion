package api

// route_callers_table_test.go is the table TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmit holds
// each answer to, testdata/caller_answers_base.json: the parts of an answer a row holds
// (callerReply), a row (callerAnswer), the file's shape (callerAnswers), and how the file is
// written in capture and read otherwise.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
)

const (
	// callerAnswersBaseCommit is the commit whose product code the table was captured on, which
	// the table names. Whoever captures it again at another base writes that base here first.
	callerAnswersBaseCommit = "f819c861b6ea0dc0bb2777284c9e7155a9295e9c"
	// callerAnswersCommand is the command that captures the table, from packages/envoy.
	callerAnswersCommand = "DISPATCH_TEST_DATABASE_URL=<a database of your own> go test -count=1 -json " +
		"-run '^TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmit$' ./internal/dispatch/api/ -args -capture-caller-answers"
	callerAnswersPath = "testdata/caller_answers_base.json"
)

// callerReply is the parts of an answer the table holds: its status, the code of a refusal as the
// mount's version names it, its WWW-Authenticate, Connection and Cache-Control headers, each empty
// where the answer carries none, whether it names the request's Idempotency-Key back, one value and
// that key, as the keyed layer does on every answer it judges (keyedWrites), and whether it names a
// personal token's expiry, as the limited-token gate names it on every answer once it has resolved
// one (nameTokenExpiry); the expiry's value is the token's, so only its presence is held.
// strayKey is an Idempotency-Key the answer carries that is not that: another value, more than one,
// or any value to a request that sent none. No row of the table holds one, so an answer that
// carries one matches no row.
type callerReply struct {
	status                                    int
	code, challenge, connection, cacheControl string
	namesKey, strayKey, namesExpiry           bool
}

// callerReplyOf is the parts the table holds of an answer of status with header and body to a
// request that sent the Idempotency-Key key, "" for none. header is the one the answer was written
// with, a recorder's Result().Header, so a header a layer deletes after it wrote the status is still
// read. A refusal's code is read off the head of its body, where every refusal writes it
// (errorBody), so the refused upgrade of a socket, of whose body the dialer keeps the first
// kilobyte, names its code too. An answer below 400 has none: a member named code there is the
// resource's own.
func callerReplyOf(status int, header http.Header, body io.Reader, key string) callerReply {
	keys := header.Values(contracts.IdempotencyKeyHeader)
	named := key != "" && len(keys) == 1 && keys[0] == key
	reply := callerReply{status: status, challenge: header.Get("WWW-Authenticate"), connection: header.Get("Connection"),
		cacheControl: header.Get("Cache-Control"), namesKey: named, strayKey: len(keys) > 0 && !named,
		namesExpiry: header.Get(tokenExpiresHeader) != ""}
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
// each, then callerNamesKey where it names the request's key back, callerStrayKey where it carries
// another, callerNamesExpiry where it names a personal token's expiry, then ", Cache-Control: " and
// that header (parseCallerReply reads it back, but for callerStrayKey, which no row holds).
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
	if reply.strayKey {
		text += callerStrayKey
	}
	if reply.namesExpiry {
		text += callerNamesExpiry
	}
	if reply.cacheControl != "" {
		text += ", Cache-Control: " + reply.cacheControl
	}
	return text
}

// callerNamesKey is what the table writes of an answer that names the request's Idempotency-Key
// back.
const callerNamesKey = ", Idempotency-Key: named back"

// callerStrayKey is what a reply writes of an Idempotency-Key it carries that is not the request's
// own, named back once (callerReply.strayKey).
const callerStrayKey = ", Idempotency-Key: not the request's"

// callerNamesExpiry is what the table writes of an answer that names a personal token's expiry
// (tokenExpiresHeader).
const callerNamesExpiry = ", " + tokenExpiresHeader + ": named"

// parseCallerReply reads text, a reply as String writes it. A challenge and a Cache-Control hold
// commas of their own, and no code holds a space, so the Cache-Control header is cut off its end
// first, then the Connection header and the challenge after it.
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

// leavesItsTarget is whether the answer says nothing was tried on the request's target: the
// request was not valid (400), its caller was refused (401, 403) or its target was not found for
// the caller (404). The next caller of a mount that writes is then sent the same target under a
// new Idempotency-Key, and after any other answer a target made fresh for it.
func (reply callerReply) leavesItsTarget() bool {
	switch reply.status {
	case http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound:
		return true
	}
	return false
}

// callerAnswer is one row of the table: what one kind of caller is answered on one mount of one
// server.
type callerAnswer struct {
	Method, Pattern string
	// Hooks is the server's test hooks, on or off, IssueCreateScope its Deps.IssueCreateScope, "on"
	// or "" for off (callerServer.issueCreateScopeSetting), and Projects its world's projects,
	// "public" or "" for private (callerServer.projectsSetting).
	Hooks, IssueCreateScope, Projects, Caller string
	Status                                    int
	// Code, WWWAuthenticate, Connection and CacheControl are empty where the answer carries none,
	// NamesKey is whether it names the request's Idempotency-Key back, and NamesExpiry whether it
	// names a personal token's expiry.
	Code, WWWAuthenticate, Connection, CacheControl string
	NamesKey, NamesExpiry                           bool
}

// callerRow names a row: its mount, its server and its caller.
type callerRow struct{ pattern, method, hooks, issueCreateScope, projects, caller string }

func (answer callerAnswer) row() callerRow {
	return callerRow{answer.Pattern, answer.Method, answer.Hooks, answer.IssueCreateScope, answer.Projects, answer.Caller}
}

// reply is the parts of the row's answer the table holds.
func (answer callerAnswer) reply() callerReply {
	return callerReply{status: answer.Status, code: answer.Code, challenge: answer.WWWAuthenticate, connection: answer.Connection,
		cacheControl: answer.CacheControl, namesKey: answer.NamesKey, namesExpiry: answer.NamesExpiry}
}

// where names the row's mount, caller and server in words.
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

// callerAnswers is the table as its file holds it.
type callerAnswers struct {
	BaseCommit string `json:"base_commit"`
	Command    string `json:"command"`
	// Callers is each kind of caller by its id, in the order a mount is sent them.
	Callers []callerEntry `json:"callers"`
	// Mounts is each mount of each server, sorted by pattern, method, hooks, issue-create scope and
	// then projects, one to a line, with the answer of each kind of caller there.
	Mounts []callerMountAnswers `json:"mounts"`
}

// callerMountAnswers is one mount of one server in the table: its rows, each kind of caller's
// answer by its id, written as callerReply.String writes it.
type callerMountAnswers struct {
	Method           string            `json:"method"`
	Pattern          string            `json:"pattern"`
	Hooks            string            `json:"hooks"`
	IssueCreateScope string            `json:"issue_create_scope,omitempty"`
	Projects         string            `json:"projects,omitempty"`
	Answers          map[string]string `json:"answers"`
}

// callerTableOf is the table of rows, one entry for each mount of each server.
func callerTableOf(rows []callerAnswer) callerAnswers {
	byMount := map[[5]string]map[string]string{}
	for _, row := range rows {
		name := [5]string{row.Pattern, row.Method, row.Hooks, row.IssueCreateScope, row.Projects}
		if byMount[name] == nil {
			byMount[name] = map[string]string{}
		}
		byMount[name][row.Caller] = row.reply().String()
	}
	table := callerAnswers{BaseCommit: callerAnswersBaseCommit, Command: callerAnswersCommand, Callers: callerEntries()}
	for _, name := range slices.SortedFunc(maps.Keys(byMount), func(a, b [5]string) int { return slices.Compare(a[:], b[:]) }) {
		table.Mounts = append(table.Mounts, callerMountAnswers{
			Pattern: name[0], Method: name[1], Hooks: name[2], IssueCreateScope: name[3], Projects: name[4], Answers: byMount[name],
		})
	}
	return table
}

// rows is each row the table holds.
func (table callerAnswers) rows(t *testing.T) []callerAnswer {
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

// callerEntries is each kind of caller as the table names it.
func callerEntries() []callerEntry {
	entries := make([]callerEntry, len(capturedCallers))
	for at, kind := range capturedCallers {
		entries[at] = callerEntry{ID: kind.id, What: kind.what}
	}
	return entries
}

// write writes the table to callerAnswersPath: its head indented, and each mount of each server on
// a line of its own, so a mount whose answers change is one line of a diff.
func (table callerAnswers) write(t *testing.T) {
	t.Helper()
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

// readCallerAnswers reads the table from callerAnswersPath.
func readCallerAnswers(t *testing.T) callerAnswers {
	t.Helper()
	raw, err := os.ReadFile(callerAnswersPath)
	if err != nil {
		t.Fatalf("read the table of the base's answers: %v; capture it at the base with: %s", err, callerAnswersCommand)
	}
	var table callerAnswers
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&table); err != nil {
		t.Fatalf("decode %s: %v", callerAnswersPath, err)
	}
	return table
}
