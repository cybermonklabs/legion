package tools

//ci:reads .sqruff TestIntegrationSqruff lints with the root configuration under ../../../..

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/tools/quality/internal/diag"
	"github.com/sjawhar/legion/tools/quality/internal/run"
	"github.com/sjawhar/legion/tools/quality/internal/testgit"
)

// The captured outputs under testdata/sqruff were made with sqruff 0.44.0's image,
// ghcr.io/quarylabs/sqruff@sha256:15cd95b80257f7561f3382c8d08333de5992ec99ddfb0d079f51e630bfef3639,
// whose digest SqruffImage's copy holds, as
//
//	docker run --rm -v <tree>:/repo -v <cfg>:/cfg -w /repo <image> \
//	  --ignore-local-config --config /cfg/.sqruff lint --parsing-errors --format json -- <files>
//
// in a tree holding the files, where <cfg> holds a copy of the root .sqruff; each test names its
// tree, its files and the exit status.

// sqruffCaptured reads one captured output of testdata/sqruff.
func sqruffCaptured(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "sqruff", name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// sqruffUnreadable fails the test unless err is a *run.Unreadable whose reason holds each of want.
func sqruffUnreadable(t *testing.T, err error, want ...string) {
	t.Helper()
	var unreadable *run.Unreadable
	if !errors.As(err, &unreadable) {
		t.Fatalf("err = %v, want *run.Unreadable", err)
	}
	for _, w := range want {
		if !strings.Contains(unreadable.Reason, w) {
			t.Errorf("reason %q does not hold %q", unreadable.Reason, w)
		}
	}
}

func TestSqruffParsesItsJSON(t *testing.T) {
	// limit.json: the tree holds limit.sql, `select id from issues limit 1 offset 2;`; the files
	// are limit.sql; exit 1.
	got, err := sqruffParse(output{Stdout: sqruffCaptured(t, "limit.json"), Exit: 1}, []string{"limit.sql"})
	if err != nil {
		t.Fatal(err)
	}
	want := []diag.Finding{{Tool: "sqruff", Rule: "AM09", Path: "limit.sql", Line: 1, Message: "LIMIT/OFFSET without ORDER BY."}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("sqruffParse = %+v, want %+v", got, want)
	}
}

func TestSqruffUnparsableSectionIsUnreadable(t *testing.T) {
	// issue_plans.json: the tree is this repository at the branch's base; the file is
	// packages/daemon/internal/store/migrations/20261117034837_issue_plans.up.sql; exit 1.
	const migration = "packages/daemon/internal/store/migrations/20261117034837_issue_plans.up.sql"
	_, err := sqruffParse(output{Stdout: sqruffCaptured(t, "issue_plans.json"), Exit: 1}, []string{migration})
	sqruffUnreadable(t, err, "Unparsable section", migration+":77")
}

func TestSqruffParseAndLexErrorsAreUnreadable(t *testing.T) {
	// bracket_and_lex.json: the tree holds bracket.sql, `select {{ id from issues;`, and lex.sql,
	// `select id from issues where a = 1 § ¤;`; the files are bracket.sql and lex.sql; exit 1.
	// The unmatched bracket is a parse error with no "Unparsable section" beside it.
	_, err := sqruffParse(output{Stdout: sqruffCaptured(t, "bracket_and_lex.json"), Exit: 1}, []string{"bracket.sql", "lex.sql"})
	sqruffUnreadable(t, err,
		"bracket.sql:1 Couldn't find closing bracket for opening bracket.",
		"lex.sql:1 Unable to lex characters",
		"lex.sql:1 Unparsable section")

	// templater.json: sqruff gives a templater's error the code TMP. Captured with the copy, over
	// t.sql (`select id from issues where id = :missing;`), with a configuration of dialect
	// postgres, `templater = placeholder` and `param_style = nosuchstyle`; exit 1:
	//   docker run --rm --mount type=bind,src=<dir>,dst=/repo -w /repo <SqruffImage> \
	//     --ignore-local-config --config /repo/bad-style.sqruff lint --parsing-errors --format json -- t.sql
	templater, err := os.ReadFile(filepath.Join("testdata", "sqruff", "templater.json"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = sqruffParse(output{Stdout: templater, Exit: 1}, []string{"t.sql"})
	sqruffUnreadable(t, err, "Unknown param_style 'nosuchstyle'")
}

func TestSqruffFileAbsentFromItsOutputIsUnreadable(t *testing.T) {
	// phase_entry_default_limit.json: the tree is this repository at the branch's base, but <cfg>
	// holds only `[sqruff]` and `dialect = postgres`, so the default size limit of 20,000 bytes
	// applies; the file is packages/daemon/internal/store/migrations/20261111225552_phase_entry.up.sql
	// (22,344 bytes); exit 0 and the output `{}`.
	const migration = "packages/daemon/internal/store/migrations/20261111225552_phase_entry.up.sql"
	_, err := sqruffParse(output{Stdout: sqruffCaptured(t, "phase_entry_default_limit.json"), Exit: 0}, []string{migration})
	sqruffUnreadable(t, err, migration, "left out of sqruff's output")
}

func TestSqruffExit2IsUnreadable(t *testing.T) {
	// unknown_option.stderr: the standard error of the command with `--no-such-option` before
	// `--`; the tree holds limit.sql; the files are limit.sql; exit 2 and no standard output.
	_, err := sqruffParse(output{Stderr: sqruffCaptured(t, "unknown_option.stderr"), Exit: 2}, []string{"limit.sql"})
	sqruffUnreadable(t, err, "exited 2", "unexpected argument '--no-such-option' found")
}

func TestSqruffOutputThatDoesNotParseIsUnreadable(t *testing.T) {
	_, err := sqruffParse(output{Stdout: []byte("== [limit.sql] FAIL\n"), Exit: 1}, []string{"limit.sql"})
	sqruffUnreadable(t, err, "does not parse")
}

func TestSqruffAlwaysPassesParsingErrors(t *testing.T) {
	// Without --parsing-errors, sqruff lints a statement it cannot parse as clean.
	// alter_without_parsing_errors.json: the tree holds alter.sql,
	// `alter index issues_search set (fastupdate = off);`; the command without --parsing-errors;
	// the files are alter.sql; exit 0 and the output {"alter.sql":[]}.
	got, err := sqruffParse(output{Stdout: sqruffCaptured(t, "alter_without_parsing_errors.json"), Exit: 0}, []string{"alter.sql"})
	if err != nil || len(got) != 0 {
		t.Fatalf("the output without --parsing-errors read as %+v, %v; want no finding and no error", got, err)
	}
	// alter.json: the same tree and file with --parsing-errors; exit 1.
	_, err = sqruffParse(output{Stdout: sqruffCaptured(t, "alter.json"), Exit: 1}, []string{"alter.sql"})
	sqruffUnreadable(t, err, "alter.sql:1 Unparsable section")

	for _, docker := range []bool{true, false} {
		_, args := sqruffCommand(docker, SqruffImage, "/tree", "/cfg-copy/.sqruff", []string{"alter.sql"})
		lint := sqruffIndex(args, "lint")
		if lint < 0 || sqruffIndex(args[lint:], "--parsing-errors") < 0 {
			t.Errorf("docker %v: the arguments %q do not pass --parsing-errors to lint", docker, args)
		}
	}
}

func TestSqruffPathWithGlobCharactersIsLiteral(t *testing.T) {
	files := []string{"a[1] b.sql", "ä.sql", "-a.sql"}
	for _, docker := range []bool{true, false} {
		_, args := sqruffCommand(docker, SqruffImage, "/tree", "/cfg-copy/.sqruff", files)
		want := append([]string{"--"}, files...)
		if len(args) < len(want) || !reflect.DeepEqual(args[len(args)-len(want):], want) {
			t.Errorf("docker %v: the arguments %q do not end with -- and then each path as one argument", docker, args)
		}
	}
	// literal_paths.json: the tree holds `a[1] b.sql`, `ä.sql` and `-a.sql`, each
	// `select id from issues limit 1 offset 2;`, and `a1 b.sql`, which the glob a[1] b.sql would
	// match, `alter index issues_search set (fastupdate = off);`; the files are `a[1] b.sql`,
	// `ä.sql` and `-a.sql`; exit 1. Each path finds AM09, not a1 b.sql's Unparsable section.
	got, err := sqruffParse(output{Stdout: sqruffCaptured(t, "literal_paths.json"), Exit: 1}, files)
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, f := range got {
		if f.Rule != "AM09" {
			t.Errorf("finding %+v, want AM09", f)
		}
		paths = append(paths, f.Path)
	}
	if want := []string{"-a.sql", "a[1] b.sql", "ä.sql"}; !reflect.DeepEqual(paths, want) {
		t.Fatalf("paths %q, want %q", paths, want)
	}
}

func TestSqruffCommandRunsTheImageOrTheBinary(t *testing.T) {
	name, args := sqruffCommand(true, SqruffImage, "/tree", "/cfg-copy/.sqruff", []string{"db/a.sql"})
	want := []string{"run", "--rm", "--mount", "type=bind,src=/tree,dst=/repo", "--mount", "type=bind,src=/cfg-copy,dst=/cfg", "-w", "/repo", SqruffImage,
		"--ignore-local-config", "--config", "/cfg/.sqruff", "lint", "--parsing-errors", "--format", "json", "--", "db/a.sql"}
	if name != "docker" || !reflect.DeepEqual(args, want) {
		t.Errorf("docker: %s %q, want docker %q", name, args, want)
	}
	name, args = sqruffCommand(false, SqruffImage, "/tree", "/cfg-copy/.sqruff", []string{"db/a.sql"})
	want = []string{"--ignore-local-config", "--config", "/cfg-copy/.sqruff", "lint", "--parsing-errors", "--format", "json", "--", "db/a.sql"}
	if name != "sqruff" || !reflect.DeepEqual(args, want) {
		t.Errorf("binary: %s %q, want sqruff %q", name, args, want)
	}

	name, args = sqruffVersionCommand(true, SqruffImage)
	if want := []string{"run", "--rm", SqruffImage, "--version"}; name != "docker" || !reflect.DeepEqual(args, want) {
		t.Errorf("docker version: %s %q, want docker %q", name, args, want)
	}
	name, args = sqruffVersionCommand(false, SqruffImage)
	if want := []string{"--version"}; name != "sqruff" || !reflect.DeepEqual(args, want) {
		t.Errorf("binary version: %s %q, want sqruff %q", name, args, want)
	}
}

func TestSqruffVersionIsItsVersionLine(t *testing.T) {
	// version.txt: docker run --rm <image> --version; exit 0.
	got, err := sqruffVersion(output{Stdout: sqruffCaptured(t, "version.txt")})
	if err != nil || got != SqruffVersion {
		t.Fatalf("sqruffVersion = %q, %v; want %q", got, err, SqruffVersion)
	}
	_, err = sqruffVersion(output{Stderr: []byte("docker: Error response from daemon: manifest unknown\n"), Exit: 125})
	sqruffUnreadable(t, err, "exited 125", "manifest unknown")
}

func TestSqruffMissingConfigurationIsUnreadable(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "config", "base", ".sqruff")
	env := run.Env{Config: func(string) string { return missing }}
	_, err := NewSqruff().Run(context.Background(), env, run.Side{Name: "head", Root: t.TempDir(), Files: []string{"a.sql"}}, run.Plan{})
	sqruffUnreadable(t, err, ".sqruff")
	if _, statErr := os.Stat(filepath.Dir(missing)); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("the configuration's directory %s exists after the run (%v); docker would make it as root", filepath.Dir(missing), statErr)
	}
}

func TestSqruffReadsTheSQLClassAndItsConfiguration(t *testing.T) {
	tool := NewSqruff()
	if tool.Name() != "sqruff" || tool.Pin() != SqruffVersion || SqruffVersion != "0.44.0" {
		t.Errorf("Name %q, Pin %q, want sqruff and 0.44.0", tool.Name(), tool.Pin())
	}
	if !reflect.DeepEqual(tool.Classes(), []string{"sql"}) || len(tool.Triggers()) != 0 || !reflect.DeepEqual(tool.Configs(), []string{".sqruff"}) {
		t.Errorf("Classes %q, Triggers %q, Configs %q; want [sql], none, [.sqruff]", tool.Classes(), tool.Triggers(), tool.Configs())
	}
	plan, err := tool.Plan(context.Background(), run.Env{}, []string{"a.sql"}, []string{"a.sql"}, false)
	if err != nil || plan.Units != nil || plan.Whole {
		t.Errorf("Plan = %+v, %v; want no units, a per-file tool", plan, err)
	}
}

// sqruffIndex is the index of the first element of list equal to s, or -1.
func sqruffIndex(list []string, s string) int {
	for i, v := range list {
		if v == s {
			return i
		}
	}
	return -1
}

// sqruffRequireTool is requireTools for sqruff, which runs through docker or as its binary: it
// skips unless QUALITY_REQUIRE_TOOLS=1, and there fails when neither is on PATH, naming both.
func sqruffRequireTool(t *testing.T) {
	t.Helper()
	requireTools(t)
	if !onPath("docker") && !onPath("sqruff") {
		t.Fatal("QUALITY_REQUIRE_TOOLS=1 and neither docker nor sqruff is on PATH")
	}
}

func TestIntegrationSqruff(t *testing.T) {
	sqruffRequireTool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Minute)
	defer cancel()

	// The root .sqruff, copied where Env.Config puts the base's copy.
	rootConfig, err := os.ReadFile(filepath.Join("..", "..", "..", "..", ".sqruff"))
	if err != nil {
		t.Fatal(err)
	}
	temp := t.TempDir()
	config := filepath.Join(temp, "config", "base", ".sqruff")
	if err := os.MkdirAll(filepath.Dir(config), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config, rootConfig, 0o644); err != nil {
		t.Fatal(err)
	}

	files := []string{"db/q.sql"}
	repo := testgit.Init(t, map[string]string{"db/q.sql": "select id from issues order by id limit 1 offset 2;\n"})
	base := testgit.Git(t, repo, "rev-parse", "HEAD")
	baseRoot := filepath.Join(t.TempDir(), "base")
	testgit.Git(t, repo, "worktree", "add", "-q", "--detach", baseRoot, base)
	head := testgit.Commit(t, repo, map[string]string{"db/q.sql": "select id from issues limit 1 offset 2;\n"}, nil, "plant AM09")

	env := run.Env{
		Repo: repo, BaseRoot: baseRoot, HeadRoot: repo, Base: base, Head: head,
		Temp: temp, Cache: t.TempDir(),
		Config:   func(string) string { return config },
		ClassOf:  func(string, string) string { return "sql" },
		Deadline: 6 * time.Minute,
	}
	tool := NewSqruff()
	plan, err := tool.Plan(ctx, env, files, files, false)
	if err != nil {
		t.Fatal(err)
	}
	baseResult, err := tool.Run(ctx, env, run.Side{Name: "base", Root: baseRoot, Files: files}, plan)
	if err != nil {
		t.Fatalf("base: %v", err)
	}
	headResult, err := tool.Run(ctx, env, run.Side{Name: "head", Root: repo, Files: files}, plan)
	if err != nil {
		t.Fatalf("head: %v", err)
	}
	for _, r := range []run.Result{baseResult, headResult} {
		if r.Version != "0.44.0" || r.Inputs != 1 {
			t.Errorf("Version %q, Inputs %d; want 0.44.0 and 1", r.Version, r.Inputs)
		}
	}
	if len(baseResult.Findings) != 0 {
		t.Errorf("base findings %+v, want none", baseResult.Findings)
	}
	want := []diag.Finding{{Tool: "sqruff", Rule: "AM09", Path: "db/q.sql", Line: 1, Message: "LIMIT/OFFSET without ORDER BY."}}
	if !reflect.DeepEqual(headResult.Findings, want) {
		t.Fatalf("head findings %+v, want exactly %+v", headResult.Findings, want)
	}
}
