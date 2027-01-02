package cichecks

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/architecture/notes"
)

func TestParseValidMaps(t *testing.T) {
	t.Parallel()
	app15368 := int64(15368)
	app999 := int64(999)

	cases := []struct {
		name string
		yaml string
		want Map
	}{
		{
			name: "empty file",
			yaml: "",
			want: Map{Apps: map[string]int64{}, Checks: map[string][]string{}, Workflows: map[string]string{}},
		},
		{
			name: "comments and whitespace only",
			yaml: "# A repository with no overrides yet.\n\n  # Another comment.\n",
			want: Map{Apps: map[string]int64{}, Checks: map[string][]string{}, Workflows: map[string]string{}},
		},
		{
			name: "app_id only",
			yaml: "# The CI App of this repository.\napp_id: 15368\n",
			want: Map{AppID: &app15368, Apps: map[string]int64{}, Checks: map[string][]string{}, Workflows: map[string]string{}},
		},
		{
			name: "status_creator only",
			yaml: "status_creator:\n  login: ci-bot\n  id: 4242\n",
			want: Map{
				Apps:          map[string]int64{},
				Checks:        map[string][]string{},
				Workflows:     map[string]string{},
				StatusCreator: &StatusCreator{Login: "ci-bot", ID: 4242},
			},
		},
		{
			name: "full map preserving mapped name order",
			yaml: "" +
				"app_id: 999\n" +
				"apps:\n" +
				"  CodeQL: 57789\n" +
				"  security / scan: 42\n" +
				"checks:\n" +
				"  test / test:\n" +
				"    - go / race\n" +
				"    - go / unit\n" +
				"    - go / lint\n" +
				"workflows:\n" +
				"  go / race: .github/workflows/run-required-jobs.yaml\n" +
				"  CodeQL: .github/workflows/codeql.yml\n" +
				"status_creator: {login: Widgets-CI, id: 7001}\n",
			want: Map{
				AppID: &app999,
				Apps: map[string]int64{
					"CodeQL":          57789,
					"security / scan": 42,
				},
				Checks: map[string][]string{
					"test / test": {"go / race", "go / unit", "go / lint"},
				},
				Workflows: map[string]string{
					"go / race": ".github/workflows/run-required-jobs.yaml",
					"CodeQL":    ".github/workflows/codeql.yml",
				},
				StatusCreator: &StatusCreator{Login: "Widgets-CI", ID: 7001},
			},
		},
		{
			name: "workflows only",
			yaml: "workflows:\n  unit-tests-2 / test: .github/workflows/run-required-jobs.yaml\n",
			want: Map{
				Apps:      map[string]int64{},
				Checks:    map[string][]string{},
				Workflows: map[string]string{"unit-tests-2 / test": ".github/workflows/run-required-jobs.yaml"},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := Parse([]byte(tc.yaml))
			if err != nil {
				t.Fatalf("Parse(%q) failed: %v", tc.name, err)
			}
			if got.Apps == nil || got.Checks == nil || got.Workflows == nil {
				t.Fatalf("Parse(%q) returned nil map: Apps=%#v Checks=%#v Workflows=%#v", tc.name, got.Apps, got.Checks, got.Workflows)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("Parse(%q) = %#v, want %#v", tc.name, got, tc.want)
			}
		})
	}
}

func TestParseAllowsExactLimits(t *testing.T) {
	t.Parallel()

	var appsBuf bytes.Buffer
	appsBuf.WriteString("apps:\n")
	for idx := range 100 {
		fmt.Fprintf(&appsBuf, "  app-%03d: %d\n", idx, idx+1)
	}
	parsedApps, err := Parse(appsBuf.Bytes())
	if err != nil {
		t.Fatalf("Parse with %d apps failed: %v", 100, err)
	}
	if len(parsedApps.Apps) != 100 {
		t.Fatalf("len(Apps) = %d, want %d", len(parsedApps.Apps), 100)
	}

	var checksBuf bytes.Buffer
	checksBuf.WriteString("checks:\n")
	for idx := range 1000 {
		fmt.Fprintf(&checksBuf, "  old-%04d:\n    - new-%04d\n", idx, idx)
	}
	parsedChecks, err := Parse(checksBuf.Bytes())
	if err != nil {
		t.Fatalf("Parse with %d checks failed: %v", 1000, err)
	}
	if len(parsedChecks.Checks) != 1000 {
		t.Fatalf("len(Checks) = %d, want %d", len(parsedChecks.Checks), 1000)
	}

	var targetsBuf bytes.Buffer
	targetsBuf.WriteString("checks:\n  fanout:\n")
	for idx := range 100 {
		fmt.Fprintf(&targetsBuf, "    - target-%03d\n", idx)
	}
	parsedTargets, err := Parse(targetsBuf.Bytes())
	if err != nil {
		t.Fatalf("Parse with %d mapped names failed: %v", 100, err)
	}
	if len(parsedTargets.Checks["fanout"]) != 100 {
		t.Fatalf("len(Checks[fanout]) = %d, want %d", len(parsedTargets.Checks["fanout"]), 100)
	}

	var workflowsBuf bytes.Buffer
	workflowsBuf.WriteString("workflows:\n")
	for idx := range 1000 {
		fmt.Fprintf(&workflowsBuf, "  job-%04d: .github/workflows/ci.yaml\n", idx)
	}
	parsedWorkflows, err := Parse(workflowsBuf.Bytes())
	if err != nil {
		t.Fatalf("Parse with %d workflows failed: %v", 1000, err)
	}
	if len(parsedWorkflows.Workflows) != 1000 {
		t.Fatalf("len(Workflows) = %d, want %d", len(parsedWorkflows.Workflows), 1000)
	}

	longestPath := strings.Repeat("w", 1000)
	parsedPath, err := Parse([]byte("workflows:\n  job: " + longestPath + "\n"))
	if err != nil {
		t.Fatalf("Parse with a workflow file of %d bytes failed: %v", 1000, err)
	}
	if parsedPath.Workflows["job"] != longestPath {
		t.Fatalf("Workflows[job] holds %d bytes, want %d", len(parsedPath.Workflows["job"]), 1000)
	}

	if _, err := Parse([]byte("app_id: 1\napps:\n  test: 1\nstatus_creator:\n  login: ci-bot\n  id: 1\n")); err != nil {
		t.Fatalf("Parse with ids of 1 failed: %v", err)
	}

	header := []byte("app_id: 15368\n# ")
	exact := append(header, bytes.Repeat([]byte("x"), MaxFileSize-len(header))...)
	if len(exact) != MaxFileSize {
		t.Fatalf("exact length = %d, want %d", len(exact), MaxFileSize)
	}
	if _, err := Parse(exact); err != nil {
		t.Fatalf("Parse at exact MaxFileSize failed: %v", err)
	}
}

func TestParseRefusesEachRule(t *testing.T) {
	t.Parallel()

	tooManyApps := func() []byte {
		var buf bytes.Buffer
		buf.WriteString("apps:\n")
		for idx := range 101 {
			fmt.Fprintf(&buf, "  app-%03d: %d\n", idx, idx+1)
		}
		return buf.Bytes()
	}
	tooManyChecks := func() []byte {
		var buf bytes.Buffer
		buf.WriteString("checks:\n")
		for idx := range 1001 {
			fmt.Fprintf(&buf, "  old-%04d:\n    - new-%04d\n", idx, idx)
		}
		return buf.Bytes()
	}
	tooManyTargets := func() []byte {
		var buf bytes.Buffer
		buf.WriteString("checks:\n  huge-old:\n")
		for idx := range 101 {
			fmt.Fprintf(&buf, "    - target-%03d\n", idx)
		}
		return buf.Bytes()
	}
	tooManyWorkflows := func() []byte {
		var buf bytes.Buffer
		buf.WriteString("workflows:\n")
		for idx := range 1001 {
			fmt.Fprintf(&buf, "  job-%04d: .github/workflows/ci.yaml\n", idx)
		}
		return buf.Bytes()
	}

	cases := []struct {
		name    string
		content []byte
		wantAll []string
		wantIs  error
	}{
		{
			name:    "rule 1: over 1 MiB",
			content: append([]byte("app_id: 15368\n# "), bytes.Repeat([]byte("a"), MaxFileSize)...),
			wantAll: []string{Path, "limit"},
			wantIs:  notes.ErrFileTooLarge,
		},
		{
			name:    "rule 2: unknown top-level member",
			content: []byte("app_id: 15368\nextra_field: 1\n"),
			wantAll: []string{"extra_field"},
		},
		{
			name:    "rule 2: duplicate top-level key",
			content: []byte("app_id: 15368\napp_id: 99\n"),
			wantAll: []string{"app_id", "already defined"},
		},
		{
			name:    "rule 2: duplicate key in apps",
			content: []byte("apps:\n  CodeQL: 57789\n  CodeQL: 57790\n"),
			wantAll: []string{"CodeQL", "already defined"},
		},
		{
			name:    "rule 2: duplicate key in checks",
			content: []byte("checks:\n  old:\n    - new1\n  old:\n    - new2\n"),
			wantAll: []string{"old", "already defined"},
		},
		{
			name:    "rule 2: multiple YAML documents",
			content: []byte("app_id: 15368\n---\napp_id: 99\n"),
			wantAll: []string{"document"},
		},
		{
			name:    "rule 2: non-mapping root",
			content: []byte("- not-a-map\n"),
			wantAll: []string{"cannot unmarshal"},
		},
		{
			name:    "rule 3: app_id zero",
			content: []byte("app_id: 0\n"),
			wantAll: []string{"app_id", "positive"},
		},
		{
			name:    "rule 3: app_id negative",
			content: []byte("app_id: -7\n"),
			wantAll: []string{"app_id", "positive"},
		},
		{
			name:    "rule 3: app_id string",
			content: []byte("app_id: \"15368\"\n"),
			wantAll: []string{"cannot unmarshal"},
		},
		{
			name:    "rule 3: apps entry zero",
			content: []byte("apps:\n  CodeQL: 0\n"),
			wantAll: []string{"CodeQL", "positive"},
		},
		{
			name:    "rule 3: apps entry negative",
			content: []byte("apps:\n  CodeQL: -1\n"),
			wantAll: []string{"CodeQL", "positive"},
		},
		{
			name:    "rule 3: apps over limit",
			content: tooManyApps(),
			wantAll: []string{"apps", "100"},
		},
		{
			name:    "rule 4: checks over limit",
			content: tooManyChecks(),
			wantAll: []string{"checks", "1000"},
		},
		{
			name:    "rule 4: old name maps to zero names",
			content: []byte("checks:\n  empty-old: []\n"),
			wantAll: []string{"empty-old", "1"},
		},
		{
			name:    "rule 4: old name maps to over 100 names",
			content: tooManyTargets(),
			wantAll: []string{"huge-old", "100"},
		},
		{
			name:    "rule 5: empty name in apps",
			content: []byte("apps:\n  \"\": 57789\n"),
			wantAll: []string{"apps", "empty"},
		},
		{
			name:    "rule 5: empty old name in checks",
			content: []byte("checks:\n  \"\":\n    - new-job\n"),
			wantAll: []string{"checks", "empty"},
		},
		{
			name:    "rule 5: empty mapped name in checks",
			content: []byte("checks:\n  old-job:\n    - \"\"\n"),
			wantAll: []string{"old-job", "empty"},
		},
		{
			name:    "rule 5: control char in apps name",
			content: []byte("apps:\n  \"bad\\tname\": 57789\n"),
			wantAll: []string{"bad\\tname", "control"},
		},
		{
			name:    "rule 5: control char in old check name",
			content: []byte("checks:\n  \"old\\nname\":\n    - new-job\n"),
			wantAll: []string{"old\\nname", "control"},
		},
		{
			name:    "rule 5: control char in mapped check name",
			content: []byte("checks:\n  old-job:\n    - \"bad\\x1bname\"\n"),
			wantAll: []string{"old-job", "bad\\x1bname", "control"},
		},
		{
			name:    "rule 5: invalid UTF-8 bytes",
			content: []byte("app_id: 15368\n# \xff\xfe\n"),
			wantAll: []string{"must be valid UTF-8 text"},
		},
		{
			name:    "rule 6: old name maps to itself",
			content: []byte("checks:\n  self-job:\n    - other-job\n    - self-job\n"),
			wantAll: []string{"self-job", "itself"},
		},
		{
			name:    "rule 6: mapped name is also an old name",
			content: []byte("checks:\n  first-job:\n    - mid-job\n  mid-job:\n    - final-job\n"),
			wantAll: []string{"first-job", "mid-job", "old name"},
		},
		{
			name:    "rule 2: duplicate key in workflows",
			content: []byte("workflows:\n  job: a.yaml\n  job: b.yaml\n"),
			wantAll: []string{"job", "already defined"},
		},
		{
			name:    "rule 5: empty name in workflows",
			content: []byte("workflows:\n  \"\": .github/workflows/ci.yaml\n"),
			wantAll: []string{"workflows", "empty"},
		},
		{
			name:    "rule 5: control char in workflows name",
			content: []byte("workflows:\n  \"bad\\tjob\": .github/workflows/ci.yaml\n"),
			wantAll: []string{"bad\\tjob", "control"},
		},
		{
			name:    "rule 7: workflows over limit",
			content: tooManyWorkflows(),
			wantAll: []string{"workflows", "1000"},
		},
		{
			name:    "rule 7: empty workflow file",
			content: []byte("workflows:\n  job: \"\"\n"),
			wantAll: []string{"workflows[\"job\"]", "1 to"},
		},
		{
			name:    "rule 7: workflow file over 1,000 bytes",
			content: []byte("workflows:\n  job: " + strings.Repeat("w", 1001) + "\n"),
			wantAll: []string{"workflows[\"job\"]", "1000", "1001"},
		},
		{
			name:    "rule 7: control char in workflow file",
			content: []byte("workflows:\n  job: \".github/workflows/ci\\n.yaml\"\n"),
			wantAll: []string{"workflows[\"job\"]", "control"},
		},
		{
			name:    "rule 7: workflow file not a string",
			content: []byte("workflows:\n  job:\n    - a.yaml\n"),
			wantAll: []string{"cannot unmarshal"},
		},
		{
			name:    "the merge window's own check as a mapped name",
			content: []byte("checks:\n  build:\n    - merge-window\n"),
			wantAll: []string{`checks["build"]`, `"merge-window"`, "own check"},
		},
		{
			name:    "the merge bot's own check as an apps name",
			content: []byte("apps:\n  merge-bot: 5341240\n"),
			wantAll: []string{"apps", `"merge-bot"`, "own check"},
		},
		{
			name:    "the merge window's own check as a workflows name",
			content: []byte("workflows:\n  merge-window: .github/workflows/ci.yaml\n"),
			wantAll: []string{"workflows", `"merge-window"`, "own check"},
		},
		{
			name:    "the merge bot's own check as an apps name whose App id is zero",
			content: []byte("apps:\n  merge-bot: 0\n"),
			wantAll: []string{"apps", `"merge-bot"`, "own check"},
		},
		{
			name:    "the merge bot's own check as an apps name, and an empty workflow file",
			content: []byte("apps:\n  merge-bot: 1\nworkflows:\n  job: \"\"\n"),
			wantAll: []string{"apps", `"merge-bot"`, "own check"},
		},
		{
			name:    "the merge bot's own check as a mapped name that is also an old name",
			content: []byte("checks:\n  build:\n    - merge-bot\n  merge-bot:\n    - unit\n"),
			wantAll: []string{`checks["build"]`, `"merge-bot"`, "own check"},
		},
		{
			name:    "the merge window's own check as a workflows name with an empty workflow file",
			content: []byte("workflows:\n  merge-window: \"\"\n"),
			wantAll: []string{"workflows", `"merge-window"`, "own check"},
		},
		{
			name:    "Dispatch's own check as a mapped name",
			content: []byte("checks:\n  build:\n    - Dispatch verification\n"),
			wantAll: []string{`checks["build"]`, `"Dispatch verification"`, "own check"},
		},
		{
			name:    "the window's check by its other name as an apps name",
			content: []byte("apps:\n  Legion merge order: 5341305\n"),
			wantAll: []string{"apps", `"Legion merge order"`, "own check"},
		},
		{
			name:    "the Legion daemon's verdict as a workflows name",
			content: []byte("workflows:\n  legion-verdict: .github/workflows/ci.yaml\n"),
			wantAll: []string{"workflows", `"legion-verdict"`, "own check"},
		},
		{
			name:    "the old name of Dispatch's check as a mapped name",
			content: []byte("checks:\n  build:\n    - Legion verification\n"),
			wantAll: []string{`checks["build"]`, `"Legion verification"`, "own check"},
		},
		{
			name:    "status_creator with no login",
			content: []byte("status_creator:\n  id: 4242\n"),
			wantAll: []string{"status_creator", "login", "empty"},
		},
		{
			name:    "status_creator with an id of zero",
			content: []byte("status_creator:\n  login: ci-bot\n  id: 0\n"),
			wantAll: []string{"status_creator", "id", "positive"},
		},
		{
			name:    "status_creator with a negative id",
			content: []byte("status_creator:\n  login: ci-bot\n  id: -3\n"),
			wantAll: []string{"status_creator", "id", "positive"},
		},
		{
			name:    "status_creator with an unknown key",
			content: []byte("status_creator:\n  login: ci-bot\n  id: 4242\n  app_id: 15368\n"),
			wantAll: []string{"app_id", "not found"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := Parse(tc.content)
			if err == nil {
				t.Fatalf("Parse(%q) succeeded, want refusal", tc.name)
			}
			if tc.wantIs != nil && !errors.Is(err, tc.wantIs) {
				t.Fatalf("Parse(%q) error = %v, want errors.Is(_, %v)", tc.name, err, tc.wantIs)
			}
			msg := err.Error()
			for _, sub := range tc.wantAll {
				if !strings.Contains(msg, sub) {
					t.Errorf("Parse(%q) error = %q, want substring %q", tc.name, msg, sub)
				}
			}
		})
	}
}

func TestAppOf(t *testing.T) {
	t.Parallel()
	custom := int64(4242)

	cases := []struct {
		name  string
		m     Map
		check string
		want  int64
	}{
		{
			name:  "zero map falls back to GitHub Actions",
			m:     Map{},
			check: "test / unit",
			want:  GitHubActionsAppID,
		},
		{
			name:  "nil AppID falls back to GitHub Actions",
			m:     Map{Apps: map[string]int64{"CodeQL": 57789}, Checks: map[string][]string{}},
			check: "test / unit",
			want:  GitHubActionsAppID,
		},
		{
			name:  "AppID applies when name not in Apps",
			m:     Map{AppID: &custom, Apps: map[string]int64{"CodeQL": 57789}, Checks: map[string][]string{}},
			check: "test / unit",
			want:  4242,
		},
		{
			name:  "Apps entry overrides AppID",
			m:     Map{AppID: &custom, Apps: map[string]int64{"CodeQL": 57789}, Checks: map[string][]string{}},
			check: "CodeQL",
			want:  57789,
		},
		{
			name:  "Apps entry applies when AppID is nil",
			m:     Map{Apps: map[string]int64{"CodeQL": 57789}, Checks: map[string][]string{}},
			check: "CodeQL",
			want:  57789,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := tc.m.AppOf(tc.check); got != tc.want {
				t.Fatalf("AppOf(%q) = %d, want %d", tc.check, got, tc.want)
			}
		})
	}
}

func TestDecode(t *testing.T) {
	t.Parallel()
	appID := int64(15368)
	got, err := Decode(&appID, []byte(`{"CodeQL":57789}`), []byte(`{"old":["b","a"]}`), []byte(`{"b":".github/workflows/ci.yaml"}`))
	if err != nil {
		t.Fatalf("Decode failed: %v", err)
	}
	want := Map{
		AppID:     &appID,
		Apps:      map[string]int64{"CodeQL": 57789},
		Checks:    map[string][]string{"old": {"b", "a"}},
		Workflows: map[string]string{"b": ".github/workflows/ci.yaml"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Decode = %#v, want %#v", got, want)
	}

	empty, err := Decode(nil, []byte(`{}`), []byte(`{}`), []byte(`{}`))
	if err != nil {
		t.Fatalf("Decode empty failed: %v", err)
	}
	if empty.AppID != nil || empty.Apps == nil || empty.Checks == nil || empty.Workflows == nil ||
		len(empty.Apps) != 0 || len(empty.Checks) != 0 || len(empty.Workflows) != 0 {
		t.Fatalf("Decode empty = %#v, want nil AppID and non-nil empty maps", empty)
	}

	if _, err := Decode(nil, []byte(`{}`), []byte(`{}`), []byte(`["not", "an", "object"]`)); err == nil || !strings.Contains(err.Error(), "workflows") {
		t.Fatalf("Decode of workflows that are no object: err %v, want an error naming workflows", err)
	}
}

// TestRepositoryCIChecksMapParses holds this repository's own .dispatch/ci-checks.yaml
// to the same Parse rules Dispatch's architecture importer runs on it.
func TestRepositoryCIChecksMapParses(t *testing.T) {
	t.Parallel()
	path := filepath.Join("..", "..", "..", "..", "..", ".dispatch", FileName)
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	parsed, err := Parse(content)
	if err != nil {
		t.Fatalf("Parse(%s): %v", path, err)
	}
	if parsed.AppID == nil || *parsed.AppID != GitHubActionsAppID {
		t.Fatalf("AppID = %v, want %d", parsed.AppID, GitHubActionsAppID)
	}
}
