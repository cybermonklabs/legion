package cijobs

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestDispatchCreatesMissingPartsAndStateFromStructuredMetadata(t *testing.T) {
	t.Parallel()
	for _, replace := range []bool{false, true} {
		t.Run(map[bool]string{false: "first part", true: "first state"}[replace], func(t *testing.T) {
			name := "ci-raw-1-00001.tar.gz"
			if replace {
				name = StateName("1")
			}
			var commands []Command
			d := DispatchUploader{Issue: "ISSUE-1", Run: func(_ context.Context, c Command) Output {
				commands = append(commands, c)
				switch c.Args[0] {
				case "api":
					return Output{Stdout: []byte(`[{"name":"spec.md","slug":"spec","kind":"doc","versions":[{"number":1}]}]`)}
				case "artifact":
					return Output{}
				default:
					// This is the actual read/doc-read refusal shape, not a machine-readable code.
					return Output{ExitCode: 1, Err: errors.New("exit 1"), Stderr: []byte(`document "ci-raw-1-00001-tar-gz" not found by slug; this issue's documents: spec (spec.md), plan-md (plan.md)`)}
				}
			}}
			if err := d.Put(t.Context(), name, "/synthetic/part", replace); err != nil {
				t.Fatal(err)
			}
			want := [][]string{{"api", "--path", "/api/v1/issues/ISSUE-1/artifacts"}, {"artifact", "--issue", "ISSUE-1", "--name", name, "--path", "/synthetic/part"}}
			if !reflect.DeepEqual(commandArguments(commands), want) {
				t.Fatalf("first upload commands=%q, want %q", commandArguments(commands), want)
			}
		})
	}
}

func TestDispatchReplacesStateUsingTheNewestFileVersionToken(t *testing.T) {
	t.Parallel()
	for _, token := range []string{"sha256:" + strings.Repeat("a", 64), ""} {
		t.Run(map[bool]string{false: "standing token", true: "no stored token"}[token == ""], func(t *testing.T) {
			var commands []Command
			d := DispatchUploader{Issue: "ISSUE-1", Run: func(_ context.Context, c Command) Output {
				commands = append(commands, c)
				if c.Args[0] == "api" {
					return Output{Stdout: []byte(`[{"name":"state.json","slug":"state-json-2","kind":"file","versions":[{"number":7,"token":"` + token + `"},{"number":2,"token":"sha256:older"}]}]`)}
				}
				if c.Args[0] == "artifact" {
					return Output{}
				}
				return Output{ExitCode: 1, Stderr: []byte("human-readable document output must not determine upload preconditions")}
			}}
			if err := d.Put(t.Context(), "state.json", "/synthetic/state.json", true); err != nil {
				t.Fatal(err)
			}
			want := []string{"artifact", "--issue", "ISSUE-1", "--name", "state.json", "--path", "/synthetic/state.json", "--force"}
			if token != "" {
				want = append(want, "--precondition-json", `{"document":"`+token+`"}`)
			}
			if len(commands) != 2 || !reflect.DeepEqual(commands[1].Args, want) {
				t.Fatalf("replacement commands=%q, want %q", commandArguments(commands), want)
			}
		})
	}
}

func TestDispatchDownloadsTheVersionAndSlugNamedByMetadata(t *testing.T) {
	t.Parallel()
	var commands []Command
	d := DispatchUploader{Issue: "ISSUE-1", Run: func(_ context.Context, c Command) Output {
		commands = append(commands, c)
		if reflect.DeepEqual(c.Args, []string{"api", "--path", "/api/v1/issues/ISSUE-1/artifacts"}) {
			return Output{Stdout: []byte(`[{"name":"part.tar.gz","slug":"part-tar-gz-2","kind":"file","versions":[{"number":9},{"number":3}]}]`)}
		}
		if reflect.DeepEqual(c.Args, []string{"api", "--path", "/api/v1/issues/ISSUE-1/artifacts/part-tar-gz-2/versions/9"}) {
			return Output{Stdout: []byte("saved bytes")}
		}
		return Output{ExitCode: 1, Stderr: []byte("unexpected prose read or guessed artifact address")}
	}}
	raw, err := d.Get(t.Context(), "part.tar.gz")
	if err != nil || string(raw) != "saved bytes" || len(commands) != 2 {
		t.Fatalf("download=%q err=%v commands=%q", raw, err, commandArguments(commands))
	}
}

func TestDispatchMetadataErrorsAreNeverArtifactAbsence(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, response string
		code           int
	}{
		{"wrong issue", "ISSUE_NOT_FOUND: unknown issue", 1},
		{"access", "UNAUTHENTICATED", 1},
		{"network", "connection refused", 1},
		{"unrelated missing marker", "ARTIFACT_NOT_FOUND in an API refusal", 1},
		{"malformed metadata", "not JSON", 0},
		{"null metadata", "null", 0},
		{"incomplete metadata", "[{}]", 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			writes := 0
			d := DispatchUploader{Issue: "ISSUE-1", Run: func(_ context.Context, c Command) Output {
				if c.Args[0] == "artifact" {
					writes++
				}
				return Output{ExitCode: row.code, Stdout: []byte(row.response), Stderr: []byte(row.response)}
			}}
			if _, err := d.Get(t.Context(), "state.json"); err == nil || errors.Is(err, os.ErrNotExist) {
				t.Fatalf("metadata error became absence: %v", err)
			}
			if err := d.Put(t.Context(), "state.json", "/synthetic/state.json", true); err == nil || errors.Is(err, os.ErrNotExist) || writes != 0 {
				t.Fatalf("metadata error permitted creation: writes=%d err=%v", writes, err)
			}
		})
	}
}

func TestDispatchChecksTheIssueBeforeTreatingAnEmptyListAsAbsence(t *testing.T) {
	t.Parallel()
	for _, exists := range []bool{false, true} {
		t.Run(map[bool]string{false: "unknown issue", true: "empty issue"}[exists], func(t *testing.T) {
			d := DispatchUploader{Issue: "ISSUE-1", Run: func(_ context.Context, c Command) Output {
				if reflect.DeepEqual(c.Args, []string{"api", "--path", "/api/v1/issues/ISSUE-1/artifacts"}) {
					return Output{Stdout: []byte(`[]`)}
				}
				if reflect.DeepEqual(c.Args, []string{"api", "--path", "/api/v1/issues/ISSUE-1"}) && exists {
					return Output{Stdout: []byte(`{"key":"ISSUE-1"}`)}
				}
				return Output{ExitCode: 1, Stderr: []byte("ISSUE_NOT_FOUND: unknown issue")}
			}}
			_, err := d.Get(t.Context(), "state.json")
			if err == nil || errors.Is(err, os.ErrNotExist) != exists {
				t.Fatalf("issue existence=%t, artifact error=%v", exists, err)
			}
		})
	}
}

func TestDispatchMetadataRetryStillVerifiesExistingPartBytes(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "part.tar.gz")
	if err := os.WriteFile(path, []byte("same bytes"), 0600); err != nil {
		t.Fatal(err)
	}
	writes := 0
	d := DispatchUploader{Issue: "ISSUE-1", Run: func(_ context.Context, c Command) Output {
		if c.Args[0] == "artifact" {
			writes++
		}
		if strings.HasSuffix(c.Args[len(c.Args)-1], "/artifacts") {
			return Output{Stdout: []byte(`[{"name":"part.tar.gz","slug":"part-tar-gz","kind":"file","versions":[{"number":1}]}]`)}
		}
		if strings.HasSuffix(c.Args[len(c.Args)-1], "/versions/1") {
			return Output{Stdout: []byte("same bytes")}
		}
		return Output{ExitCode: 1, Stderr: []byte("unexpected command")}
	}}
	if err := d.Put(t.Context(), "part.tar.gz", path, false); err != nil || writes != 0 {
		t.Fatalf("retry replaced confirmed bytes: writes=%d err=%v", writes, err)
	}
	if err := os.WriteFile(path, []byte("different bytes"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := d.Put(t.Context(), "part.tar.gz", path, false); err == nil || writes != 0 {
		t.Fatalf("retry replaced different bytes: writes=%d err=%v", writes, err)
	}
}
