package store

import (
	"fmt"
	"io/fs"
	"regexp"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

const (
	joinedFunctions   = "20261227143659_joined_row_security_functions"
	joinedRowSecurity = "20261227143700_joined_row_security"
	eventKeyFunctions = "20261228150000_event_keys_source_rule"
	issueCopyStamps   = "20261228150001_issue_copy_stamps"
)

const joinedRowSecurityHeader = `-- The stamps, the propagation and the owner-run readers of every surface, from one registry. The content stages installed
-- those that their own registry knew, and this replaces each one that differs. A row that was written to a table without a
-- stamp holds no keys until the key fill, and the fills whose progress ends in _joined_retained and _joined_sources repair
-- the rows that a content stage stamped.
set local lock_timeout = '500ms';
`

const eventKeyFunctionsHeader = `-- Each function searches events as the owner and holds the policy of events in its own text. This is the policy that also
-- reads the rule of the repository that an event is about, so a request gets no event here that the table withholds.
`

const issueCopyStampsHeader = `-- Both tables repeat the project of an issue, and a request reads their rows by it. The stamp takes it from the issue, so a
-- writer that names another project cannot show a row to that project's readers.
set local lock_timeout = '500ms';
`

type installedObject struct{ text, altered string }

var (
	createdObject = regexp.MustCompile(`(?m)^create (?:or replace )?(?:function public\.(\w+)\(|trigger (zz_row_security_\w+) [^;]*? on public\.(\w+)\b)`)
	functionBody  = regexp.MustCompile(`\bas (\$\w*\$)`)
	madeParallel  = regexp.MustCompile(`(?m)^alter (function public\.[^;]+) parallel safe;\n`)
	droppedObject = regexp.MustCompile(`(?m)^drop (function public\.\w+_row_security_propagate\(\)|trigger zz_row_security_propagate on public\.\w+);\n`)
)

// createdObjects splits sql into the functions and row-security triggers that it creates, each with its privileges and
// under the name that drops it, and the text around them. It leaves a function with no revoke in that text.
func createdObjects(sql string) (around string, names []string, texts map[string]string) {
	texts = map[string]string{}
	var kept strings.Builder
	for {
		at := createdObject.FindStringSubmatchIndex(sql)
		if at == nil {
			kept.WriteString(sql)
			return kept.String(), names, texts
		}
		kept.WriteString(sql[:at[0]])
		sql = sql[at[0]:]
		name, end := "", 0
		if at[2] < 0 {
			name = "trigger " + sql[at[4]-at[0]:at[5]-at[0]] + " on public." + sql[at[6]-at[0]:at[7]-at[0]]
			end = strings.Index(sql, ";\n") + len(";\n")
		} else if tag := functionBody.FindStringSubmatchIndex(sql); tag != nil {
			quote := sql[tag[2]:tag[3]] + ";\n"
			if closed := strings.Index(sql[tag[3]:], quote); closed >= 0 {
				end = tag[3] + closed + len(quote)
				called := "function public." + sql[at[2]-at[0]:at[3]-at[0]] + "("
				if rest := sql[end:]; strings.HasPrefix(rest, "revoke all on "+called) {
					name, _, _ = strings.Cut(strings.TrimPrefix(rest, "revoke all on "), " from ")
					end += strings.Index(rest, ";\n") + len(";\n")
				}
				if rest := sql[end:]; name != "" && strings.HasPrefix(rest, "grant execute on "+called) {
					end += strings.Index(rest, ";\n") + len(";\n")
				}
			}
		}
		if name == "" {
			line := strings.Index(sql, "\n") + 1
			kept.WriteString(sql[:line])
			sql = sql[line:]
			continue
		}
		if _, found := texts[name]; !found {
			names = append(names, name)
		}
		texts[name] = strings.Replace(sql[:end], "create function ", "create or replace function ", 1)
		sql = sql[end:]
	}
}

// installedObjects are the objects as the migrations before version leave them, with the text of those migrations.
func installedObjects(files fs.FS, version string) (map[string]installedObject, string, error) {
	entries, err := fs.ReadDir(files, "migrations")
	if err != nil {
		return nil, "", err
	}
	installed := map[string]installedObject{}
	var text strings.Builder
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".up.sql") || entry.Name() >= version {
			continue
		}
		content, err := fs.ReadFile(files, "migrations/"+entry.Name())
		if err != nil {
			return nil, "", err
		}
		text.Write(content)
		_, names, texts := createdObjects(string(content))
		for _, name := range names {
			installed[name] = installedObject{text: texts[name]}
		}
		for _, dropped := range droppedObject.FindAllStringSubmatch(string(content), -1) {
			delete(installed, dropped[1])
		}
		for _, altered := range madeParallel.FindAllStringSubmatch(string(content), -1) {
			if held, found := installed[altered[1]]; found {
				held.altered = altered[0]
				installed[altered[1]] = held
			}
		}
	}
	return installed, text.String(), nil
}

// registryObjects renders each function and trigger of RowSecurityClasses.
func registryObjects() ([]string, map[string]string, error) {
	return joinedObjects(RowSecurityClasses)
}

// joinedObjects renders each function and trigger of classes, a function before those that call it.
func joinedObjects(classes RowSecurityList) ([]string, map[string]string, error) {
	return renderedObjects(classes, rowSecurityGoingLocksSQL, RowSecurityTextSearchSQL, RowSecurityBlockAnchorSQL, RowSecurityStatusCommentsSQL,
		RowSecurityEventKeySQL, RowSecurityKeyLookupSQL)
}

// writtenObjects renders those of joinedObjects that a write runs. The others answer a request.
func writtenObjects(classes RowSecurityList) ([]string, map[string]string, error) {
	return renderedObjects(classes, rowSecurityGoingLocksSQL)
}

func renderedObjects(classes RowSecurityList, renders ...func(RowSecurityList) (string, error)) ([]string, map[string]string, error) {
	if err := classes.refuseMissingSources(); err != nil {
		return nil, nil, err
	}
	keys, err := writerKeysSQL(classes)
	if err != nil {
		return nil, nil, err
	}
	statements, err := rowSecuritySQL(classes, stampedRelations(classes))
	if err != nil {
		return nil, nil, err
	}
	var sql strings.Builder
	sql.WriteString(keys + statements.Stamps)
	for _, render := range renders {
		rendered, err := render(classes)
		if err != nil {
			return nil, nil, err
		}
		sql.WriteString(rendered)
	}
	_, names, texts := createdObjects(sql.String())
	return names, texts, nil
}

// changedObjects renders each of the objects that installed does not hold as texts gives it, and what puts back the
// objects that it replaces.
func changedObjects(names []string, texts map[string]string, installed map[string]installedObject) (up, down string) {
	var changed strings.Builder
	var restored []string
	for _, name := range names {
		held, found := installed[name]
		if held.text == texts[name] {
			continue
		}
		changed.WriteString(texts[name] + held.altered)
		if !found {
			held.text = "drop " + name + ";\n"
		}
		restored = append(restored, held.text+held.altered)
	}
	slices.Reverse(restored)
	return changed.String(), strings.Join(restored, "")
}

var droppedTrigger = regexp.MustCompile(`(?m)^drop trigger [^;]*;\n`)

// stampMigrations renders up in two files: ahead makes the functions, which lock no table, and stage the triggers, behind
// one lock on their tables. A refused try of that lock then makes no function again. down is the reverse of up, or empty.
// A part that has nothing leaves the other in stage alone.
func stampMigrations(ahead, stage, header, up, down string) []RowSecurityMigration {
	apart := func(sql string) (functions, dropped, triggers string) {
		functions = installedTrigger.ReplaceAllStringFunc(sql, func(trigger string) string {
			triggers += trigger
			return ""
		})
		functions = droppedTrigger.ReplaceAllStringFunc(functions, func(trigger string) string {
			dropped += trigger
			return ""
		})
		return functions, dropped, triggers
	}
	functions, _, triggers := apart(up)
	held, dropped, restored := apart(down)
	reverse := func(sql string) string {
		if down == "" {
			return ""
		}
		return "set local lock_timeout = '500ms';\n" + sql
	}
	if strings.TrimSpace(functions) == "" || triggers == "" {
		return []RowSecurityMigration{{Name: stage, Up: header + triggersAtOnce(functions+triggers), Down: reverse(dropped + held + restored)}}
	}
	return []RowSecurityMigration{
		{Name: ahead, Up: "-- The functions of the next file's triggers. They lock no table, so a refused try of its locks makes none of them again.\n" + functions, Down: reverse(held)},
		{Name: stage, Up: triggersAtOnce(header + triggers), Down: reverse(dropped + restored)},
	}
}

// reversedTableMigrations renders the files of stage with their reverse, which takes the same locks. up and down hold the
// same tables.
func (l RowSecurityList) reversedTableMigrations(stage tableStage, up, down map[string]string) ([]RowSecurityMigration, error) {
	migrations, err := l.tableMigrations(stage, up)
	if err != nil {
		return nil, err
	}
	reversed, err := l.tableMigrations(stage, down)
	if err != nil {
		return nil, err
	}
	for index := range migrations {
		if reversed[index].Name != migrations[index].Name {
			return nil, fmt.Errorf("row security: %s has the reverse of %s", migrations[index].Name, reversed[index].Name)
		}
		_, migrations[index].Down, _ = strings.Cut(reversed[index].Up, "\n")
	}
	return migrations, nil
}

// closedPolicies is the SQL that takes the policies of name away and ends its row security.
func closedPolicies(classes RowSecurityList, name string) (string, error) {
	policies, err := rowSecurityPolicies(classes, name)
	if err != nil {
		return "", err
	}
	relation := pgx.Identifier{"public", name}.Sanitize()
	var sql strings.Builder
	for _, policy := range slices.Backward(policies) {
		fmt.Fprintf(&sql, "drop policy %s on %s;\n", policy.Name, relation)
	}
	fmt.Fprintf(&sql, "alter table only %s disable row level security;\n", relation)
	if classes[name].Class == RowSecurityServer {
		fmt.Fprintf(&sql, "grant select, insert, update, delete on %s to %s, %s;\n", relation, RequestRole, OpenRole)
	}
	return sql.String(), nil
}

// windowCheckVersionsSQL gives a row of the two tables a new version where a column of its checks is written, and not
// where a stamp or a fill writes its keys.
const windowCheckVersionsSQL = `create or replace trigger pull_request_window_checks_version
  before insert or update of repo, number, head_sha, settlement, failed_checks, unread, updated_at, version on public.pull_request_window_checks
  for each row execute function public.pull_request_window_checks_version();
create or replace trigger pull_request_event_window_checks_version
  before insert or update of repo, number, head_sha, settlement, failed_checks, unread, updated_at, version on public.pull_request_event_window_checks
  for each row execute function public.pull_request_window_checks_version();
`

const windowCheckVersionsDownSQL = `create or replace trigger pull_request_window_checks_version
  before insert or update on public.pull_request_window_checks
  for each row execute function public.pull_request_window_checks_version();
create or replace trigger pull_request_event_window_checks_version
  before insert or update on public.pull_request_event_window_checks
  for each row execute function public.pull_request_window_checks_version();
`

// RowSecurityJoinedMigrations renders each function and trigger that a write runs and that no migration before them holds.
// Each Down restores the text that its Up replaced.
func RowSecurityJoinedMigrations() ([]RowSecurityMigration, error) {
	return rowSecurityJoinedMigrations(migrationFiles)
}

func rowSecurityJoinedMigrations(files fs.FS) ([]RowSecurityMigration, error) {
	installed, _, err := installedObjects(files, joinedFunctions)
	if err != nil {
		return nil, err
	}
	names, texts, err := writtenObjects(repositoryEventRegistry)
	if err != nil {
		return nil, err
	}
	changed, restored := changedObjects(names, texts, installed)
	migrations := stampMigrations(joinedFunctions, joinedRowSecurity, joinedRowSecurityHeader, changed+windowCheckVersionsSQL, windowCheckVersionsDownSQL+restored)
	migrations[len(migrations)-1].Up += "insert into public.backlink_pending (kind, key) values ('everything', '');\n"
	return migrations, nil
}

// RowSecurityRequestMigrations renders, above every other stage, each function and trigger of the registry that no migration
// before them holds: the functions that a request asks for events, and the stamps of issueCopies. Each Down restores the
// text that its Up replaced.
func RowSecurityRequestMigrations() ([]RowSecurityMigration, error) {
	return rowSecurityRequestMigrations(migrationFiles)
}

func rowSecurityRequestMigrations(files fs.FS) ([]RowSecurityMigration, error) {
	installed, _, err := installedObjects(files, eventKeyFunctions)
	if err != nil {
		return nil, err
	}
	names, texts, err := registryObjects()
	if err != nil {
		return nil, err
	}
	written, _, err := writtenObjects(RowSecurityClasses)
	if err != nil {
		return nil, err
	}
	asked := slices.DeleteFunc(names, func(name string) bool { return slices.Contains(written, name) })
	functions, replaced := changedObjects(asked, texts, installed)
	stamps, dropped := changedObjects(written, texts, installed)
	return []RowSecurityMigration{
		{Name: eventKeyFunctions, Up: eventKeyFunctionsHeader + functions, Down: replaced},
		{Name: issueCopyStamps, Up: issueCopyStampsHeader + triggersAtOnce(stamps), Down: "set local lock_timeout = '500ms';\n" + dropped},
	}, nil
}
