package store

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

// beforeSessionUseRegistry renders the stages below sessionUseRules, whose published text must not change.
var beforeSessionUseRegistry RowSecurityList

func init() {
	beforeSessionUseRegistry = cloneRowSecurityClasses(RowSecurityClasses)
	configureSessionUse(RowSecurityClasses)
}

var priorityOfEvent = copiedRowOf(rowOf("priority_nodes", "t.type = 'priority.updated' and p.kind = 'priority' and p.id = t.payload ->> 'id'"))

const issueVerificationDocument = "the document is the Verification document of the row's issue, and a file of a session never has that role"

func configureSessionUse(classes RowSecurityList) {
	for name, words := range map[string][]string{"asks": {"question", "options"}, "comments": {"body", "suggestion"}} {
		table := classes[name]
		table.WordColumns = words
		classes[name] = table
	}
	for _, name := range []string{"check_results", "check_state_sets", "check_states"} {
		table := classes[name]
		table.HomeOnly = issueVerificationDocument
		classes[name] = table
	}
	posts := classes["going_request_posts"]
	for _, edge := range slices.Clone(posts.Targets) {
		if edge.Table == "comments" && !edge.Second {
			posts.Targets = append(posts.Targets, secondProjectOf(edge))
		}
	}
	classes["going_request_posts"] = posts
	events := classes["events"]
	events.Parents = append(slices.Clone(events.Parents), priorityOfEvent)
	classes["events"] = events
	classes.followSessionUse()
}

func (l RowSecurityList) followSessionUse() {
	for changed := true; changed; {
		changed = false
		for _, name := range slices.Sorted(maps.Keys(l)) {
			table := l[name]
			if name == "agent_sessions" || !table.installed() || len(table.CustomKeyColumns) != 0 {
				continue
			}
			targets := slices.Clone(table.Targets)
			for _, edge := range table.edges() {
				if table.HomeOnly == "" && !edge.Second && l[edge.Table].Undecided && !givesSecondOf(targets, edge) {
					targets = append(targets, secondProjectOf(edge))
				}
			}
			undecided := len(table.SessionOrigins) != 0 ||
				slices.ContainsFunc(targets, func(edge RowSecurityParent) bool { return edge.Second && l[edge.Table].Undecided })
			if !undecided || table.Undecided && len(targets) == len(table.Targets) {
				continue
			}
			if !table.EachTarget {
				table.EachTarget, table.NeverUnfilled = true, true
			}
			table.Undecided, table.Targets = true, targets
			l[name], changed = table, true
		}
	}
}

func givesSecondOf(targets []RowSecurityParent, edge RowSecurityParent) bool {
	return slices.ContainsFunc(targets, func(held RowSecurityParent) bool {
		return held.Second && held.Copy == edge.Copy && held.Table == edge.Table && held.On == edge.On
	})
}

func (l RowSecurityList) sessionUseSteps(parent string) []propagationStep {
	if !l[parent].passesKeys() {
		return nil
	}
	return slices.DeleteFunc(l.propagationSteps(parent, activePropagationTables(l)), func(step propagationStep) bool {
		return !step.above && l[parent].FixedKeys != ""
	})
}

// session_use_propagation names a queued row by its primary key.
func (l RowSecurityList) boundsPropagation(name string) bool {
	return l[name].Undecided && len(sessionUseRowKeys(name)) != 0 && len(l.sessionUseSteps(name)) != 0
}

const (
	sessionUseWalks   = "nullif(current_setting('dispatch.session_use_project', true), '') is not null"
	sessionUseRepairs = "coalesce(current_setting('dispatch.session_use_repair', true), '') = 'on'"
	sessionUseBounded = "coalesce(current_setting('dispatch.session_use_bounded', true), '') = 'on'"

	sessionUseStampVariables = "  session_use_recopied boolean := false; session_use_marked boolean := false; session_use_rewritten boolean := false; session_use_written boolean := false;\n"
)

// A stamp's write of its own keys changes no words, so those columns are not among them.
func (l RowSecurityList) sessionUseWords(name string) ([]string, error) {
	table := l[name]
	columns, err := table.ownOriginColumns()
	if err != nil {
		return nil, err
	}
	stamped := []string{"writer_origin", "writer_decides", "recipient_decided", "owner", table.KeyColumn(), table.PartiesColumn()}
	columns = slices.DeleteFunc(append(columns, table.WordColumns...), func(column string) bool { return slices.Contains(stamped, column) })
	slices.Sort(columns)
	return slices.Compact(columns), nil
}

func (l RowSecurityList) sessionOriginsOfRowSQL(name string) (string, error) {
	row, err := l.sessionOriginRowSQL(name, "t")
	return "public." + name + "_session_origins(" + row + ", '{}'::text[])", err
}

// The stamp judges after it has read the copied keys: a row that copied a mark then waits by a line of its own, whatever
// becomes of the row that it copied.
func (l RowSecurityList) sessionUseStampSQL(name string) (string, error) {
	words, err := l.sessionUseWords(name)
	if err != nil {
		return "", err
	}
	origins, err := l.sessionOriginsOfRowSQL(name)
	if err != nil {
		return "", err
	}
	writer := ""
	if table := l[name]; table.Writer && !table.TargetOnly {
		writer = "  if tg_op = 'INSERT' or replacing or was_unfilled then t.writer_origin := recorded_writer.writer_origin; end if;\n"
	}
	return fmt.Sprintf(`session_use_marked := exists (select from unnest(new.copied_project_keys) held(target) where public.session_use_undecided(held.target));
session_use_rewritten := tg_op = 'UPDATE' and (replacing or %[1]s);
session_use_written := tg_op = 'INSERT' or session_use_rewritten or copy_replacing
  or session_use_recopied and session_use_marked and not (%[2]s) and not (%[3]s);
if session_use_marked or %[2]s or %[3]s or session_use_written and public.session_use_judging() then
%[4]s  new.copied_project_keys := public.session_use_judged('%[5]s', %[6]s, new.copied_project_keys,
    coalesce((select jsonb_agg(to_jsonb(origin)) from %[7]s origin), '[]'::jsonb), session_use_written, session_use_rewritten);
end if;
t := new;
`, changedColumns(words), sessionUseWalks, sessionUseRepairs, writer, name, sessionUseRowKeySQL(name, "new"), origins), nil
}

// Only the walk and the waiting job set sessionUseBounded: a request must reach every dependant before it commits.
// PostgreSQL locks each table that a condition names, whatever the condition's first half says, so the count has an if
// of its own.
func leaveToQueueSQL(parent string, steps []propagationStep) string {
	reached := make([]string, len(steps))
	for index, step := range steps {
		row, source := "t", "p"
		if step.above {
			row, source = "p", "t"
		}
		reached[index] = fmt.Sprintf("select 1 from public.%s %s, (select (new).*) %s where %s", step.table, row, source, step.on)
	}
	return fmt.Sprintf(`  if %s then
    if (select count(*) from (%s limit %d) reached) > %d then
      insert into public.session_use_propagation (source_table, row_key) values ('%s', %s)
        on conflict (source_table, row_key) do update set child_table = null, after_key = null;
      return null;
    end if;
  end if;
`, sessionUseBounded, strings.Join(reached, "\n    union all "), sessionUsePropagationRows+1, sessionUsePropagationRows, parent, sessionUseRowKeySQL(parent, "new"))
}

const (
	sessionUseRules     = "20261229110500_session_use_rules"
	sessionUseFunctions = "20261229113000_session_use_functions"
	sessionUseStamps    = "20261229113001_session_use_stamps"

	sessionUseRulesHeader = "-- The rules that say whether a session's uses are known, and what an entry with its words shows until then.\n"

	sessionUseStampsHeader = `-- An entry with words of a session shows a mark until the uses of that session are known. Each entry that takes keys from
-- it takes the mark too.
set local lock_timeout = '500ms';
`
)

var (
	sessionUseColumns = tableStage{
		Step: "session_use_columns", First: "20261229111100", Other: "20261229111000", Wait: "3s",
		About:      "%s stores the projects of the sessions whose words its rows hold. No row is rewritten, and an earlier build writes none of them.",
		AboutOther: "These tables store the projects of the sessions whose words their rows hold. No row is rewritten, and an earlier build writes none of them.",
	}
	sessionUsePolicies = tableStage{
		Step: "session_use_policy", First: "20261229112100", Other: "20261229112000", Wait: "3s",
		About:      "A request reads a row of %s where it sees the projects of each session whose words the row holds, or where the row waits for a session of the reader's own.",
		AboutOther: "A request reads a row of these tables where it sees the projects of each session whose words the row holds, or where the row waits for a session of the reader's own.",
	}
)

// RowSecuritySessionUseMigrations renders, in installation order, the rules, the columns, the policies and the stamps by
// which a row waits for the sessions whose words it holds. Each Down restores what its Up replaced.
func RowSecuritySessionUseMigrations() ([]RowSecurityMigration, error) {
	up, down, policies, before := map[string]string{}, map[string]string{}, map[string]string{}, map[string]string{}
	for name, table := range RowSecurityClasses {
		if !table.Undecided {
			continue
		}
		up[name], down[name] = sessionUseColumnsSQL(name)
		var err error
		if policies[name], before[name], err = sessionUsePoliciesSQL(name); err != nil {
			return nil, err
		}
	}
	columns, err := RowSecurityClasses.reversedTableMigrations(sessionUseColumns, up, down)
	if err != nil {
		return nil, err
	}
	reads, err := RowSecurityClasses.reversedTableMigrations(sessionUsePolicies, policies, before)
	if err != nil {
		return nil, err
	}
	stamps, err := sessionUseStampMigrations()
	if err != nil {
		return nil, err
	}
	rules := RowSecurityMigration{Name: sessionUseRules, Up: sessionUseRulesHeader + sessionUseRulesSQL, Down: sessionUseRulesDownSQL}
	return slices.Concat([]RowSecurityMigration{rules}, columns, reads, stamps), nil
}

// The defaults say that a stored row takes no project, so the columns need no fill.
func sessionUseColumnsSQL(name string) (up, down string) {
	held := rowSecurityStoredColumns(beforeSessionUseRegistry, name)
	var added, dropped, readable []string
	for _, column := range rowSecurityStoredColumns(RowSecurityClasses, name) {
		if slices.Contains(held, column) {
			continue
		}
		quoted, empty := pgx.Identifier{column.Name}.Sanitize(), "'{}'"
		if column.Type == "boolean" {
			empty = "false"
		}
		added = append(added, "add column "+quoted+" "+column.Type+" not null default "+empty)
		dropped = append(dropped, "drop column "+quoted)
		readable = append(readable, quoted)
	}
	if len(added) == 0 {
		return "", ""
	}
	relation := pgx.Identifier{"public", name}.Sanitize()
	return "alter table " + relation + " " + strings.Join(added, ", ") + ";\n" +
			readerColumnGrantsSQL("    grant select ("+strings.Join(readable, ", ")+") on "+relation+" to dispatch_reader;\n"),
		"alter table " + relation + " " + strings.Join(dropped, ", ") + ";\n"
}

func sessionUsePoliciesSQL(name string) (up, down string, err error) {
	after, err := rowSecurityPolicies(RowSecurityClasses, name)
	if err != nil {
		return "", "", err
	}
	before, err := rowSecurityPolicies(beforeSessionUseRegistry, name)
	if err != nil {
		return "", "", err
	}
	altered := func(policy RowSecurityPolicy) string {
		sql := "alter policy " + policy.Name + " on " + pgx.Identifier{"public", name}.Sanitize() + " using (" + policy.Using + ")"
		if policy.WithCheck != "" {
			sql += " with check (" + policy.WithCheck + ")"
		}
		return sql + ";\n"
	}
	for index, policy := range after {
		if held := before[index]; policy.Using != held.Using || policy.WithCheck != held.WithCheck {
			up, down = up+altered(policy), down+altered(held)
		}
	}
	return up, down, nil
}

const searchTermsFunction = "function public.dispatch_search_items_terms(tid[], text, jsonb)"

// searchTermsSQL is the installed text of dispatch_search_items_terms, which writes the rule of search_items out, with
// the rule that classes give.
func searchTermsSQL(classes RowSecurityList, installed string) (string, error) {
	held, err := RowSecuritySourcePredicate(beforeSessionUseRegistry, "search_items", "s", requestRowViewer)
	if err != nil {
		return "", err
	}
	if strings.Count(installed, held) != 1 {
		return "", fmt.Errorf("row security: %s does not hold the rule of search_items once", searchTermsFunction)
	}
	rule, err := RowSecuritySourcePredicate(classes, "search_items", "s", requestRowViewer)
	if err != nil {
		return "", err
	}
	return strings.Replace(installed, held, rule, 1), nil
}

func sessionUseObjects(classes RowSecurityList, installed map[string]installedObject) ([]string, map[string]string, error) {
	names, texts, err := joinedObjects(classes)
	if err != nil {
		return nil, nil, err
	}
	policy, err := searchItemsPolicySQL(classes)
	if err != nil {
		return nil, nil, err
	}
	_, policies, created := createdObjects(policy)
	maps.Copy(texts, created)
	if texts[searchTermsFunction], err = searchTermsSQL(classes, installed[searchTermsFunction].text); err != nil {
		return nil, nil, err
	}
	return append(append(names, policies...), searchTermsFunction), texts, nil
}

// countReferencesAgainSQL has the workers count every reference again: the stage changes the columns of counted tables.
const countReferencesAgainSQL = "insert into public.backlink_pending (kind, key) values ('everything', '');\n"

func sessionUseStampMigrations() ([]RowSecurityMigration, error) {
	installed, _, err := installedObjects(migrationFiles, sessionUseFunctions)
	if err != nil {
		return nil, err
	}
	_, before, err := sessionUseObjects(beforeSessionUseRegistry, installed)
	if err != nil {
		return nil, err
	}
	names, texts, err := sessionUseObjects(RowSecurityClasses, installed)
	if err != nil {
		return nil, err
	}
	var changed strings.Builder
	var restored []string
	for _, name := range names {
		if texts[name] == before[name] {
			continue
		}
		held, found := installed[name]
		changed.WriteString(texts[name] + held.altered)
		if !found {
			held.text = "drop " + name + ";\n"
		}
		restored = append(restored, held.text+held.altered)
	}
	slices.Reverse(restored)
	migrations := stampMigrations(sessionUseFunctions, sessionUseStamps, sessionUseStampsHeader, changed.String(), strings.Join(restored, ""))
	migrations[len(migrations)-1].Up += countReferencesAgainSQL
	return migrations, nil
}
