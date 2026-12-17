package cichecks

import (
	"bytes"
	"errors"
	"fmt"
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
			want: Map{Apps: map[string]int64{}},
		},
		{
			name: "comments and whitespace only",
			yaml: "# A repository with no overrides yet.\n\n  # Another comment.\n",
			want: Map{Apps: map[string]int64{}},
		},
		{
			name: "app_id only",
			yaml: "# The CI App of this repository.\napp_id: 15368\n",
			want: Map{AppID: &app15368, Apps: map[string]int64{}},
		},
		{
			name: "status_creator only",
			yaml: "status_creator:\n  login: ci-bot\n  id: 4242\n",
			want: Map{Apps: map[string]int64{}, StatusCreator: &StatusCreator{Login: "ci-bot", ID: 4242}},
		},
		{
			name: "every member",
			yaml: "" +
				"app_id: 999\n" +
				"apps:\n" +
				"  CodeQL: 57789\n" +
				"  security / scan: 42\n" +
				"status_creator: {login: Widgets-CI, id: 7001}\n",
			want: Map{
				AppID: &app999,
				Apps: map[string]int64{
					"CodeQL":          57789,
					"security / scan": 42,
				},
				StatusCreator: &StatusCreator{Login: "Widgets-CI", ID: 7001},
			},
		},
		{
			name: "null members",
			yaml: "app_id: null\napps: null\nstatus_creator: null\n",
			want: Map{Apps: map[string]int64{}},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := Parse([]byte(tc.yaml))
			if err != nil {
				t.Fatalf("Parse(%q) failed: %v", tc.name, err)
			}
			if got.Apps == nil {
				t.Fatalf("Parse(%q) returned a nil Apps map", tc.name)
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
	for idx := range MaxApps {
		fmt.Fprintf(&appsBuf, "  app-%03d: %d\n", idx, idx+1)
	}
	parsedApps, err := Parse(appsBuf.Bytes())
	if err != nil {
		t.Fatalf("Parse with %d apps failed: %v", MaxApps, err)
	}
	if len(parsedApps.Apps) != MaxApps {
		t.Fatalf("len(Apps) = %d, want %d", len(parsedApps.Apps), MaxApps)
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
		for idx := range MaxApps + 1 {
			fmt.Fprintf(&buf, "  app-%03d: %d\n", idx, idx+1)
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
			name:    "over 1 MiB",
			content: append([]byte("app_id: 15368\n# "), bytes.Repeat([]byte("a"), MaxFileSize)...),
			wantAll: []string{Path, "limit"},
			wantIs:  notes.ErrFileTooLarge,
		},
		{
			name:    "unknown top-level member",
			content: []byte("app_id: 15368\nextra_field: 1\n"),
			wantAll: []string{"extra_field"},
		},
		{
			name:    "a checks member",
			content: []byte("checks:\n  old / job:\n    - new / job\n"),
			wantAll: []string{"checks"},
		},
		{
			name:    "a workflows member",
			content: []byte("workflows:\n  test / test: .github/workflows/ci.yaml\n"),
			wantAll: []string{"workflows"},
		},
		{
			name:    "duplicate top-level key",
			content: []byte("app_id: 15368\napp_id: 99\n"),
			wantAll: []string{"app_id", "already defined"},
		},
		{
			name:    "duplicate key in apps",
			content: []byte("apps:\n  CodeQL: 57789\n  CodeQL: 57790\n"),
			wantAll: []string{"CodeQL", "already defined"},
		},
		{
			name:    "multiple YAML documents",
			content: []byte("app_id: 15368\n---\napp_id: 99\n"),
			wantAll: []string{"document"},
		},
		{
			name:    "non-mapping root",
			content: []byte("- not-a-map\n"),
			wantAll: []string{"cannot unmarshal"},
		},
		{
			name:    "app_id zero",
			content: []byte("app_id: 0\n"),
			wantAll: []string{"app_id", "positive"},
		},
		{
			name:    "app_id negative",
			content: []byte("app_id: -7\n"),
			wantAll: []string{"app_id", "positive"},
		},
		{
			name:    "app_id string",
			content: []byte("app_id: \"15368\"\n"),
			wantAll: []string{"cannot unmarshal"},
		},
		{
			name:    "apps entry zero",
			content: []byte("apps:\n  CodeQL: 0\n"),
			wantAll: []string{"CodeQL", "positive"},
		},
		{
			name:    "apps entry negative",
			content: []byte("apps:\n  CodeQL: -1\n"),
			wantAll: []string{"CodeQL", "positive"},
		},
		{
			name:    "apps over limit",
			content: tooManyApps(),
			wantAll: []string{"apps", fmt.Sprintf("%d", MaxApps)},
		},
		{
			name:    "empty name in apps",
			content: []byte("apps:\n  \"\": 57789\n"),
			wantAll: []string{"apps", "empty"},
		},
		{
			name:    "control char in apps name",
			content: []byte("apps:\n  \"bad\\tname\": 57789\n"),
			wantAll: []string{"bad\\tname", "control"},
		},
		{
			name:    "invalid UTF-8 bytes",
			content: []byte("app_id: 15368\n# \xff\xfe\n"),
			wantAll: []string{"UTF-8"},
		},
		{
			name:    "status_creator with an empty login",
			content: []byte("status_creator:\n  login: \"\"\n  id: 4242\n"),
			wantAll: []string{"status_creator", "login", "empty"},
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
			name:    "status_creator with no id",
			content: []byte("status_creator:\n  login: ci-bot\n"),
			wantAll: []string{"status_creator", "id", "positive"},
		},
		{
			name:    "status_creator with a string id",
			content: []byte("status_creator:\n  login: ci-bot\n  id: \"4242\"\n"),
			wantAll: []string{"cannot unmarshal"},
		},
		{
			name:    "status_creator with an unknown key",
			content: []byte("status_creator:\n  login: ci-bot\n  id: 4242\n  app_id: 15368\n"),
			wantAll: []string{"app_id", "not found"},
		},
		{
			name:    "status_creator that is not a mapping",
			content: []byte("status_creator: ci-bot\n"),
			wantAll: []string{"cannot unmarshal"},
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
			m:     Map{Apps: map[string]int64{"CodeQL": 57789}},
			check: "test / unit",
			want:  GitHubActionsAppID,
		},
		{
			name:  "AppID applies when name not in Apps",
			m:     Map{AppID: &custom, Apps: map[string]int64{"CodeQL": 57789}},
			check: "test / unit",
			want:  4242,
		},
		{
			name:  "Apps entry overrides AppID",
			m:     Map{AppID: &custom, Apps: map[string]int64{"CodeQL": 57789}},
			check: "CodeQL",
			want:  57789,
		},
		{
			name:  "Apps entry applies when AppID is nil",
			m:     Map{Apps: map[string]int64{"CodeQL": 57789}},
			check: "CodeQL",
			want:  57789,
		},
		{
			name:  "Apps names compare exactly",
			m:     Map{AppID: &custom, Apps: map[string]int64{"CodeQL": 57789}},
			check: "codeql",
			want:  4242,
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

func TestTrustsStatusCreator(t *testing.T) {
	t.Parallel()
	trusting := Map{StatusCreator: &StatusCreator{Login: "Widgets-CI", ID: 7001}}

	cases := []struct {
		name  string
		m     Map
		login string
		id    int64
		want  bool
	}{
		{name: "the named login and id", m: trusting, login: "Widgets-CI", id: 7001, want: true},
		{name: "the login in another case", m: trusting, login: "widgets-ci", id: 7001, want: true},
		{name: "the login with another id", m: trusting, login: "Widgets-CI", id: 7002},
		{name: "another login with the id", m: trusting, login: "widgets-bot", id: 7001},
		{name: "the login with no id", m: trusting, login: "Widgets-CI", id: 0},
		{name: "no login and no id", m: trusting, login: "", id: 0},
		{name: "a map that names no creator", m: Map{}, login: "Widgets-CI", id: 7001},
		{
			name:  "a creator whose id is zero",
			m:     Map{StatusCreator: &StatusCreator{Login: "Widgets-CI"}},
			login: "Widgets-CI",
			id:    0,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := tc.m.TrustsStatusCreator(tc.login, tc.id); got != tc.want {
				t.Fatalf("TrustsStatusCreator(%q, %d) = %t, want %t", tc.login, tc.id, got, tc.want)
			}
		})
	}
}
