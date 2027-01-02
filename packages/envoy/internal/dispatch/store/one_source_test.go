package store_test

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	columnDerived   = "derived"
	columnOnlyHere  = "only here"
	columnRowAccess = "row access"
	columnGiven     = "given"
	columnGoes      = "goes"
	columnLater     = "later"
)

const columnClassMeanings = `
"derived": it repeats a fact of the graph, and the database fills and checks it, so its derivation returns it.
"given": it repeats a fact of the graph and its derivation returns it, but the database does not check it yet.
"goes": it repeats a fact of the graph, no read needs it, and a later release drops it.
"later": it repeats a fact of the graph, and no change has decided it yet.
"row access": the row's protection computes it.
"only here": the graph does not have it.`

type columnsOfTable struct {
	derivation string
	columns    map[string]string
}

func statedColumns() map[string]columnsOfTable {
	return map[string]columnsOfTable{
		"asks": {derivation: "ask_copies", columns: map[string]string{
			columnOnlyHere:  "id issue_key question options multiple urgency edited_at kind approval block_id search handed_back_reply_id written_version asked_of asked_of_by asked_of_at turn node_kind node_address",
			columnDerived:   "author created_at artifact_id block_artifact_id anchor",
			columnGiven:     "state",
			columnLater:     "answer resolution",
			columnRowAccess: "project_key",
		}},
		"comments": {derivation: "comment_copies", columns: map[string]string{
			columnOnlyHere: "id issue_key body reply_to resolved suggestion ask_id search resolved_by resolved_at edited_at turn written_version replies_to_block answers node_kind node_address deleted_at deleted_by replies_to_quote replies_to_occurrence " +
				"direct_session_id broadcast_id broadcast_position moved answer_target note check_in_id check_in_due_at",
			columnDerived: "author created_at artifact_id anchor",
			columnRowAccess: "project_key owner parties target_project_keys target_owner_required target_parties copied_project_keys copied_owner_required copied_parties " +
				"writer_project writer_person writer_recorded writer_decides writer_project_known writer_origin recipient_project recipient_person recipient_decided",
		}},
		"ask_followers": {columns: map[string]string{
			columnOnlyHere:  "node_kind node_address",
			columnLater:     "ask_id session_id since",
			columnRowAccess: "project_key",
		}},
		"going_requests": {derivation: "going_request_copies", columns: map[string]string{
			columnOnlyHere: "id cancelled_at asked_by",
			columnDerived:  "author project",
			columnGoes:     "words created_at ends_at card_person",
			columnRowAccess: "project_key owner parties target_project_keys target_owner_required target_parties copied_project_keys copied_owner_required copied_parties " +
				"writer_project writer_person writer_recorded writer_decides writer_project_known writer_origin recipient_project",
		}},
		"going_events": {columns: map[string]string{
			columnGoes:      "request_id sequence name data created_at",
			columnRowAccess: "project_key owner parties target_project_keys target_owner_required target_parties copied_project_keys copied_owner_required copied_parties",
		}},
		"going_runs": {derivation: "going_run_copies", columns: map[string]string{
			columnOnlyHere: "id words context issues finished_at continues level mode state stop_reason shape lease_token lease_owner lease_ends_at budget_used kills kind line client " +
				"caller_kind caller_id first_step_at first_text_at asked_by",
			columnDerived: "author_login created_at conversation_id",
			columnRowAccess: "project_key owner parties target_project_keys target_owner_required target_parties copied_project_keys copied_owner_required copied_parties " +
				"writer_project writer_person writer_recorded writer_decides writer_project_known writer_origin recipient_project",
		}},
	}
}

type columnsRead struct {
	Columns, Protected, Derived []string
}

func columnProblems(stated map[string]columnsOfTable, read map[string]columnsRead) []string {
	var problems []string
	for _, table := range slices.Sorted(maps.Keys(stated)) {
		classes := map[string]string{}
		for class, columns := range stated[table].columns {
			for column := range strings.FieldsSeq(columns) {
				if other, twice := classes[column]; twice {
					problems = append(problems, fmt.Sprintf("%s.%s is stated %q and %q: state one", table, column, other, class))
				}
				classes[column] = class
			}
		}
		of := func(class string) []string {
			columns := strings.Fields(stated[table].columns[class])
			slices.Sort(columns)
			return columns
		}
		for _, column := range read[table].Columns {
			if classes[column] == "" {
				problems = append(problems, fmt.Sprintf("%s.%s has no class in statedColumns. A copy of a fact that nobody checks can differ from the graph. "+
					"State what it is:%s", table, column, columnClassMeanings))
			}
		}
		for _, column := range slices.Sorted(maps.Keys(classes)) {
			if !slices.Contains(read[table].Columns, column) {
				problems = append(problems, fmt.Sprintf("statedColumns names %s.%s, which the table does not have", table, column))
			}
		}
		if got, want := of(columnRowAccess), read[table].Protected; !slices.Equal(got, want) {
			problems = append(problems, fmt.Sprintf("%s has the row access columns %v in statedColumns, and its zz_row_security_stamp sets %v", table, got, want))
		}
		if got, want := append(of(columnDerived), of(columnGiven)...), read[table].Derived; !slices.Equal(slices.Sorted(slices.Values(got)), want) {
			problems = append(problems, fmt.Sprintf("%s has the derived and given columns %v in statedColumns, and its derivation returns %v", table, got, want))
		}
	}
	return problems
}

func TestEachCopiedColumn(t *testing.T) {
	t.Parallel()
	database := store.OpenLatestMigratedTestStore(t)
	stated := statedColumns()
	read := map[string]columnsRead{}
	for table, of := range stated {
		rows, err := database.Pool.Query(t.Context(), `
			select array(select attname::text from pg_attribute where attrelid = $1::text::regclass and attnum > 0 and not attisdropped order by 1),
				array(select distinct set_column[1] from pg_trigger t join pg_proc p on p.oid = t.tgfoid,
						regexp_matches(p.prosrc, '\mnew\.([a-z_]+) := ', 'g') set_column
					where t.tgrelid = $1::text::regclass and t.tgname = 'zz_row_security_stamp' order by 1),
				array(select case argument.name when 'anchor_artifact_id' then 'anchor' else argument.name end
					from pg_proc p, unnest(p.proargnames, p.proargmodes) argument (name, mode)
					where p.proname = $2 and argument.mode = 't' order by 1)`, table, of.derivation)
		if err != nil {
			t.Fatalf("read the columns of %s: %v", table, err)
		}
		if read[table], err = pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[columnsRead]); err != nil {
			t.Fatalf("read the columns of %s: %v", table, err)
		}
	}
	for _, problem := range columnProblems(stated, read) {
		t.Error(problem)
	}

	for _, control := range []struct {
		name, table, class, columns, want string
	}{
		{"a new column", "asks", columnLater, "answer", "asks.resolution has no class"},
		{"a column that is gone", "ask_followers", columnOnlyHere, "node_kind node_address note", "names ask_followers.note, which the table does not have"},
		{"a copy that no derivation returns", "going_requests", columnDerived, "author project cancelled_at", "its derivation returns [author project]"},
		{"a protection column of another class", "asks", columnRowAccess, "", "its zz_row_security_stamp sets [project_key]"},
	} {
		changed := statedColumns()
		changed[control.table].columns[control.class] = control.columns
		problems := columnProblems(changed, read)
		if !slices.ContainsFunc(problems, func(problem string) bool { return strings.Contains(problem, control.want) }) {
			t.Errorf("control, %s: the problems are %q, want one with %q", control.name, problems, control.want)
		}
	}
}
