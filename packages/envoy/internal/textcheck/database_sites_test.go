package textcheck

import (
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// databaseSitesExempt names the functions whose database sites record no span, by file and
// function, each with the variable its test skips unless set: a test that runs only where a
// person sets that variable by hand runs in no measured job. variableNamers fails the exemption
// once a workflow, a script or a package's file names the variable, since a job could then run
// the test.
var databaseSitesExempt = map[string]exemptSite{
	"internal/dispatch/store/storetest/pool_hold_test.go TestATestsAdminStatementEndsByTheConnectEndWhileDropsHoldThePool": {
		variable: "STORETEST_POOL_HOLD",
		reason: "it holds the admin pool's logins for most of its binary's run, so it skips unless STORETEST_POOL_HOLD " +
			"is set and runs only by hand, alone, under a short -timeout; its creates are no part of any job's cost",
	},
}

// siteDelegates are the functions that run one database site for their callers, by their
// package's directory relative to packages/envoy and their name, each with the kind of that site:
// a closed list, which no rule extends. Each call of one, in any Go file of the module, through the
// file's import of its package under any name or bare inside the package, and wherever its value
// goes, is a site of the calling function's, which records a span of that kind for each call, from
// before it takes the admin connection the call runs on to the call's error. A listed function
// holds exactly one site and starts no span, so each call is timed once; an entry that names no
// function of the module, or one that no file calls, fails as an exemption no function uses does.
var siteDelegates = map[string]string{
	// Drop tries its drop again until its context ends, on a connection its caller hands it:
	// databaseOn's cleanup, the broker storetest's sweep of unfinished builds and testdb's tests.
	"internal/testpg/testdb.Drop": "drop",
}

// Every database a Go file of this module creates is timed: a string literal that opens a
// database's creation is a site, and the function holding it records a testdbcost.Start span of
// kind "create" for each such site it holds, so a function that makes two databases records two
// spans. A function whose body only returns a statement built from such a literal is a builder
// (storetest's cloneStatement), and each call of it is a site of its caller's, but for one whose
// value a statement binds or the code reads as text, where a literal is no site either. Each call
// of a function siteDelegates lists is a site of its caller's too. The check reads every Go file
// of the module, tests included, so a new helper written without its span, or an edit that drops
// one, fails here naming its file and function, with no database needed.
func TestEveryCreatedDatabaseIsRecorded(t *testing.T) {
	t.Parallel()
	requireRecorded(t, "create")
}

// Every database a Go file of this module drops is timed, as TestEveryCreatedDatabaseIsRecorded
// holds its creations: a literal that opens a drop of a database is a site, recorded by a span of
// kind "drop", and so is each call of testdb.Drop (siteDelegates).
func TestEveryDroppedDatabaseIsRecorded(t *testing.T) {
	t.Parallel()
	requireRecorded(t, "drop")
}

// Every database a Go file of this module renames is timed: a concatenation, or a literal, that
// opens an alter of a database and names rename is a site, recorded by a span of kind "rename"
// (the broker storetest's template, renamed once it is whole).
func TestEveryRenamedDatabaseIsRecorded(t *testing.T) {
	t.Parallel()
	requireRecorded(t, "rename")
}

// requireRecorded fails t naming each function under packages/envoy whose sites of kind record
// fewer spans of it than they number, each exemption no function uses, each function siteDelegates
// lists for kind that breaks its listing or that the module does not declare or call, and each
// exempt function of that kind whose variable a file of the repository names.
func requireRecorded(t *testing.T, kind string) {
	t.Helper()
	inventory, err := databaseWork()
	if err != nil {
		t.Fatalf("read the module's Go files: %v", err)
	}
	offences := slices.Clone(inventory.unrecorded[kind])
	for _, key := range inventory.exemptUsed[kind] {
		exempt := databaseSitesExempt[key]
		file, _, _ := strings.Cut(key, " ")
		source, err := os.ReadFile(filepath.Join("../..", file))
		if err != nil {
			t.Fatalf("read the exempt site's file: %v", err)
		}
		if !strings.Contains(string(source), `"`+exempt.variable+`"`) {
			offences = append(offences, key+": exempt for the variable "+exempt.variable+", which its file no longer names; the exemption holds only while the test skips unless it is set")
		}
		for _, namer := range variableNamers(t, exempt.variable) {
			offences = append(offences, key+": exempt because no workflow or script sets "+exempt.variable+", but "+namer+" names it; record the test's spans")
		}
	}
	if len(offences) > 0 {
		t.Fatalf("%d functions %s a database and record no span for each:\n\t%s\n"+
			"time each with testdbcost.Start(t, %q, <key>, testdbcost.DB(name)) before its admin connection and End after its last statement (packages/envoy/testdbcost)",
			len(offences), kind, strings.Join(offences, "\n\t"), kind)
	}
}

// variableNamers are the files that could set variable for a job: each file under the
// repository's .github (../../../../.github), and each .sh, .py and .ts file and package.json
// under its packages (../../..), node_modules and dot directories passed over, that names it.
func variableNamers(t *testing.T, variable string) []string {
	t.Helper()
	var namers []string
	read := func(at string) {
		source, err := os.ReadFile(at)
		if err != nil {
			t.Fatalf("read %s: %v", at, err)
		}
		if strings.Contains(string(source), variable) {
			namers = append(namers, filepath.ToSlash(at))
		}
	}
	walk := func(root string, keep func(name string) bool) {
		err := filepath.WalkDir(root, func(at string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() {
				if name := entry.Name(); at != root && (name == "node_modules" || strings.HasPrefix(name, ".")) {
					return filepath.SkipDir
				}
				return nil
			}
			if entry.Type().IsRegular() && keep(entry.Name()) {
				read(at)
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", root, err)
		}
	}
	walk("../../../../.github", func(string) bool { return true })
	walk("../../..", func(name string) bool {
		return name == "package.json" || strings.HasSuffix(name, ".sh") || strings.HasSuffix(name, ".py") || strings.HasSuffix(name, ".ts")
	})
	slices.Sort(namers)
	return namers
}

func (w *workWalk) statementExempt(f *funcFacts) bool {
	_, exempt := w.exempt.sites[f.key()]
	return exempt
}

func (w *workWalk) statementDelegate(f *funcFacts) string { return f.delegate }
