package cilane

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testcheckout"
)

const proofGUID = "a1d2c3e4-0000-4000-8000-0000000c1a03"

type projectionResult struct {
	Payload                     []byte
	Summary, Owner, Repo, Error string
	Refused                     bool
}
type projectionFunc func(string, string, []byte) ([]byte, string, string, string, error)

func resultOf(fn projectionFunc, kind, guid string, body []byte) projectionResult {
	payload, summary, owner, repo, err := fn(kind, guid, body)
	out := projectionResult{Payload: payload, Summary: summary, Owner: owner, Repo: repo, Refused: errors.Is(err, ErrUnprojectable)}
	if err != nil {
		out.Error = err.Error()
	}
	return out
}
func equalProjection(t testing.TB, kind, guid string, body []byte) {
	t.Helper()
	want, got := resultOf(retainedProject, kind, guid, body), resultOf(project, kind, guid, body)
	if !reflect.DeepEqual(want, got) {
		t.Fatalf("kind=%q guid=%q body=%q\nretained: %+v\nstreamed: %+v", kind, guid, body, want, got)
	}
}

type projectionFixture struct {
	name, kind string
	body       []byte
	recorded   bool
}

func fixtureCorpus(t testing.TB) []projectionFixture {
	t.Helper()
	_, here, _, _ := runtime.Caller(0)
	module := testcheckout.Runfile(filepath.Join(filepath.Dir(here), "..", "..", ".."))
	var fixtures []projectionFixture
	// intaketest takes its GitHub bodies from scripts/fixtures/github. The
	// contracts testdata holds check_suite and push bodies, not CI-lane kinds.
	for _, dir := range []string{"scripts/fixtures/github", "internal/intake/processor/testdata/ci-lane"} {
		err := filepath.WalkDir(filepath.Join(module, dir), func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() || !strings.HasSuffix(path, ".json") || strings.HasSuffix(path, ".golden.json") {
				return nil
			}
			name := entry.Name()
			kind := ""
			for _, candidate := range Kinds() {
				if strings.HasPrefix(name, candidate+"-") || strings.HasPrefix(name, candidate+"_") || strings.Contains(name, strings.ReplaceAll(candidate, "_", "-")+"-") {
					kind = candidate
					break
				}
			}
			if kind == "" {
				return nil
			}
			body, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			relative, err := filepath.Rel(module, path)
			if err != nil {
				return err
			}
			fixtures = append(fixtures, projectionFixture{relative, kind, body, strings.Contains(relative, "github/recorded/")})
			return nil
		})
		if err != nil {
			t.Fatalf("read corpus %s: %v", dir, err)
		}
	}
	if len(fixtures) == 0 {
		t.Fatal("the fixture corpus is empty")
	}
	return fixtures
}

func TestTheStreamedProjectionMatchesTheRetainedOne(t *testing.T) {
	t.Parallel()
	fixtures := fixtureCorpus(t)
	recorded := map[string]int{}
	for _, fixture := range fixtures {
		t.Run(fixture.name, func(t *testing.T) { equalProjection(t, fixture.kind, proofGUID, fixture.body) })
		if fixture.recorded {
			recorded[fixture.kind]++
		}
	}
	// Recorded workflow_job captures belong to the input producer. Generated
	// roster cases below cover all four actions without inventing a capture.
	if recorded[CheckRun] == 0 || recorded[WorkflowRun] == 0 {
		t.Fatal("the recorded check_run/workflow_run corpus is incomplete")
	}
	t.Logf("fixture bodies=%d; recorded kinds=%v", len(fixtures), recorded)
	for _, kind := range Kinds() {
		for _, action := range []string{"queued", "in_progress", "waiting", "completed", "an_action_no_list_names"} {
			members := `"id":9007199254740993`
			if kind == WorkflowJob {
				members += `,"run_id":9007199254740995,"run_attempt":2,"check_run_url":"https://api.example.invalid/check-runs/7","status":"` + action + `","conclusion":null,"created_at":"","started_at":null,"completed_at":null,"runner_id":null,"runner_name":"","runner_group_name":null,"labels":[null,"linux","x64"]`
			}
			equalProjection(t, kind, proofGUID, generatedBody(kind, `"`+action+`"`, members))
		}
		for _, raw := range []string{"", "null", `""`, `[]`, `{}`, `true`, `0`, `"completed"`, `"<>&\u2028\u2029"`, `"\ud800\udfff\ud800"`, `"\b\f\n\r\t\/\\\""`, "\"\xff\xfe\""} {
			equalProjection(t, kind, proofGUID, generatedBody(kind, raw, `"id":1`))
		}
		roster := jobMembers
		switch kind {
		case WorkflowRun:
			roster = runMembers
		case CheckRun:
			roster = checkMembers
		}
		values := []string{"null", `""`, `[]`, `{}`, `true`, `false`, `0`, `-1`, `9223372036854775807`, `-9223372036854775808`, `9223372036854775808`, `-9223372036854775809`, `1e3`, `1.0`, `01`, `"1"`, `"text"`, `"<>&  \u003c\u2028"`, `"\ud800\udc00\ud800\udc00"`, "\"\xff\xfe\"", `[null,"", "x", "\ud800", "\u2028", "<>&"]`, `["x",false]`, `[{},"x"]`, `[null,1]`, `{"id":1}`, `{"ID":null}`, `{"id":[],"ID":2}`, `{"id":1,"id":null}`, `{"id":1,"id":{}}`}
		for _, m := range roster {
			for _, raw := range values {
				members := `"id":1,"` + m.source + `":` + raw
				if m.source == "id" {
					members = `"id":` + raw
				}
				equalProjection(t, kind, proofGUID, generatedBody(kind, `"completed"`, members))
				// Wrong earlier duplicates must not refuse the surviving value.
				equalProjection(t, kind, proofGUID, generatedBody(kind, `"completed"`, members+`,"`+strings.ToUpper(m.source)+`":null,"`+m.source+`":`+raw))
			}
			equalProjection(t, kind, proofGUID, generatedBody(kind, `"completed"`, `"id":1`))
			good := `"value"`
			switch m.format {
			case 'i', 'n':
				good = `2`
			case 'l':
				good = `[null,"x"]`
			case 'o':
				good = `{"ID":2}`
			}
			equalProjection(t, kind, proofGUID, generatedBody(kind, `"completed"`, `"id":1,"`+strings.ToUpper(m.source)+`":`+good))
			equalProjection(t, kind, proofGUID, generatedBody(kind, `"completed"`, `"id":1,"`+m.source+`":true,"`+strings.ToUpper(m.source)+`":`+good))
		}
		for _, repository := range []string{"", "null", `[]`, `{}`, `{"id":1}`, `{"full_name":"owner/repo"}`, `{"id":null,"full_name":null}`, `{"id":1,"full_name":""}`, `{"id":1,"full_name":42}`, `{"id":1,"full_name":"owner/repo/more"}`, `{"ID":2,"FULL_NAME":"x/y"}`, `{"id":1,"id":2,"full_name":"a/b","FULL_NAME":"c/d"}`} {
			body := `{"action":"completed","` + kind + `":{"id":1}`
			if repository != "" {
				body += `,"repository":` + repository
			}
			equalProjection(t, kind, proofGUID, []byte(body+`}`))
		}
		for _, raw := range values {
			equalProjection(t, kind, proofGUID, []byte(`{"repository":{"id":`+raw+`,"full_name":"owner/repo"},"`+kind+`":{"id":1}}`))
			equalProjection(t, kind, proofGUID, []byte(`{"repository":{"id":1,"full_name":`+raw+`},"`+kind+`":{"id":1}}`))
			if kind == CheckRun {
				equalProjection(t, kind, proofGUID, generatedBody(kind, `"done"`, `"id":1,"app":{"id":`+raw+`}`))
			}
		}
		for _, fullName := range []string{`"owner\u002frepo"`, `"owner/<>&  "`, `"owner/\ud800"`, "\"owner/\xff\""} {
			equalProjection(t, kind, proofGUID, []byte(`{"repository":{"id":1,"full_name":`+fullName+`},"`+kind+`":{"id":1}}`))
		}
		for _, raw := range []string{"null", `[]`, `true`, `"x"`, `1`, `{}`, `{"id":2}`} {
			prefix := `{"repository":{"id":1,"full_name":"a/b"},"` + kind + `":`
			equalProjection(t, kind, proofGUID, []byte(prefix+raw+`}`))
			equalProjection(t, kind, proofGUID, []byte(prefix+`{"id":1,"status":"old","app":{"id":5}},"`+strings.ToUpper(kind)+`":`+raw+`}`))
			equalProjection(t, kind, proofGUID, []byte(prefix+raw+`,"`+kind+`":{"id":2}}`))
		}
		for _, key := range []string{strings.ToUpper(kind), strings.ReplaceAll(kind, "w", "W"), strings.ReplaceAll(kind, "s", "ſ"), strings.ReplaceAll(kind, "k", "K"), strings.ReplaceAll(kind, "_", `\u005f`)} {
			equalProjection(t, kind, proofGUID, []byte(`{"ACTION":"done","RePoSiToRy":{"ID":1,"FULL_NAME":"a/b"},"`+key+`":{"ID":2,"STATUS":"done","APP":{"ID":3},"LABELS":[null,"x"]}}`))
		}
		for _, body := range []string{
			`{"repository":{"id":1,"full_name":"a/b"},"repository":{"id":2},"` + kind + `":{"id":3}}`,
			`{"repository":false,"repository":{"id":1,"full_name":"a/b"},"` + kind + `":{"id":3}}`,
			`{"action":{},"repository":[],"` + kind + `":{"id":null,"status":true}}`,
			`{"` + kind + `":{"status":true,"id":0},"repository":{"full_name":{},"id":false},"action":false}`,
		} {
			equalProjection(t, kind, proofGUID, []byte(body))
		}
		unused := `"unused":[` + strings.Repeat(`{"text":"ignore","nested":[null,1,true]},`, 30000) + `null]`
		equalProjection(t, kind, proofGUID, generatedBody(kind, `"completed"`, `"id":2,`+unused+`,"status":"after"`))
		equalProjection(t, kind, proofGUID, generatedBody(kind, `"completed"`, `"status":"before",`+unused+`,"id":2`))
		for _, guid := range []string{"", " \t\n", "x\n", "\xff<>& ", proofGUID} {
			equalProjection(t, kind, guid, generatedBody(kind, `"done"`, `"id":2`))
		}
		for _, action := range []string{strings.Repeat("a", 140), strings.Repeat("a", 160), strings.Repeat("🦍", 200), "line\nnext", strings.Repeat(" ", 200), "\\ud800\n", "\ufffd"} {
			encoded, _ := json.Marshal(action)
			equalProjection(t, kind, proofGUID, generatedBody(kind, string(encoded), `"id":2`))
		}
	}
	for _, kind := range []string{"", "unknown", WorkflowJob} {
		for _, body := range []string{"", " ", "null", "true", "1", `"x"`, "[]", "{}", `{"x":`, `{"x":01}`, `{"x":"\z"}`, `{"x":"\u001"}`, `{"x":1}x`, `{} {}`, `{"x":[1,]}`, `{"x":{,}}`, `{"x":"` + "\x01" + `"}`, strings.Repeat("[", 10001) + strings.Repeat("]", 10001)} {
			equalProjection(t, kind, proofGUID, []byte(body))
		}
	}
	// Every single-byte deletion and replacement exercises malformed-input
	// diagnostics and protects the scanner's string/number/container grammar.
	seed := generatedBody(WorkflowJob, `"done"`, `"id":1,"labels":["x",null],"runner_id":-0`)
	for i := range seed {
		equalProjection(t, WorkflowJob, proofGUID, append(append([]byte{}, seed[:i]...), seed[i+1:]...))
		for _, b := range []byte{'"', '\\', '0', 'n', '}', '[', ',', ':', 0, 0xff} {
			mutated := bytes.Clone(seed)
			mutated[i] = b
			equalProjection(t, WorkflowJob, proofGUID, mutated)
		}
	}
	// Pin the existing goldens as well as the independently frozen serializer.
	for _, fixture := range fixtures {
		if !strings.Contains(fixture.name, "processor/testdata/ci-lane/") {
			continue
		}
		guid := proofGUID
		index := map[string]int{"workflow_job-queued": 0, "workflow_job-in_progress": 1, "workflow_job-waiting": 2, "workflow_job-completed": 3, "workflow_job-unlisted-action": 4, "workflow_job-unlisted-repository": 5, "check_run-completed": 6, "workflow_run-completed": 7}[strings.TrimSuffix(filepath.Base(fixture.name), ".json")]
		guid = fmt.Sprintf("a1d2c3e4-0000-4000-8000-0000000c1a%02d", index)
		_, here, _, _ := runtime.Caller(0)
		path := testcheckout.Runfile(filepath.Join(filepath.Dir(here), "..", "..", "..", strings.TrimSuffix(fixture.name, ".json")+".golden.json"))
		golden, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		got := resultOf(project, fixture.kind, guid, fixture.body)
		if got.Error != "" || !bytes.Equal(bytes.TrimSpace(golden), got.Payload) {
			t.Fatalf("golden %s: error=%s payload=%s", path, got.Error, got.Payload)
		}
	}
}

func generatedBody(kind, action, members string) []byte {
	prefix := `{"repository":{"id":9007199254740997,"full_name":"owner/repo"},`
	if action != "" {
		prefix += `"action":` + action + `,`
	}
	return []byte(prefix + `"` + kind + `":{` + members + `}}`)
}

type leafPart struct {
	key   string
	index int
	array bool
}

func leafPaths(value any, path []leafPart) [][]leafPart {
	var paths [][]leafPart
	switch value := value.(type) {
	case map[string]any:
		keys := make([]string, 0, len(value))
		for key := range value {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			paths = append(paths, leafPaths(value[key], append(append([]leafPart{}, path...), leafPart{key: key}))...)
		}
	case []any:
		for i, element := range value {
			paths = append(paths, leafPaths(element, append(append([]leafPart{}, path...), leafPart{index: i, array: true}))...)
		}
	default:
		return [][]leafPart{path}
	}
	if len(paths) == 0 {
		return [][]leafPart{path}
	}
	return paths
}
func mutateLeaf(value any, path []leafPart, operation int) any {
	if len(path) == 0 {
		if operation == 1 {
			switch value.(type) {
			case string:
				return true
			default:
				return "changed type"
			}
		}
		switch value := value.(type) {
		case string:
			return value + " changed"
		case json.Number:
			if value == "1" {
				return json.Number("2")
			}
			return json.Number("1")
		case bool:
			return !value
		case nil:
			return json.Number("0")
		case []any:
			return []any{"changed"}
		case map[string]any:
			return map[string]any{"changed": nil}
		}
	}
	part := path[0]
	if part.array {
		out := append([]any{}, value.([]any)...)
		if len(path) == 1 && operation == 0 {
			return append(out[:part.index], out[part.index+1:]...)
		}
		out[part.index] = mutateLeaf(out[part.index], path[1:], operation)
		return out
	}
	out := map[string]any{}
	for key, child := range value.(map[string]any) {
		out[key] = child
	}
	if len(path) == 1 && operation == 0 {
		delete(out, part.key)
	} else {
		out[part.key] = mutateLeaf(out[part.key], path[1:], operation)
	}
	return out
}
func TestEveryRecordedCILeafMutationMatchesTheRetainedProjection(t *testing.T) {
	t.Parallel()
	files, mutations := 0, 0
	for _, fixture := range fixtureCorpus(t) {
		if !fixture.recorded {
			continue
		}
		files++
		decoder := json.NewDecoder(bytes.NewReader(fixture.body))
		decoder.UseNumber()
		var value any
		if err := decoder.Decode(&value); err != nil {
			t.Fatal(err)
		}
		paths := leafPaths(value, nil)
		for _, path := range paths {
			for operation := range 3 {
				body, err := json.Marshal(mutateLeaf(value, path, operation))
				if err != nil {
					t.Fatal(err)
				}
				equalProjection(t, fixture.kind, proofGUID, body)
				mutations++
			}
		}
		t.Logf("%s: leaves=%d mutations=%d", fixture.name, len(paths), 3*len(paths))
	}
	if files == 0 || mutations == 0 {
		t.Fatal("no recorded leaves were mutated")
	}
	t.Logf("recorded files=%d leaf mutations=%d", files, mutations)
}

func TestGeneratedMemberOrderAndDuplicateCombinationsMatch(t *testing.T) {
	t.Parallel()
	for b := range 256 {
		equalProjection(t, CheckRun, "guid"+string([]byte{byte(b)}), generatedBody(CheckRun, `"done"`, `"id":2`))
	}
	for _, body := range []string{
		`{"repository":{"id":1,"full_name":"a/b"},"check_run":{"id":2,"app":{"id":7},"APP":{}}}`,
		`{"repository":{"id":1,"full_name":"a/b"},"check_run":{"id":2,"app":true,"APP":{"id":7,"ID":null}}}`,
		`{"action":true,"ACTION":"done","repository":{"id":1,"full_name":"a/b"},"check_run":{"id":2}}`,
		`{"action":"old","ACTION":null,"repository":{"id":1,"full_name":"a/b"},"check_run":{"id":2}}`,
	} {
		equalProjection(t, CheckRun, proofGUID, []byte(body))
	}
	random := rand.New(rand.NewPCG(42, 19))
	values := []string{`null`, `{}`, `[]`, `true`, `1`, `-0`, `1e3`, `""`, `"x"`, `[null,"x"]`, `[1]`, `{"id":2}`}
	for range 2000 {
		kind := Kinds()[random.IntN(3)]
		roster := jobMembers
		if kind == WorkflowRun {
			roster = runMembers
		}
		if kind == CheckRun {
			roster = checkMembers
		}
		var members []string
		for range 20 {
			m := roster[random.IntN(len(roster))]
			key := m.source
			if random.IntN(2) == 0 {
				key = strings.ToUpper(key)
			}
			members = append(members, strconv.Quote(key)+":"+values[random.IntN(len(values))])
		}
		equalProjection(t, kind, proofGUID, generatedBody(kind, `"done"`, strings.Join(members, ",")))
	}
}
