package migrationcmd

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/clikit/compat"
)

var launcherOldForms = []string{
	"dispatch start-task",
	"dispatch declare-wait",
	"dispatch report",
	"dispatch plan-register",
	"dispatch request-close",
	"dispatch task take --task TASK --issue KEY",
}

var specOldForms = map[string]string{
	"bare `dispatch`":                      "dispatch",
	"`dispatch search`":                    "dispatch search --query TEXT",
	"`dispatch related`":                   "dispatch related --project KEY",
	"`dispatch api`":                       "dispatch api --path PATH",
	"`dispatch config list|get|set|unset`": "dispatch config",
}

const specReadTargets = "`dispatch read` with a target flag"

var readTargetFlags = []string{"--issue", "--project", "--artifact", "--ref", "--message", "--comment"}

var typeScriptCommands = []string{
	"issue", "issue-update", "issue blocker add", "issue blocker remove", "claim", "issues", "related",
	"next-issue", "delivery-rank", "config", "search", "project", "projects", "priorities",
	"architecture-sync", "architecture-source", "spec-source", "ask", "edit-ask", "resolve-ask", "answer",
	"follow", "unfollow", "followers", "open-asks", "comment", "suggest", "accept-suggestion",
	"reject-suggestion", "resolve-comment", "reopen-comment", "edit-comment", "delete-comment",
	"edit-message", "delete-message", "message", "send-to-agent", "doc-edit", "doc-read", "spec-form",
	"request-approval", "plan-approve", "parent-approve", "review", "result", "results", "deploy", "deploys",
	"merge-bot-shadow", "merge-bot-staging", "artifact", "artifact-delete", "artifact-restore",
	"artifact-rename", "handoff-write", "handoff-read", "steps", "plans", "read", "answers", "whoami",
	"limits", "api", "inbox", "lens", "finding", "risk", "constraint", "requirement", "check", "constraints",
	"pointer", "lenses", "state", "settle", "proposed", "premortem-convert",
}

var outsideCommands = []string{"login", "proxy", "envoy-credential", "start-state"}

var (
	backticked = regexp.MustCompile("`([^`]*)`")
	apiRoute   = regexp.MustCompile("^`api` with the route `([A-Z]+) ([^`]+)`")
)

type expectedRow struct {
	old   string
	class clikit.MigrationClass
	new   []string
	note  bool
}

func specNewForms(column string) []string {
	if m := apiRoute.FindStringSubmatch(column); m != nil {
		form := "dispatch api --path " + m[2]
		if m[1] != "GET" {
			form += " --method " + m[1]
		}
		return []string{form}
	}
	var out []string
	for _, m := range backticked.FindAllStringSubmatch(column, -1) {
		words := m[1]
		if !strings.Contains(words, " ") || strings.HasPrefix(words, "--") {
			continue
		}
		words = strings.ReplaceAll(words, "btw|aside|steer", "MODE")
		if base, ok := strings.CutSuffix(words, "[@vN]"); ok {
			out = append(out, "dispatch "+base, "dispatch "+base+"@vN")
			continue
		}
		out = append(out, "dispatch "+words)
	}
	return out
}

func expectedCommandRows() []expectedRow {
	var out []expectedRow
	for _, spec := range specTableRows {
		if spec[0] == specReadTargets {
			continue
		}
		old, ok := specOldForms[spec[0]]
		if !ok {
			old = strings.Trim(spec[0], "`")
		}
		if slices.Contains(launcherOldForms, old) {
			continue
		}
		row := expectedRow{old: old, class: clikit.MigrationClass(spec[1])}
		if row.class != clikit.MigrationUnchanged {
			if strings.HasPrefix(spec[2], "none") {
				row.note = true
			} else {
				row.new = specNewForms(spec[2])
			}
		}
		out = append(out, row)
		if strings.Contains(spec[2], "With `--project`, none") {
			out = append(out, expectedRow{old: old + " --project KEY", class: clikit.MigrationRetired, note: true})
		}
	}
	return out
}

func censusCommandRows(rows []clikit.MigrationRow) []string {
	byOld := map[string]clikit.MigrationRow{}
	for _, row := range rows {
		byOld[row.Old] = row
	}
	var problems []string
	expected := map[string]bool{}
	for _, want := range expectedCommandRows() {
		expected[want.old] = true
		row, ok := byOld[want.old]
		switch {
		case !ok:
			problems = append(problems, fmt.Sprintf("%s: the spec's table holds it, and no row does", want.old))
		case row.Class != want.class:
			problems = append(problems, fmt.Sprintf("%s: class %q, the spec's table says %q", want.old, row.Class, want.class))
		case !slices.Equal(row.New, want.new):
			problems = append(problems, fmt.Sprintf("%s: new forms %q, the spec's table names %q", want.old, row.New, want.new))
		case want.note && strings.TrimSpace(row.Note) == "":
			problems = append(problems, fmt.Sprintf("%s: no new form and no note", want.old))
		}
	}
	targets := map[string]bool{}
	for _, row := range rows {
		if strings.HasPrefix(row.Old, "dispatch read --") {
			for _, word := range strings.Fields(row.Old) {
				if strings.HasPrefix(word, "--") {
					targets[word] = true
				}
			}
			if row.Class != clikit.MigrationRetired || len(row.New) != 1 || !strings.HasPrefix(row.New[0], "dispatch read ") {
				problems = append(problems, fmt.Sprintf("%s: %s %q, want retired for one form of dispatch read REF", row.Old, row.Class, row.New))
			}
			continue
		}
		if !expected[row.Old] {
			problems = append(problems, fmt.Sprintf("%s: no row of the spec's table holds it", row.Old))
		}
	}
	for _, flag := range readTargetFlags {
		if !targets[flag] {
			problems = append(problems, fmt.Sprintf("dispatch read %s: the target flag has no row", flag))
		}
	}
	return problems
}

// TestCommandRowsFollowTheSpecTable: each row of the spec's migration table but the launcher's six
// is a row with the table's class and the table's new forms in its order, the rows of a read with a
// target flag cover each of today's target flags, and no other command row stands beside them.
func TestCommandRowsFollowTheSpecTable(t *testing.T) {
	if problems := censusCommandRows(commandRows); len(problems) > 0 {
		t.Fatal(strings.Join(problems, "\n"))
	}
}

func namesCommand(old, name string) bool {
	rest, ok := strings.CutPrefix(old, "dispatch "+name)
	if !ok {
		return false
	}
	if rest == "" {
		return true
	}
	next := strings.Fields(rest)[0]
	return rest[0] == ' ' && (strings.HasPrefix(next, "-") || strings.ToUpper(next) == next)
}

// TestEveryTypeScriptCommandHasARow: each of the 77 commands of today's tool table and the
// commands outside it has a row of its own form, with or without its flags and operands.
func TestEveryTypeScriptCommandHasARow(t *testing.T) {
	if len(typeScriptCommands) != 77 {
		t.Fatalf("%d commands of today's tool table, want 77", len(typeScriptCommands))
	}
	rows := MigrationRows()
	for _, name := range slices.Concat(typeScriptCommands, outsideCommands) {
		if !slices.ContainsFunc(rows, func(row clikit.MigrationRow) bool { return namesCommand(row.Old, name) }) {
			t.Errorf("dispatch %s has no row", name)
		}
	}
}

func flagsOf(column string) []string {
	var out []string
	for _, m := range backticked.FindAllStringSubmatch(column, -1) {
		out = append(out, m[1])
	}
	return out
}

func twinOld(command, flag string) string {
	return "dispatch " + command + " " + flag + "-file PATH"
}

func hiddenLeafNames() []string {
	names := []string{"doc-read", "handoff-read"}
	for name := range planNamedLines {
		names = append(names, name)
	}
	return names
}

func censusTwinRows(rows []clikit.MigrationRow) (problems []string, kept, retiredTwins, covered int) {
	byOld := map[string]clikit.MigrationRow{}
	for _, row := range rows {
		byOld[row.Old] = row
	}
	hidden := hiddenLeafNames()
	expected := map[string]bool{}
	for _, pair := range specTypeScriptPairs {
		command := strings.Trim(pair[0], "`")
		for _, flag := range flagsOf(pair[1]) {
			kept++
			if _, ok := byOld[twinOld(command, flag)]; ok {
				problems = append(problems, fmt.Sprintf("%s: the pair stays, and a row retires it", twinOld(command, flag)))
			}
		}
		for _, flag := range flagsOf(pair[2]) {
			retiredTwins++
			old := twinOld(command, flag)
			row, ok := byOld[old]
			if slices.Contains(hidden, command) {
				if ok {
					problems = append(problems, fmt.Sprintf("%s: the hidden leaf of %s refuses it, and a row does too", old, command))
				}
				continue
			}
			covered++
			expected[old] = true
			switch {
			case !ok:
				problems = append(problems, fmt.Sprintf("%s: the twin retires, and no row names it", old))
			case row.Class != clikit.MigrationRetired:
				problems = append(problems, fmt.Sprintf("%s: class %q, want retired", old, row.Class))
			case len(row.New) == 0 && strings.TrimSpace(row.Note) == "":
				problems = append(problems, fmt.Sprintf("%s: no new form and no note", old))
			}
		}
	}
	for _, row := range rows {
		if strings.HasSuffix(row.Old, "-file PATH") && !expected[row.Old] {
			problems = append(problems, fmt.Sprintf("%s: no retired twin of the spec's list", row.Old))
		}
	}
	for _, removed := range appendixRemovedTwins {
		row, ok := byOld[twinOld(removed[0], strings.TrimSuffix(removed[1], "-file"))]
		if !ok {
			continue
		}
		for _, form := range row.New {
			if !strings.Contains(form, " "+removed[2]+" ") {
				problems = append(problems, fmt.Sprintf("%s: new form %q gives no inline %s, as appendix A says", row.Old, form, removed[2]))
			}
		}
	}
	return problems, kept, retiredTwins, covered
}

// TestTwinRows: each of the 249 retired -file twins of today's commands has a retired row that
// names its new forms, but the 47 twins of the commands whose hidden leaves refuse them; the 35
// pairs that stay have no row; and each twin that appendix A replaces by its inline flag names that
// flag with a value in every new form.
func TestTwinRows(t *testing.T) {
	problems, kept, retiredTwins, covered := censusTwinRows(MigrationRows())
	if kept != 35 || retiredTwins != 249 || covered != 249-47 {
		t.Errorf("kept %d, retired %d, with a row %d; want 35, 249 and 202", kept, retiredTwins, covered)
	}
	if len(problems) > 0 {
		t.Fatal(strings.Join(problems, "\n"))
	}
}

func tableProblems(rows []clikit.MigrationRow) []string {
	table := make([]compat.Row, 0, len(rows))
	for _, row := range rows {
		table = append(table, compat.Row{Old: row.Old, Class: compat.Class(row.Class), New: row.New, Note: row.Note})
	}
	return compat.CheckTable(&compat.Catalogue{Program: "dispatch"}, table).Problems
}

// TestRowsPassTheTableCheck: the rows pass clikit's row checks: each old form starts with dispatch
// and stands once, an unchanged row names no new form, a retired row names a new form or a note,
// and a split row names at least two.
func TestRowsPassTheTableCheck(t *testing.T) {
	if problems := tableProblems(MigrationRows()); len(problems) > 0 {
		t.Fatal(strings.Join(problems, "\n"))
	}
}

func changedRow(old string, change func(*clikit.MigrationRow)) []clikit.MigrationRow {
	rows := MigrationRows()
	for i := range rows {
		if rows[i].Old == old {
			change(&rows[i])
		}
	}
	return rows
}

func withoutRow(rows []clikit.MigrationRow, old string) []clikit.MigrationRow {
	return slices.DeleteFunc(slices.Clone(rows), func(row clikit.MigrationRow) bool { return row.Old == old })
}

func rowOf(rows []clikit.MigrationRow, old string) (clikit.MigrationRow, bool) {
	at := slices.IndexFunc(rows, func(row clikit.MigrationRow) bool { return row.Old == old })
	if at < 0 {
		return clikit.MigrationRow{}, false
	}
	return rows[at], true
}

func mentions(problems []string, text string) bool {
	return slices.ContainsFunc(problems, func(p string) bool { return strings.Contains(p, text) })
}

// TestPlantedRowFaults: the checks above fail on a planted fault: an unchanged row that names a new
// form, a split row with one new form, a deleted command row, a deleted target flag of read, and a
// deleted twin row.
func TestPlantedRowFaults(t *testing.T) {
	unchangedWithNew := changedRow("dispatch read REF", func(row *clikit.MigrationRow) { row.New = []string{"dispatch read REF"} })
	if problems := tableProblems(unchangedWithNew); !mentions(problems, "an unchanged row names new forms") {
		t.Errorf("an unchanged row with a new form: %q", problems)
	}
	splitOfOne := changedRow("dispatch claim", func(row *clikit.MigrationRow) { row.New = row.New[:1] })
	if problems := tableProblems(splitOfOne); !mentions(problems, "a split row names 1 new forms") {
		t.Errorf("a split row with one new form: %q", problems)
	}
	if problems := censusCommandRows(withoutRow(commandRows, "dispatch whoami")); !mentions(problems, "dispatch whoami: the spec's table holds it") {
		t.Errorf("a deleted command row: %q", problems)
	}
	if problems := censusCommandRows(withoutRow(commandRows, "dispatch read --comment ID")); !mentions(problems, "dispatch read --comment: the target flag has no row") {
		t.Errorf("a deleted target flag: %q", problems)
	}
	problems, _, _, _ := censusTwinRows(withoutRow(MigrationRows(), "dispatch ask --urgency-file PATH"))
	if !mentions(problems, "dispatch ask --urgency-file PATH: the twin retires, and no row names it") {
		t.Errorf("a deleted twin row: %q", problems)
	}
}

// TestProjectUpdateHasNoRow: project update KEY is the new path with no row (plan task
// #dispatch-commands), so no row's old form is a form of it.
func TestProjectUpdateHasNoRow(t *testing.T) {
	for _, row := range MigrationRows() {
		if strings.HasPrefix(row.Old, "dispatch project update") || strings.HasPrefix(row.Old, "dispatch project-update") {
			t.Errorf("row %q", row.Old)
		}
	}
}

// TestMilestoneRow: dispatch milestone is a split row that names each of the six leaves of the
// group that the plan lists, in its order.
func TestMilestoneRow(t *testing.T) {
	leaves := []string{"milestone list", "milestone set ID", "milestone close ID", "milestone reopen ID", "milestone update ID --due-date", "milestone delete ID"}
	row, ok := rowOf(MigrationRows(), "dispatch milestone")
	if !ok || row.Class != clikit.MigrationSplit || len(row.New) != len(leaves) {
		t.Fatalf("dispatch milestone: %v (found %v)", row, ok)
	}
	for i, leaf := range leaves {
		if !strings.HasPrefix(row.New[i], "dispatch "+leaf) {
			t.Errorf("form %d %q, want a form of %s", i+1, row.New[i], leaf)
		}
	}
}

// TestBlockedByRows: --blocked-by of today's issue and issue-update retires for --needs, which
// issue create and issue update take (plan task #dispatch-commands).
func TestBlockedByRows(t *testing.T) {
	rows := MigrationRows()
	for _, old := range []string{"dispatch issue --blocked-by KEY2", "dispatch issue-update --blocked-by KEY2"} {
		row, ok := rowOf(rows, old)
		if !ok || row.Class != clikit.MigrationRetired || len(row.New) == 0 || !strings.Contains(row.New[0], " --needs KEY2") {
			t.Errorf("%s: %v (found %v)", old, row, ok)
		}
	}
}

// TestMessageRowsRunAsToday: the four message rows keep the spec's classes and say that the old
// forms run as today until INFRA-9373 release 1 is everywhere, and envoy-credential says that it runs
// as today for the Bash envoy (round 7 decision 108).
func TestMessageRowsRunAsToday(t *testing.T) {
	rows := MigrationRows()
	for old, words := range map[string]string{
		"dispatch message":          "INFRA-9373 release 1",
		"dispatch edit-message":     "INFRA-9373 release 1",
		"dispatch delete-message":   "INFRA-9373 release 1",
		"dispatch send-to-agent":    "INFRA-9373 release 1",
		"dispatch envoy-credential": "Bash envoy",
	} {
		row, ok := rowOf(rows, old)
		if !ok || !strings.Contains(row.Note, words) {
			t.Errorf("%s: %v (found %v), want a note that names %s", old, row, ok, words)
		}
	}
}
