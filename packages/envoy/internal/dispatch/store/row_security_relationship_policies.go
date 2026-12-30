package store

import (
	"fmt"
	"io/fs"
	"slices"
)

const (
	sharedCatalogue   = "20261229081009_shared_catalogue"
	eventKeyFunctions = "20261229081101_event_keys_source_rule"
	issueCopyStamps   = "20261229081102_issue_copy_stamps"
	eventPolicy       = "20261229081103_repository_event_policy"
	runReadPolicy     = "20261229081104_spec_check_run_reads_policy"
)

var relationshipPolicies = tableStage{
	Step: "relationship_policy", First: "20261229081011", Other: "20261229081010", Wait: "3s",
	About:      "A request reads a row of %s where it may read what the row is about.",
	AboutOther: "A request reads a row of these tables where it may read what the row is about, and none of the server's own records.",
}

// serverOnlyRelations are the server's records of deliveries and references that no request uses. Its triggers write the
// kept counts of references as the owner, and dispatch_kept_ask_counts_v1 reads them so.
var serverOnlyRelations = []string{
	"backlink_count_epochs", "backlink_counts", "backlink_marks", "backlink_pending",
	"merge_bot_judgements", "merge_bot_marks", "merge_bot_outcome_claims", "merge_bot_staging_claims", "merge_bot_tree_claims",
	"merge_window_passes", "pull_request_texts",
}

// relationshipPolicyTables are the tables of references and deliveries that take a policy here. The others of
// relationshipRelations are views, or tables that a request still uses for the server's own work.
func relationshipPolicyTables(classes RowSecurityList) []string {
	tables := slices.DeleteFunc(slices.Clone(relationshipRelations), func(name string) bool {
		return classes[name].View || classes[name].Class == RowSecurityServer
	})
	return append(tables, serverOnlyRelations...)
}

// RowSecurityRelationshipPolicyMigrations renders the policies of the tables that store references, deliveries and what is
// known about repositories.
func RowSecurityRelationshipPolicyMigrations() ([]RowSecurityMigration, error) {
	policies := map[string]string{}
	for _, name := range relationshipPolicyTables(RowSecurityClasses) {
		policy, err := rowSecurityPolicySQL(RowSecurityClasses, name)
		if err != nil {
			return nil, err
		}
		policies[name] = policy
	}
	return RowSecurityClasses.tableMigrations(relationshipPolicies, policies)
}

const eventKeyFunctionsHeader = `-- Each function searches events as the owner and holds the policy of events in its own text. This is the policy that also
-- reads the rule of the repository that an event is about, so a request gets no event here that the table withholds.
`

const issueCopyStampsHeader = `-- Both tables repeat the project of an issue, and a request reads their rows by it. The stamp takes it from the issue, so a
-- writer that names another project cannot show a row to that project's readers.
set local lock_timeout = '500ms';
`

const eventPolicyHeader = `-- A request reads an event that copies a row about a GitHub repository where it sees the event's own project and may read
-- that row. The rule of every other event is what it was, and runs neither of the two repository functions.
set local lock_timeout = '3s';
`

const runReadPolicyHeader = `-- The refusal of a run whose repository is the default of several projects names each of them. A request reads it where it
-- sees them all. The policy takes the names from the stored words, so it needs no fill and holds for what an earlier release
-- writes.
set local lock_timeout = '3s';
`

// RowSecurityRequestMigrations renders what replaces a policy, a function or a stamp of the content stages: the functions
// that a request asks for events, the stamps of issueCopies, and the policies of events and of the refusals of runs.
func RowSecurityRequestMigrations() ([]RowSecurityMigration, error) {
	return rowSecurityRequestMigrations(migrationFiles)
}

func rowSecurityRequestMigrations(files fs.FS) ([]RowSecurityMigration, error) {
	installed, _, err := installedObjects(files, eventKeyFunctions)
	if err != nil {
		return nil, err
	}
	written, texts, err := registryObjects()
	if err != nil {
		return nil, err
	}
	asked, answers, err := renderedObjects(RowSecurityClasses, RowSecurityTextSearchSQL, RowSecurityBlockAnchorSQL, RowSecurityStatusCommentsSQL,
		RowSecurityEventKeySQL, RowSecurityKeyLookupSQL)
	if err != nil {
		return nil, err
	}
	asked = slices.DeleteFunc(asked, func(name string) bool { return slices.Contains(written, name) })
	functions, replaced := changedObjects(asked, answers, installed)
	stamps, dropped := changedObjects(written, texts, installed)
	migrations := []RowSecurityMigration{
		{Name: eventKeyFunctions, Up: eventKeyFunctionsHeader + functions, Down: replaced},
		{Name: issueCopyStamps, Up: issueCopyStampsHeader + triggersAtOnce(stamps), Down: "set local lock_timeout = '500ms';\n" + dropped},
	}
	for _, altered := range []struct {
		name, table, header string
		before              RowSecurityList
	}{{eventPolicy, "events", eventPolicyHeader, contentFinalRegistry()}, {runReadPolicy, "spec_check_run_reads", runReadPolicyHeader, contentFinalRegistry()}} {
		up, err := alterPolicySQL(RowSecurityClasses, altered.table)
		if err != nil {
			return nil, err
		}
		down, err := alterPolicySQL(altered.before, altered.table)
		if err != nil {
			return nil, err
		}
		migrations = append(migrations, RowSecurityMigration{Name: altered.name, Up: altered.header + up, Down: "set local lock_timeout = '3s';\n" + down})
	}
	return migrations, nil
}

func alterPolicySQL(classes RowSecurityList, name string) (string, error) {
	predicate, err := RowSecurityPredicate(classes, name, "", requestRowViewer)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("alter policy %s on public.%s using (%s) with check (%s);\n", RowSecurityPolicyName, name, predicate, predicate), nil
}
