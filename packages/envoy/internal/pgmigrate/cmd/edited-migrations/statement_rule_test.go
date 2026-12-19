package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/fixtureenv"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// isolateGit takes every GIT_ variable out of the process's environment and names no
// configuration file (fixtureenv.Unset, t.Setenv), so that neither the test's own git nor run's
// reads the repository or the settings of the machine it runs on. It changes the process's
// environment, so a test that calls it does not run in parallel.
func isolateGit(t *testing.T) {
	t.Helper()
	var gitVariables []string
	for _, variable := range os.Environ() {
		if name, _, _ := strings.Cut(variable, "="); strings.HasPrefix(name, "GIT_") {
			gitVariables = append(gitVariables, name)
		}
	}
	fixtureenv.Unset(t, gitVariables...)
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
}

// runGit runs git with args in repository, a directory the test made, as an author of the test's
// own, with no hook and no signing, and answers its output with the space around it trimmed.
func runGit(t *testing.T, repository string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=ACME", "-c", "user.email=ci@example.com",
		"-c", "core.hooksPath=" + os.DevNull, "-c", "commit.gpgsign=false"}, args...)...)
	cmd.Dir = repository
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

// writeMigration writes text as the file name of the directory stores gives store, in repository.
func writeMigration(t *testing.T, repository, store, name, text string) {
	t.Helper()
	for _, each := range stores {
		if each.name == store {
			dir := filepath.Join(repository, filepath.FromSlash(each.dir))
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
				t.Fatal(err)
			}
			return
		}
	}
	t.Fatalf("stores holds no store %s", store)
}

type editRefusal struct {
	file, noAdvice string
	facts          []string
}

type editOutcome struct {
	unchanged, declared int
	refused             []editRefusal
	unloaded            []string
}

// checkRun requires the exit verdict, each store's numeric result and each refusal's file,
// line and SQL identifiers. It does not pin the diagnostic's explanatory prose.
func checkRun(t *testing.T, repository, base string, wantCode int, outcomes map[string]editOutcome) {
	t.Helper()
	var stdout, stderr strings.Builder
	code := run([]string{"--base", base}, &stdout, &stderr)
	t.Logf("edited-migrations exited %d:\n%s%s", code, stdout.String(), stderr.String())
	if code != wantCode {
		t.Errorf("run exited %d; want %d", code, wantCode)
	}
	for _, store := range stores {
		want, ok := outcomes[store.name]
		if !ok {
			t.Fatalf("the case holds no outcome of the store %s", store.name)
		}
		check, err := checkStore(repository, base, store.name, store.dir, store.former, store.rule)
		prefix := "edited-migrations: " + store.name + ": "
		if len(want.unloaded) > 0 {
			if err == nil {
				t.Error("the invalid tree loaded")
			}
			for _, fact := range append([]string{prefix, store.dir}, want.unloaded...) {
				if !strings.Contains(stderr.String(), fact) {
					t.Errorf("stderr = %q; want %q", stderr.String(), fact)
				}
			}
			if strings.Contains(stdout.String(), prefix) {
				t.Errorf("stdout = %q; the refused tree must not be compared", stdout.String())
			}
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		if check.Compared != want.unchanged+want.declared+len(want.refused) || check.Unchanged != want.unchanged || check.Declared != want.declared || len(check.Refusals) != len(want.refused) {
			t.Errorf("%s: compared %d, unchanged %d, declared %d, refused %d; want unchanged %d, declared %d, refused %d", store.name,
				check.Compared, check.Unchanged, check.Declared, len(check.Refusals), want.unchanged, want.declared, len(want.refused))
		}
		prefix += store.rule.String() + ": "
		if !strings.Contains(stdout.String(), prefix) {
			t.Errorf("stdout = %q; want store and rule %q", stdout.String(), prefix)
		}
		var refusals []string
		for line := range strings.SplitSeq(stdout.String(), "\n") {
			if refusal, ok := strings.CutPrefix(line, prefix+"REFUSED "); ok {
				refusals = append(refusals, refusal)
			}
		}
		if len(refusals) != len(want.refused) {
			t.Errorf("%s printed %d refusals; want %d", store.name, len(refusals), len(want.refused))
			continue
		}
		for i, refusal := range want.refused {
			if !strings.HasPrefix(refusals[i], refusal.file+" ") {
				t.Errorf("refusal = %q; want file %s", refusals[i], refusal.file)
			}
			for _, fact := range refusal.facts {
				if !strings.Contains(refusals[i], fact) {
					t.Errorf("refusal = %q; want %q", refusals[i], fact)
				}
			}
			if refusal.noAdvice != "" && strings.Contains(refusals[i], refusal.noAdvice) {
				t.Errorf("refusal = %q; must not advise the invalid directive %q", refusals[i], refusal.noAdvice)
			}
			if strings.Contains(refusals[i], "-- replaces:") {
				t.Errorf("refusal = %q; a replaces line cannot repair a changed statement or supersedes directive", refusals[i])
			}
		}
	}
	if stderr.Len() != 0 {
		t.Errorf("stderr = %q; want no load error", stderr.String())
	}
	verdict := "edited-migrations: ok\n"
	if wantCode != 0 {
		verdict = "edited-migrations: NOT OK\n"
	}
	if !strings.HasSuffix(stdout.String(), verdict) {
		t.Errorf("stdout = %q; want verdict %q", stdout.String(), verdict)
	}
}

// TestTheBrokersStoreKeepsTheReplacesRule runs the command over a repository of the test's own,
// whose base commit holds one migration in each store's directory (stores). A tree that changes the
// statement of each, with the replaces line that names the base's file, makes the command exit 1:
// it refuses Dispatch's file under the statement rule, naming the token and the supersedes line
// that replaces a landed migration a database must not run, and counts the broker's file edited
// accepting what the base records under the replaces rule. With the broker's edit alone, the
// command exits 0.
func TestTheBrokersStoreKeepsTheReplacesRule(t *testing.T) {
	// Not parallel: run finds the repository from the process's working directory, which t.Chdir
	// sets, and the test takes every GIT_ variable out of the process's environment and names no
	// configuration file (isolateGit), so that neither its own git nor run's reads the repository
	// or the settings of the machine it runs on.
	isolateGit(t)
	repository := t.TempDir()
	const name, baseText = "0001_first.up.sql", "create table first (id integer);\n"
	runGit(t, repository, "init", "-q")
	writeMigration(t, repository, "dispatch", name, baseText)
	writeMigration(t, repository, "broker", name, baseText)
	runGit(t, repository, "add", "-A")
	runGit(t, repository, "commit", "-q", "-m", "base")
	base := runGit(t, repository, "rev-parse", "HEAD")
	t.Chdir(repository)

	baseIdentity := (pgmigrate.Identity{Name: name, Checksum: pgmigrate.Checksum([]byte(baseText))}).String()
	edited := "create table first (id bigint);\n-- replaces: " + baseIdentity + "\n"
	writeMigration(t, repository, "dispatch", name, edited)
	writeMigration(t, repository, "broker", name, edited)
	checkRun(t, repository, base, 1, map[string]editOutcome{
		"dispatch": {refused: []editRefusal{{file: name, facts: []string{"line 1", `"bigint"`, `"integer"`, "-- pgmigrate:supersedes " + baseIdentity}}}},
		"broker":   {declared: 1},
	})

	writeMigration(t, repository, "dispatch", name, baseText)
	checkRun(t, repository, base, 0, map[string]editOutcome{
		"dispatch": {unchanged: 1},
		"broker":   {declared: 1},
	})
}
