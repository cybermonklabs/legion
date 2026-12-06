package advisorystore

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

// rowProblems checks rows against the registry's rules; functions is the map of SQL functions
// (SQLFunctions) that a row's SQL-only modes must name.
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
			if m.Mode == 0 || m.Mode&(m.Mode-1) != 0 || m.Function == "" {
				problem("each SQL-only mode needs one mode and a function")
				continue
			}
			sqlModes |= m.Mode
			switch named, listed := functions[m.Function]; {
			case !listed:
				problem(fmt.Sprintf("SQL-only %s mode's function %s is not in SQLFunctions", modeName(m.Mode), m.Function))
			case !slices.Contains(named, row):
				problem(fmt.Sprintf("SQL-only %s mode's function %s does not name the row in SQLFunctions", modeName(m.Mode), m.Function))
			}
		}
		for _, mode := range []Mode{Exclusive, Shared, Tried} {
			statement, sql, listed := modes&mode != 0, sqlModes&mode != 0, row.Modes&mode != 0
			switch {
			case statement && sql:
				problem(modeName(mode) + " mode is both taken by a statement and listed in SQLModes")
			case listed && !statement && !sql:
				problem(modeName(mode) + " mode has neither a statement nor an SQL-only function")
			case !listed && (statement || sql):
				problem(modeName(mode) + " mode is taken but not in Modes")
			}
		}
		if scopes != row.Scopes {
			problem("statements do not match Scopes")
		}
	}
	return problems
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
		{"ReachedBy", OwnerLockGate, func(row *Row) { row.ReachedBy = "" }, "ReachedBy"},
		{"Why", PriorityRank, func(row *Row) { row.Why = "" }, "Why"},
		{"SQL-only modes removed", PriorityMembers, func(row *Row) { row.SQLModes = nil },
			"shared mode has neither a statement nor an SQL-only function"},
		{"a mode in both lists", PriorityMembers, func(row *Row) {
			row.SQLModes = append(slices.Clone(row.SQLModes), SQLMode{Mode: Exclusive, Function: "priority_members_lock_shared"})
		}, "exclusive mode is both taken by a statement and listed in SQLModes"},
		{"SQL-only function not in the map", PriorityMembers, func(row *Row) {
			row.SQLModes = slices.Clone(row.SQLModes)
			row.SQLModes[0].Function = "planted_lock_shared"
		}, "SQL-only shared mode's function planted_lock_shared is not in SQLFunctions"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := tc.row
			row.Name = "planted-" + row.Name
			tc.plant(&row)
			// The map names the planted copy, so only the planted fault shows.
			functions := map[string][]*Row{"priority_members_lock_shared": {&row}}
			problems := rowProblems([]*Row{&row}, functions)
			if len(problems) != 1 || !strings.Contains(problems[0], row.Name) || !strings.Contains(problems[0], tc.want) {
				t.Fatalf("row check returned %v for %s; want one failure naming %q", problems, row.Name, tc.want)
			}
		})
	}
}
