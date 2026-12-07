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

// checkRun runs the command with --base base, from the process's working directory, and requires
// its exit code and all it prints: the lines of its standard output, in order, each ending in a
// line break, and its standard error.
func checkRun(t *testing.T, base string, wantCode int, wantStdout []string, wantStderr string) {
	t.Helper()
	var stdout, stderr strings.Builder
	code := run([]string{"--base", base}, &stdout, &stderr)
	t.Logf("edited-migrations exited %d:\n%s%s", code, stdout.String(), stderr.String())
	if code != wantCode {
		t.Errorf("run exited %d; want %d", code, wantCode)
	}
	var want strings.Builder
	for _, line := range wantStdout {
		want.WriteString(line + "\n")
	}
	if stdout.String() != want.String() {
		t.Errorf("stdout = %q; want %q", stdout.String(), want.String())
	}
	if stderr.String() != wantStderr {
		t.Errorf("stderr = %q; want %q", stderr.String(), wantStderr)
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

	baseIdentity := name + " sha256:" + pgmigrate.Checksum([]byte(baseText))
	edited := "create table first (id bigint);\n-- replaces: " + baseIdentity + "\n"
	brokerDeclared := "edited-migrations: broker: replaces rule: compared the 1 migrations the base holds: 0 unchanged, 1 edited accepting what the base records, 0 refused"
	writeMigration(t, repository, "dispatch", name, edited)
	writeMigration(t, repository, "broker", name, edited)
	checkRun(t, base, 1, []string{
		"edited-migrations: dispatch: statement rule: compared the 1 migrations the base holds: 0 unchanged, 0 edited accepting what the base records, 1 refused",
		`edited-migrations: dispatch: statement rule: REFUSED 0001_first.up.sql changes a statement of a landed migration: its line 1 has the token "bigint" where the base's line 1 has "integer"; a database that applied the base's text keeps what that text made, while a fresh database applies this head's, and no replaces line makes the two agree: leave the file as the base has it, and write the change as a new migration; where a database must not run the base's text, give the new migration the line -- pgmigrate:supersedes ` + baseIdentity + `: a database that has not applied the base's text then skips it, while one that applied it keeps what it made, so the new migration's text must hold on both`,
		brokerDeclared,
		"edited-migrations: NOT OK",
	}, "")

	writeMigration(t, repository, "dispatch", name, baseText)
	checkRun(t, base, 0, []string{
		"edited-migrations: dispatch: statement rule: compared the 1 migrations the base holds: 1 unchanged, 0 edited accepting what the base records, 0 refused",
		brokerDeclared,
		"edited-migrations: ok",
	}, "")
}
