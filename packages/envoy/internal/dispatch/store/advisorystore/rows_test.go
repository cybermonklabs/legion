package advisorystore

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

func rowProblems(rows []*Row, functions map[string][]*Row) []string {
	var problems []string
	byName := make(map[string]*Row)
	for _, row := range rows {
		problem := func(why string) { problems = append(problems, fmt.Sprintf("%s: %s", row.Name, why)) }
		if byName[row.Name] != nil {
			problem("duplicate name")
		}
		byName[row.Name] = row
		if row.Name == "" || row.Guards == "" {
			problem("name and Guards are required")
		}
		if row.Extent < Deployment || row.Extent > PerProcess {
			problem("invalid Extent")
		}
		if row.Extent == Deployment && row.Why == "" {
			problem("deployment row has no Why")
		}
		if row.Key.hashesInput() != (row.ChanceMeeting != "") {
			problem("only a row hashing entity values must state ChanceMeeting")
		}
		if row.Modes == 0 || row.Modes & ^(Exclusive|Shared|Tried) != 0 {
			problem("invalid Modes")
		}
		if row.Scopes == 0 || row.Scopes & ^(Transaction|Session) != 0 {
			problem("invalid Scopes")
		}
		if len(row.Statements) == 0 {
			if row.ReachedBy == "" {
				problem("SQL-only row has no ReachedBy")
			}
			if row.unlockSQL != "" {
				problem("SQL-only row exposes an unlock")
			}
			if len(row.SQLModes) != 0 {
				problem("SQL-only row lists SQLModes")
			}
			for _, c := range row.StatementCaptures {
				if c.KeyCapturedAt == "" || row.Modes&c.Mode == 0 || c.Mode&(c.Mode-1) != 0 || c.Scope != Transaction {
					problem("each mode capture of an SQL-only row needs a commit and one of its modes in a transaction")
				}
			}
			continue
		}
		if row.ReachedBy != "" {
			problem("a Go take must not have ReachedBy")
		}
		var modes Mode
		var scopes Scope
		for _, s := range row.Statements {
			if s.sql == "" || s.Mode == 0 || s.Mode&(s.Mode-1) != 0 || s.Scope == 0 || s.Scope&(s.Scope-1) != 0 {
				problem("each statement needs SQL, one mode and one scope")
			}
			modes |= s.Mode
			scopes |= s.Scope
		}
		var sqlModes Mode
		for _, m := range row.SQLModes {
			sqlModes |= m.Mode
			if m.Mode == 0 || m.Mode&(m.Mode-1) != 0 || m.Function == "" {
				problem("each SQL-only mode needs one mode and a function")
				continue
			}
			switch named, listed := functions[m.Function]; {
			case !listed:
				problem(fmt.Sprintf("SQL-only %s mode's function %s is not in SQLFunctions", modeName(m.Mode), m.Function))
			case !slices.Contains(named, row):
				problem(fmt.Sprintf("SQL-only %s mode's function %s does not name the row in SQLFunctions", modeName(m.Mode), m.Function))
			}
		}
		if taken := modes | sqlModes; taken != row.Modes {
			problem(fmt.Sprintf("statements and SQL-only modes take %#x, but Modes is %#x", taken, row.Modes))
		}
		for _, mode := range []Mode{Exclusive, Shared, Tried} {
			if modes&sqlModes&mode != 0 {
				problem(modeName(mode) + " mode is both taken by a statement and listed in SQLModes")
			}
		}
		if scopes != row.Scopes {
			problem("statements do not match Scopes")
		}
		for _, c := range row.StatementCaptures {
			if c.KeyCapturedAt == "" || !slices.ContainsFunc(row.Statements, func(s Statement) bool { return captureMode(s) == c.Mode && s.Scope == c.Scope }) {
				problem("each statement capture needs a commit and a statement of its mode and scope")
			}
		}
	}
	return problems
}

func captureMode(s Statement) Mode {
	if s.triesShared() {
		return Tried | Shared
	}
	return s.Mode
}

func TestEveryRowStatesWhatItGuards(t *testing.T) {
	t.Parallel()
	for _, problem := range rowProblems(Rows, SQLFunctions) {
		t.Error(problem)
	}
	known := make(map[*Row]bool)
	for _, row := range Rows {
		known[row] = false
	}
	for name, rows := range SQLFunctions {
		if len(rows) == 0 {
			t.Errorf("%s names no row", name)
		}
		for _, row := range rows {
			if _, ok := known[row]; !ok {
				t.Errorf("%s names an unregistered row: %v", name, row)
			} else {
				known[row] = true
			}
		}
	}
	for _, row := range Rows {
		if row.ReachedBy != "" && !known[row] {
			t.Errorf("SQL-only row %s is not named by SQLFunctions", row.Name)
		}
	}
}

func TestTheRowCheckSeesAPlantedRow(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		row   Row
		plant func(*Row)
		want  string
	}{
		{"ChanceMeeting", IssueRank, func(row *Row) { row.ChanceMeeting = "" }, "ChanceMeeting"},
		{"ReachedBy", MeaningVectorsOwner, func(row *Row) { row.ReachedBy = "" }, "ReachedBy"},
		{"an SQL-only capture of a mode the row does not take", MeaningVectorsOwner, func(row *Row) {
			row.Modes = Shared | Tried
		}, "each mode capture of an SQL-only row needs a commit and one of its modes in a transaction"},
		{"Why", PriorityRank, func(row *Row) { row.Why = "" }, "Why"},
		{"SQL-only modes removed", PriorityMembers, func(row *Row) { row.SQLModes = nil },
			"statements and SQL-only modes take 0x1, but Modes is 0x3"},
		{"a mode in both lists", PriorityMembers, func(row *Row) {
			row.SQLModes = append(slices.Clone(row.SQLModes), SQLMode{Mode: Exclusive, Function: "priority_members_lock_shared"})
		}, "exclusive mode is both taken by a statement and listed in SQLModes"},
		{"unsupported statement mode", SpecTerms, func(row *Row) {
			row.Statements = append(slices.Clone(row.Statements), Statement{Mode: Mode(8), Scope: Transaction, sql: row.Statements[0].sql})
		}, "statements and SQL-only modes take 0x9, but Modes is 0x1"},
		{"unsupported SQL-only mode", PriorityMembers, func(row *Row) {
			row.Modes = Exclusive
			row.SQLModes = []SQLMode{{Mode: Mode(8), Function: "priority_members_lock_shared"}}
		}, "statements and SQL-only modes take 0x9, but Modes is 0x1"},
		{"SQL-only function not in the map", PriorityMembers, func(row *Row) {
			row.SQLModes = slices.Clone(row.SQLModes)
			row.SQLModes[0].Function = "planted_lock_shared"
		}, "SQL-only shared mode's function planted_lock_shared is not in SQLFunctions"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := tc.row
			row.Name = "planted-" + row.Name
			tc.plant(&row)
			functions := map[string][]*Row{"priority_members_lock_shared": {&row}}
			problems := rowProblems([]*Row{&row}, functions)
			if len(problems) != 1 || !strings.Contains(problems[0], row.Name) || !strings.Contains(problems[0], tc.want) {
				t.Fatalf("row check returned %v for %s; want one failure naming %q", problems, row.Name, tc.want)
			}
		})
	}
}
