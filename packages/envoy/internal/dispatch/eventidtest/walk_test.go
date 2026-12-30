package eventidtest

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestWalkReadsNestedRoutineWrites(t *testing.T) {
	t.Parallel()
	for _, sql := range []string{
		`do $outer$ begin create function nested_writer() returns void language plpgsql as $inner$ begin delete from comments; end $inner$; end $outer$`,
		`create function outer_writer() returns void language sql as $outer$ create function nested_writer() returns void language plpgsql as $inner$ begin delete from comments; end $inner$; $outer$`,
	} {
		writes := 0
		if err := Walk(sql, Visitor{SQLNode: func(kind string, body json.RawMessage, statement string, _ int) error {
			if kind == "DeleteStmt" {
				fields, _ := objectFields(body)
				relation, _ := relationFields(fields["relation"])
				if rawString(relation["relname"]) == "comments" {
					writes++
				}
			}
			return nil
		}}); err != nil {
			t.Fatal(err)
		}
		if writes != 1 {
			t.Fatalf("visited %d deletes, want the nested routine's one delete", writes)
		}
	}
}

func TestWalkGivesEachStatementItsTextAndOffset(t *testing.T) {
	t.Parallel()
	const routine = "create function f() returns bigint language plpgsql as $$ begin return nextval('events_id_seq'); end $$"
	const sql = "select 1;\n\n" + routine + ";\nselect\n  nextval('events_id_seq')"
	visits := 0
	if err := Walk(sql, Visitor{SQLNode: func(kind string, _ json.RawMessage, statement string, location int) error {
		if kind != "CreateFunctionStmt" {
			return nil
		}
		visits++
		if want := strings.Index(sql, routine); statement != routine || location != want {
			t.Errorf("the routine's statement is %q at %d, want %q at %d", statement, location, routine, want)
		}
		return nil
	}}); err != nil {
		t.Fatal(err)
	}
	if visits != 1 {
		t.Fatalf("visited %d create function statements, want 1", visits)
	}
}

func TestWalkKeepsNestedCallbackErrors(t *testing.T) {
	t.Parallel()
	want := errors.New("reject the nested write")
	err := Walk(`do $$ begin execute 'delete from comments'; end $$`, Visitor{
		SQLNode: func(kind string, _ json.RawMessage, _ string, _ int) error {
			if kind == "DeleteStmt" {
				return want
			}
			return nil
		},
		DynamicSQL: func(DynamicEvent) error {
			t.Error("a callback error was misreported as unresolved SQL")
			return nil
		},
	})
	if err != want {
		t.Fatalf("Walk returned %v, want the original callback error", err)
	}
}

func TestRepeatedParsesStillCallEachVisitor(t *testing.T) {
	t.Parallel()
	const sql = `do $$ begin execute 'delete from comments'; end $$`
	var parses ParseCache
	deletes := 0
	if err := parses.Walk(sql, Visitor{
		SQLNodes: map[string]func(json.RawMessage) error{
			"DeleteStmt": func(json.RawMessage) error {
				deletes++
				return nil
			},
		},
	}); err != nil || deletes != 1 {
		t.Fatalf("first walk visited %d deletes, want 1, with error %v", deletes, err)
	}
	want := errors.New("reject the repeated delete")
	err := parses.Walk(sql, Visitor{
		SQLNodes: map[string]func(json.RawMessage) error{
			"DeleteStmt": func(json.RawMessage) error { return want },
		},
	})
	if err != want {
		t.Fatalf("second walk returned %v, want the second visitor's error", err)
	}
}

func TestWalkLeavesOutANestedTextThatTheVisitorHasRead(t *testing.T) {
	t.Parallel()
	deletes := 0
	read := map[string]bool{}
	if err := Walk(`do $$ begin execute 'delete from comments'; execute 'delete from asks'; execute 'delete from comments'; end $$`, Visitor{
		SQLNode: func(kind string, _ json.RawMessage, _ string, _ int) error {
			if kind == "DeleteStmt" {
				deletes++
			}
			return nil
		},
		NestedSQL: func(sql string, walk func() error) error {
			if read[sql] {
				return nil
			}
			read[sql] = true
			return walk()
		},
	}); err != nil {
		t.Fatal(err)
	}
	if deletes != 2 {
		t.Fatalf("visited %d deletes, want 2: one for each distinct text", deletes)
	}
}

func TestWalkRequiresUnresolvedSQLDisposition(t *testing.T) {
	t.Parallel()
	sql := `do $$ declare command text; begin execute command; end $$`
	if err := Walk(sql, Visitor{}); err == nil {
		t.Fatal("unresolved SQL passed without a disposition")
	}
	want := errors.New("unknown command")
	if err := Walk(sql, Visitor{DynamicSQL: func(event DynamicEvent) error {
		if event.Reason != "execute" || event.Query != "command" || !event.Execute || len(event.PLpgSQLTree) == 0 {
			t.Errorf("unresolved command = %+v", event)
		}
		return want
	}}); err != want {
		t.Fatalf("Walk returned %v, want the disposition's original error", err)
	}
}
