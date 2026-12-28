package store

import (
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/eventidtest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

var runTimeSQLRead = []struct{ migration, names, reason string }{
	{"20261225163006_open_role.up.sql", "do $$",
		"puts the names of roles, as regrole writes them, into a revoke of the membership in dispatch_app"},
	{"20261225163006_open_role.up.sql", "create function public.dispatch_equal_request_roles(",
		"puts the names of tables, sequences, routines and types, as their reg types write them, and of rights into grant, revoke and policy statements"},
	{"20261225193617_search_items_candidates.up.sql", "create function public.dispatch_search_items(",
		"runs the SELECT of dispatch_search_items_statement, made of string constants that the guard reads and index names from a closed list"},
	{"20261225193617_search_items_candidates.up.sql", "create function public.dispatch_search_condition_words(",
		"runs that SELECT for one fixed mode, inside a constant SELECT of two of its columns"},
	{"20261226131600_graph_view_login_access.up.sql", "pg_get_viewdef('public.graph_edges'::regclass, true)",
		"creates the view graph_edges again from its own definition, which the guard reads where a migration creates it, and a constant condition"},
	{"20261227064953_text_tree_partition_access.up.sql", "do $partitions$",
		"puts the regclass names of the partitions of text_trees, and a quoted comment, into row security, policy, revoke and comment statements"},
	{"20261227084500_block_pointer_schema_targets.up.sql", "do $kept_reader$",
		"creates dispatch_kept_ask_counts_v1 again from its own definition, which the guard reads where a migration creates it, with one constant for another"},
	{"20261227150000_search_builtin_candidates.up.sql", "create function public.dispatch_search_builtin_candidates(",
		"runs that SELECT for one fixed mode, inside a constant SELECT that scores its rows and calls no sequence function"},
}

func runTimeSQLReadAs(path string, finding eventidtest.Finding) string {
	for _, read := range runTimeSQLRead {
		if finding.Name == "execute" && path == "migrations/"+read.migration && strings.Contains(finding.Statement, read.names) {
			return read.names
		}
	}
	return ""
}

// migrationEventIDOffences reads a whole migration with PostgreSQL's parser. Each offence names the
// migration and the line of the call, or of the statement that holds it (a routine's body, an
// EXECUTE the parser reads), with that statement's text. A sequence call that draws no event id
// (eventidtest.Finding.Safe: store.LatestEventID's pg_catalog.currval read, a nextval or setval of
// one plain literal naming another sequence) is no offence.
func migrationEventIDOffences(path, sql string) (offences, listed []string) {
	analysis, err := eventidtest.Analyze(sql)
	if err != nil {
		return []string{path + ": cannot parse SQL: " + err.Error()}, nil
	}
	for _, finding := range analysis.Findings {
		at := fmt.Sprintf("%s:%d: ", path, 1+strings.Count(sql[:min(max(finding.Location, 0), len(sql))], "\n"))
		switch finding.Kind {
		case eventidtest.SequenceCall:
			if finding.Safe {
				continue
			}
			offences = append(offences, at+"calls "+finding.Name+" outside the broker's event insert path: "+finding.Statement)
		case eventidtest.SequenceFunctionNamed:
			offences = append(offences, at+"names "+finding.Name+", where no call shows the sequence it draws from: "+finding.Statement)
		case eventidtest.TextReadingSetting:
			offences = append(offences, at+"may set a setting under which PostgreSQL reads SQL text otherwise than this guard ("+finding.Name+"): "+finding.Statement)
		case eventidtest.SequenceAlter:
			offences = append(offences, at+"may change the events id sequence or default ("+finding.Name+"): "+finding.Statement)
		case eventidtest.DynamicSQL:
			if names := runTimeSQLReadAs(path, finding); names != "" {
				listed = append(listed, names)
				continue
			}
			offences = append(offences, at+"runs SQL a static guard cannot read ("+finding.Name+"): "+finding.Statement)
		default:
			offences = append(offences, at+string(finding.Kind)+": "+finding.Statement)
		}
	}
	return offences, listed
}

// TestNoMigrationDrawsAnEventIDOutsideTheInsertDefault refuses, in each embedded migration the
// store runs, an up file, what events/horizon.go's coverage statement lists for it. pgmigrate keeps
// a down file only as the text of a rollback an operator runs by hand and applies none, so a down
// file is review's, as the statement says. A baseline is left out, as the statement says too: the
// store runs it only where the version table records nothing, and the files it covers, which this
// guard reads, built what it holds.
// A migration can define a function, view or trigger that draws an id before an event writer holds
// RowExclusiveLock on events, so each migration is parsed whole, with the routine bodies and
// constant query strings eventidtest.Analyze reads.
func TestNoMigrationDrawsAnEventIDOutsideTheInsertDefault(t *testing.T) {
	t.Parallel()
	var offences, listed []string
	read := 0
	if err := fs.WalkDir(migrationFiles, "migrations", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !strings.HasSuffix(path, ".up.sql") {
			return err
		}
		data, err := migrationFiles.ReadFile(path)
		if err != nil {
			return err
		}
		if pgmigrate.IsBaselineText(string(data)) {
			return nil
		}
		read++
		found, passed := migrationEventIDOffences(path, string(data))
		offences, listed = append(offences, found...), append(listed, passed...)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if read == 0 {
		t.Fatal("read no migration: this guard would pass by seeing nothing")
	}
	if len(offences) > 0 {
		t.Fatalf("a migration draws an event id or runs unreadable SQL:\n\t%s\n"+
			"Let the insert's default draw every event id (events.Broker.Append): the safe horizon dates a "+
			"writer by the RowExclusiveLock its insert takes before the default draws (events/horizon.go), "+
			"and an id drawn any other way is held where the lock table cannot show it. Change a setting only "+
			"by its literal name, and never %s: this guard reads SQL text under PostgreSQL's default settings.",
			strings.Join(offences, "\n\t"), textReadingSettingNames())
	}
	for _, statement := range runTimeSQLRead {
		if !slices.Contains(listed, statement.names) {
			t.Errorf("runTimeSQLRead names %q of %s, which passes this guard without it", statement.names, statement.migration)
			continue
		}
		t.Logf("%s %s", statement.names, statement.reason)
	}
	t.Logf("read %d migration files", read)
}

// textReadingSettingNames lists eventidtest.TextReadingSettings as a sentence does: "a, b or c".
func textReadingSettingNames() string {
	names := eventidtest.TextReadingSettings
	return strings.Join(names[:len(names)-1], ", ") + " or " + names[len(names)-1]
}
