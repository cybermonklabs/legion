//go:build testhooks

package routes_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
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
	callerCaptureTest = "DISPATCH_TEST_DATABASE_URL=<a database of your own> go test -tags testhooks -count=1 -json " +
		"-run '^TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmit$' "
	callerCapturePackage = "./internal/dispatch/api/tests/routes/"
	callerCaptureFlag    = " -args -capture-caller-answers"
	callerModuleFlag     = " -capture-caller-module="
	callerAnswersPath    = "../../testdata/caller_answers"
)

var callerCaptureRun = regexp.MustCompile(`^` + regexp.QuoteMeta(callerCaptureTest) + `\./internal/dispatch/api/(?:\w+/)*` +
	regexp.QuoteMeta(callerCaptureFlag) + `(?:` + regexp.QuoteMeta(callerModuleFlag) + `(\S+))?$`)

var callerCaptureCommit = regexp.MustCompile(`^[0-9a-f]{40}$`)

func callerCaptureCommand(module string) string {
	command := callerCaptureTest + callerCapturePackage + callerCaptureFlag
	if module != "" {
		command += callerModuleFlag + module
	}
	return command
}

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

func (mount callerMountAnswers) mounted() callerMounted {
	return callerAnswer{
		Method: mount.Method, Pattern: mount.Pattern, Hooks: mount.Hooks, IssueCreateScope: mount.IssueCreateScope, Projects: mount.Projects,
	}.mounted()
}

type callerFragment struct {
	path string
	callerAnswers
}

func (fragment callerFragment) module() string {
	return strings.TrimSuffix(filepath.Base(fragment.path), ".json")
}

func (fragment callerFragment) provenance() error {
	if !callerCaptureCommit.MatchString(fragment.BaseCommit) || strings.Trim(fragment.BaseCommit, "0") == "" {
		return fmt.Errorf("%s names the base commit %q, want the whole hash of the commit its answers were captured at", fragment.path, fragment.BaseCommit)
	}
	if ran := callerCaptureRun.FindStringSubmatch(fragment.Command); ran == nil || ran[1] != "" && ran[1] != fragment.module() {
		return fmt.Errorf("%s names the command %q, want that of a capture of every file or of %s", fragment.path, fragment.Command, fragment.module())
	}
	for _, mount := range fragment.Mounts {
		for _, caller := range slices.Sorted(maps.Keys(mount.Answers)) {
			if !slices.ContainsFunc(capturedCallers, func(kind capturedCaller) bool { return kind.id == caller }) {
				return fmt.Errorf("%s holds the answer of %s to %s, a caller the test does not send", fragment.path, mount.mounted(), caller)
			}
		}
	}
	return nil
}

type callerRecording []callerFragment

func callerFragments(folder string) (callerRecording, error) {
	entries, err := os.ReadDir(folder)
	if err != nil {
		return nil, fmt.Errorf("list the caller answers: %w", err)
	}
	fragments := make(callerRecording, len(entries))
	holder := map[callerMounted]string{}
	for at, entry := range entries {
		fragment := &fragments[at]
		fragment.path = filepath.Join(folder, entry.Name())
		raw, err := os.ReadFile(fragment.path)
		if err != nil {
			return nil, fmt.Errorf("read the caller answers: %w", err)
		}
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&fragment.callerAnswers); err != nil {
			return nil, fmt.Errorf("decode %s: %w", fragment.path, err)
		}
		for _, mount := range fragment.Mounts {
			mounted := mount.mounted()
			if held, twice := holder[mounted]; twice {
				return nil, fmt.Errorf("%s and %s both hold %s, want one", held, fragment.path, mounted)
			}
			holder[mounted] = fragment.path
		}
	}
	return fragments, nil
}

func (table callerAnswers) divided(recording callerRecording, module string) (callerRecording, error) {
	const unwritten = -1
	var divided callerRecording
	holder := map[callerMounted]int{}
	for _, fragment := range recording {
		at := unwritten
		if module == "" || fragment.module() == module {
			at = len(divided)
			divided = append(divided, callerFragment{fragment.path, callerAnswers{BaseCommit: table.BaseCommit, Command: table.Command}})
		}
		for _, mount := range fragment.Mounts {
			holder[mount.mounted()] = at
		}
	}
	var unheld []string
	for _, mount := range table.Mounts {
		at, held := holder[mount.mounted()]
		if held {
			if at != unwritten {
				divided[at].Mounts = append(divided[at].Mounts, mount)
			}
			continue
		}
		mount.Answers = map[string]string{}
		line, err := json.Marshal(mount)
		if err != nil {
			return nil, fmt.Errorf("encode %s: %w", mount.mounted(), err)
		}
		unheld = append(unheld, string(line))
	}
	if len(unheld) > 0 {
		return nil, fmt.Errorf("no file of %s holds these mounts. Add each to the \"mounts\" of its module's file, <module>.json, "+
			"which {\"mounts\": []} starts for a new module, and capture that module (-capture-caller-module=<module>):\n\t%s",
			callerAnswersPath, strings.Join(unheld, "\n\t"))
	}
	if module != "" && len(divided) == 0 {
		return nil, fmt.Errorf("%s has no %s.json, the file of the module to capture", callerAnswersPath, module)
	}
	return divided, nil
}

func (fragment callerFragment) Rows(t *testing.T) []callerAnswer {
	t.Helper()
	var rows []callerAnswer
	for _, mount := range fragment.Mounts {
		for _, caller := range slices.Sorted(maps.Keys(mount.Answers)) {
			reply, err := parseCallerReply(mount.Answers[caller])
			if err != nil {
				t.Fatalf("%s holds %s %s's answer to %s as %v", fragment.path, mount.Method, mount.Pattern, caller, err)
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

func (recording callerRecording) byRow(t *testing.T) map[callerRow]callerAnswer {
	t.Helper()
	want := map[callerRow]callerAnswer{}
	for _, fragment := range recording {
		for _, row := range fragment.Rows(t) {
			want[row.row()] = row
		}
	}
	return want
}

const callerFrozenFile = "frozen"

// callerFileTakes reports whether the file of the caller answers named file, without its extension,
// may hold a route of module. A route of module api stands in the file of the subject it answers for,
// which is any file but the frozen one.
func callerFileTakes(file, module string) bool {
	switch module {
	case core.ModuleAPI:
		return file != callerFrozenFile
	case core.ModuleV1Legacy:
		return file == callerFrozenFile
	}
	return file == module
}

func (recording callerRecording) misplaced(mounts []callerMount) []string {
	modules := map[string]string{}
	for _, mount := range mounts {
		modules[mount.Name()] = mount.route.Ref.Module
		if mount.socket {
			modules[mount.Name()] = core.ModuleAPI
		}
	}
	var misplaced []string
	for _, fragment := range recording {
		for _, held := range fragment.Mounts {
			mounted := held.mounted()
			if module, served := modules[mounted.mount]; served && !callerFileTakes(fragment.module(), module) {
				misplaced = append(misplaced, fmt.Sprintf("%s holds %s, a route of module %s: a module's routes stand in its own file, v1legacy's in %s.json, and api's in any other",
					fragment.path, mounted, module, callerFrozenFile))
			}
		}
	}
	return misplaced
}

func callerSourceCommit(ctx context.Context, dir string) (string, error) {
	git := func(args ...string) (string, error) {
		command := exec.CommandContext(ctx, "git", args...)
		command.Dir = dir
		command.Env = slices.DeleteFunc(command.Environ(), func(variable string) bool { return strings.HasPrefix(variable, "GIT_") })
		var stderr strings.Builder
		command.Stderr = &stderr
		out, err := command.Output()
		if err != nil {
			return "", fmt.Errorf("git %s in %s: %w: %s", strings.Join(args, " "), dir, err, strings.TrimSpace(stderr.String()))
		}
		return strings.TrimSpace(string(out)), nil
	}
	changed, err := git("status", "--porcelain", "--untracked-files=normal", "--",
		":(top)", ":(top,exclude,glob)**/*_test.go", ":(exclude)"+filepath.Dir(callerAnswersPath))
	if err != nil {
		return "", err
	}
	if changed != "" {
		return "", fmt.Errorf("commit the product code the answers come from:\n%s", changed)
	}
	return git("rev-parse", "--verify", "HEAD^{commit}")
}

func (table callerAnswers) Write(t *testing.T, recording callerRecording, module string) {
	t.Helper()
	divided, err := table.divided(recording, module)
	if err != nil {
		t.Fatalf("the table is not written: %v", err)
	}
	for _, fragment := range divided {
		if err := os.WriteFile(fragment.path, fragment.encoded(t), 0o644); err != nil {
			t.Fatalf("write %s: %v", fragment.path, err)
		}
	}
}

func (table callerAnswers) encoded(t *testing.T) []byte {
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
	fmt.Fprintf(&file, "{\n  \"base_commit\": %s,\n  \"command\": %s,\n  \"mounts\": [\n", line(table.BaseCommit), line(table.Command))
	for at, mount := range table.Mounts {
		fmt.Fprintf(&file, "%s%s\n", line(mount), comma(at, len(table.Mounts)))
	}
	file.WriteString("  ]\n}\n")
	return file.Bytes()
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
	var table callerAnswers
	for _, name := range slices.SortedFunc(maps.Keys(byMount), func(a, b [5]string) int { return slices.Compare(a[:], b[:]) }) {
		table.Mounts = append(table.Mounts, callerMountAnswers{
			Pattern: name[0], Method: name[1], Hooks: name[2], IssueCreateScope: name[3], Projects: name[4], Answers: byMount[name],
		})
	}
	return table
}

func callerRecordingOf(folder string) (callerRecording, error) {
	recording, err := callerFragments(folder)
	if err != nil {
		return nil, err
	}
	var refused []error
	for _, fragment := range recording {
		refused = append(refused, fragment.provenance())
	}
	return recording, errors.Join(refused...)
}

func readCallerAnswers(t *testing.T) callerRecording {
	t.Helper()
	recording, err := callerRecordingOf(callerAnswersPath)
	if err != nil {
		t.Fatal(err)
	}
	return recording
}
