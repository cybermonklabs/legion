//go:build pgdump

package api

import (
	"bytes"
	"net/url"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/texttreefill"
)

func TestARestoreOfTheRuledDatabaseServesTheSameTrees(t *testing.T) {
	// Not parallel: the process's display cache is shared by tests that count its misses.
	fixture := newTreeRuleFixture(t)
	database := fixture.database
	var serverVersion int
	if err := database.Pool.QueryRow(t.Context(), `select current_setting('server_version_num')::int`).Scan(&serverVersion); err != nil {
		t.Fatalf("read PostgreSQL's version: %v", err)
	}
	dump := requireTreeRulePGTool(t, "pg_dump", serverVersion/10000)
	restore := requireTreeRulePGTool(t, "pg_restore", serverVersion/10000)

	dir := t.TempDir()
	legacyDump := filepath.Join(dir, "before-rule.dump")
	fullDump := filepath.Join(dir, "after-rule.dump")
	cold := treeRuleCaches()
	cold(fixture.served)
	before := treeRuleBaseline(t, fixture)
	databaseURL := database.Pool.Config().ConnString()
	runTreeRulePGTool(t, dump, databaseURL, "-Fc", "--data-only", "--table=text_trees", "--file", legacyDump)
	applyTreeRule(t, database)
	runTreeRulePGTool(t, dump, databaseURL, "-Fc", "--file", fullDump)

	emptyURL := storetest.Empty(t)
	// The test login does not own extensions inherited from template1, so it cannot
	// reapply their COMMENT statements. The restore still takes all schema and data.
	runTreeRulePGTool(t, restore, emptyURL, "--exit-on-error", "--no-comments", fullDump)
	restored, err := store.Open(t.Context(), emptyURL)
	if err != nil {
		t.Fatalf("open the restored database: %v", err)
	}
	t.Cleanup(restored.Pool.Close)
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{store: restored, settle: time.Hour})
	t.Run("full database restore", func(t *testing.T) {
		cold(served)
		restoredFixture := fixture
		restoredFixture.database, restoredFixture.handler, restoredFixture.served = restored, handler, served
		compareTreeRuleReads(t, restoredFixture, before, false)
	})

	t.Run("pre-rule table restored into the ruled database", func(t *testing.T) {
		seedExec(t, database, "an empty tree table for the legacy restore", `truncate text_trees`)
		runTreeRulePGTool(t, restore, databaseURL, "--exit-on-error", legacyDump)
		documents := []string{fixture.cutDocument, fixture.keptDocument}
		for _, text := range documents {
			if _, held := storedTreeOf(t, database, text); !held {
				t.Fatalf("the pre-rule restore did not bring back the latest-mode tree of document version %q", text)
			}
		}
		cold(fixture.served)
		compareTreeRuleReads(t, fixture, before, false)

		// The first fill finished just now. Move its recorded completion past the grace period
		// so this pass drops the older parser version as well as a row past the age bound.
		version := pmdoc.DisplayTreeVersionNow()
		seedExec(t, database, "a fill finished before the grace period", `update text_tree_rebuild set done_at = now() - interval '25 hours' where version = $1`, version)
		if old := countTreeRuleRows(t, database, `where version < $1`, version); old == 0 {
			t.Fatal("the pre-rule restore did not bring back any rows below the parser version bound")
		}
		aged := pmdoc.TextSum(fixture.agedComment)
		seedExec(t, database, "a tree past the age bound", `update text_trees set created_at = now() - interval '31 days'
			where version = $1 and mode = $2 and sum = $3`, version, int16(pmdoc.DisplayBody), aged[:])
		const oldEnough = `where created_at < now() - interval '30 days'`
		if old := countTreeRuleRows(t, database, oldEnough); old != 1 {
			t.Fatalf("the restored fixture has %d aged rows, want the one aged comment", old)
		}
		texttreefill.RunOnce(t.Context(), database.Pool)
		if old := countTreeRuleRows(t, database, `where version < $1`, version); old != 0 {
			t.Errorf("the next pass left %d rows below the parser version bound", old)
		}
		if old := countTreeRuleRows(t, database, oldEnough); old != 0 {
			t.Errorf("the next pass left %d rows beyond the age bound", old)
		}
		if _, held := storedBodyTreeOf(t, database, fixture.agedComment); held {
			t.Errorf("the next pass left the aged current-parser row of %q", fixture.agedComment)
		}
		for _, text := range documents {
			if _, held := storedTreeOf(t, database, text); !held {
				t.Errorf("the next pass removed the young restored document version %q", text)
			}
		}
		cold(fixture.served)
		builds := pmdoc.DisplayTreeBuilds()
		for i, row := range fixture.reads {
			switch row.name {
			case "latest kept version", "latest kept version v2", "document at a cut v1":
				if got := row.read(t, fixture.handler); !bytes.Equal(got.tree, before[i].tree) {
					t.Errorf("%s: tree after the next pass is %s, want %s", row.name, got.tree, before[i].tree)
				}
			}
		}
		if built := pmdoc.DisplayTreeBuilds() - builds; built != 0 {
			t.Errorf("the kept-text and cut reads built %d trees instead of using the restored rows", built)
		}
		awaitBackgroundWrites(t, fixture.served)
	})
}

// countTreeRuleRows counts the rows a test predicate selects from the tree table.
func countTreeRuleRows(t *testing.T, database *store.Store, where string, args ...any) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from text_trees `+where, args...).Scan(&count); err != nil {
		t.Fatalf("count text_trees %s: %v", where, err)
	}
	return count
}

// requireTreeRulePGTool checks the binary on PATH before trusting it to copy the test database.
func requireTreeRulePGTool(t *testing.T, binary string, serverMajor int) string {
	t.Helper()
	path, err := exec.LookPath(binary)
	if err != nil {
		t.Fatalf("%s is required on PATH: %v", binary, err)
	}
	output, err := exec.CommandContext(t.Context(), path, "--version").CombinedOutput()
	if err != nil {
		t.Fatalf("%s --version: %v: %s", binary, err, output)
	}
	_, version, found := strings.Cut(string(output), "(PostgreSQL) ")
	major, _, _ := strings.Cut(strings.TrimSpace(version), ".")
	number, err := strconv.Atoi(major)
	if !found || err != nil || number < serverMajor {
		t.Fatalf("%s must be at least PostgreSQL %d: %s", binary, serverMajor, output)
	}
	return path
}

// runTreeRulePGTool runs a dump or restore against an isolated storetest database, keeping any
// password out of the command line. The libpq tools do not take pgx pool options.
func runTreeRulePGTool(t *testing.T, binary, databaseURL string, args ...string) {
	t.Helper()
	dsn, err := url.Parse(databaseURL)
	if err != nil {
		t.Fatal("cannot parse the test database URL")
	}
	params := dsn.Query()
	password := params.Get("password")
	if dsn.User != nil {
		if fromURL, ok := dsn.User.Password(); ok && password == "" {
			password = fromURL
		}
		dsn.User = url.User(dsn.User.Username())
	}
	params.Del("password")
	for key := range params {
		if strings.HasPrefix(key, "pool_") {
			params.Del(key)
		}
	}
	dsn.RawQuery = params.Encode()
	cmd := exec.CommandContext(t.Context(), binary, append([]string{"--no-password", "--dbname", dsn.String()}, args...)...)
	if password != "" {
		cmd.Env = append(cmd.Environ(), "PGPASSWORD="+password)
	}
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%s: %v: %s", filepath.Base(binary), err, output)
	}
}
