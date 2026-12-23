package main

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// TestTheBrokersStoreKeepsTheReplacesRule runs the command over a tree of the test's own, whose
// base holds one migration in each store's directory (stores). A tree that changes the statement
// of each, with the replaces line that names the base's file, makes the command exit 1: it refuses
// Dispatch's file under the statement rule, naming the token, and counts the broker's file edited
// accepting what the base records under the replaces rule. With the broker's edit alone, the
// command exits 0.
func TestTheBrokersStoreKeepsTheReplacesRule(t *testing.T) {
	// Not parallel: run reads the tree from the process's working directory, which t.Chdir sets.
	const name, baseText = "0001_first.up.sql", "create table first (id integer);\n"
	file := func(store string) string {
		t.Helper()
		for _, each := range stores {
			if each.name == store {
				return each.dir + "/" + name
			}
		}
		t.Fatalf("stores holds no store %s", store)
		return ""
	}
	root, state := repository(t, map[string]string{
		file("dispatch"): baseText,
		file("broker"):   baseText,
		file("events"):   baseText,
	})
	write := func(store, text string) {
		t.Helper()
		writeFile(t, filepath.Join(root, filepath.FromSlash(file(store))), text)
	}
	check := func(wantCode int, want ...string) {
		t.Helper()
		var stdout, stderr strings.Builder
		code := run([]string{"--base-state", state}, &stdout, &stderr)
		t.Logf("edited-migrations exited %d:\n%s%s", code, stdout.String(), stderr.String())
		if code != wantCode {
			t.Errorf("run exited %d; want %d", code, wantCode)
		}
		for _, line := range want {
			if !strings.Contains(stdout.String(), line+"\n") {
				t.Errorf("stdout = %q; want it to hold the line %q", stdout.String(), line)
			}
		}
	}

	edited := "create table first (id bigint);\n-- replaces: " + name + " sha256:" + pgmigrate.Checksum([]byte(baseText)) + "\n"
	brokerDeclared := "edited-migrations: broker: replaces rule: compared the 1 migrations the base holds: 0 unchanged, 1 edited accepting what the base records, 0 refused"
	write("dispatch", edited)
	write("broker", edited)
	check(1,
		"edited-migrations: dispatch: statement rule: compared the 1 migrations the base holds: 0 unchanged, 0 edited accepting what the base records, 1 refused",
		`edited-migrations: dispatch: statement rule: REFUSED 0001_first.up.sql changes a statement of a landed migration: its line 1 has the token "bigint" where the base's line 1 has "integer"; a database that applied the base's text keeps what that text made, while a fresh database applies this head's, and no replaces line makes the two agree: leave the file as the base has it, and write the change as a new migration`,
		brokerDeclared,
		"edited-migrations: NOT OK")

	write("dispatch", baseText)
	check(0,
		"edited-migrations: dispatch: statement rule: compared the 1 migrations the base holds: 1 unchanged, 0 edited accepting what the base records, 0 refused",
		brokerDeclared,
		"edited-migrations: ok")
}
