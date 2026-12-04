package advisorystore

import (
	"fmt"
	"strings"
	"testing"
)

func rowProblems(rows []*Row) []string {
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
			if row.UnlockSQL != "" {
				problem("SQL-only row exposes an unlock")
			}
			continue
		}
		if row.ReachedBy != "" {
			problem("a Go take must not have ReachedBy")
		}
		var modes Mode
		var scopes Scope
		for _, s := range row.Statements {
			if s.SQL == "" || s.Mode == 0 || s.Mode&(s.Mode-1) != 0 || s.Scope == 0 || s.Scope&(s.Scope-1) != 0 {
				problem("each statement needs SQL, one mode and one scope")
			}
			modes |= s.Mode
			scopes |= s.Scope
		}
		if modes != row.Modes || scopes != row.Scopes {
			problem("statements do not match Modes and Scopes")
		}
	}
	return problems
}

func TestEveryRowStatesWhatItGuards(t *testing.T) {
	t.Parallel()
	for _, problem := range rowProblems(Rows) {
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
	sqlOnly := DeliveryChangeLog
	sqlOnly.Statements = nil
	sqlOnly.ReachedBy = "a PostgreSQL trigger"
	for _, tc := range []struct {
		row   Row
		field string
	}{
		{IssueRank, "ChanceMeeting"},
		{sqlOnly, "ReachedBy"},
		{PriorityRank, "Why"},
	} {
		t.Run(tc.field, func(t *testing.T) {
			row := tc.row
			row.Name = "planted-" + row.Name
			switch tc.field {
			case "ChanceMeeting":
				row.ChanceMeeting = ""
			case "ReachedBy":
				row.ReachedBy = ""
			case "Why":
				row.Why = ""
			}
			problems := rowProblems([]*Row{&row})
			if len(problems) != 1 || !strings.Contains(problems[0], row.Name) || !strings.Contains(problems[0], tc.field) {
				t.Fatalf("row check returned %v for %s; want a failure naming %s", problems, row.Name, tc.field)
			}
		})
	}
}
