package main

import (
	"bytes"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

// TestACommandPrintsNoValueThatPostgreSQLQuotes: where a command ends with errors of PostgreSQL,
// loadgen prints each one's SQLSTATE and the names of its table, column, constraint and COPY line in
// place of its message, which can quote a row's value, and prints the command's own words as they are. It
// leaves PostgreSQL's detail out of the words that a caller put it into.
//
//nolint:paralleltest // it replaces the package variable loadgenCommands.
func TestACommandPrintsNoValueThatPostgreSQLQuotes(t *testing.T) {
	cast := &pgconn.PgError{Severity: "ERROR", Code: "22P02", Message: `invalid input syntax for type integer: "a-planted-title"`,
		Where: `COPY items, line 3, column id: "a-planted-title"`}
	check := &pgconn.PgError{Severity: "ERROR", Code: "23514", Message: `new row for relation "items" violates check constraint "items_check"`,
		Detail: "Failing row contains (1, a-planted-title).", TableName: "items", ConstraintName: "items_check", Where: `a-planted-title`}
	was := loadgenCommands
	t.Cleanup(func() { loadgenCommands = was })
	loadgenCommands = slices.Clone(was)
	loadgenCommands[0].name = "row-text"
	loadgenCommands[0].run = func([]string) error {
		return errors.Join(fmt.Errorf("write issue RST-1: %w", cast), fmt.Errorf("read issue RST-2: %w", check),
			fmt.Errorf("%w: %s The build left the index INVALID", check, check.Detail))
	}
	var stdout, stderr bytes.Buffer
	code, _ := runLoadgen([]string{"row-text"}, &stdout, &stderr)
	const want = "loadgen row-text: write issue RST-1: database error (SQLSTATE 22P02) at COPY items, line 3, column id\n" +
		"read issue RST-2: database error (SQLSTATE 23514), table items, constraint items_check\n" +
		"database error (SQLSTATE 23514), table items, constraint items_check: (PostgreSQL's detail is left out.) The build left the index INVALID\n"
	if code != 1 || stdout.String() != "" || stderr.String() != want {
		t.Errorf("loadgen ended with %d and printed %q and %q; want 1 and %q", code, stdout.String(), stderr.String(), want)
	}
	if server := new(pgconn.PgError); !errors.As(withoutRowText(fmt.Errorf("copy: %w", cast)), &server) || server != cast {
		t.Error("the error that withoutRowText returns does not wrap the server's error")
	}
}

// TestAMessageEndsWhereTheServerFlattenedACause: behind each of flattenedCauses the server prints a
// cause that quotes a row. The message keeps the step and the document before it, and what stands in
// an error beside it.
func TestAMessageEndsWhereTheServerFlattenedACause(t *testing.T) {
	t.Parallel()
	const step = "rewrite the versions of document 10000000-0000-4000-8000-000000000404: "
	for _, server := range flattenedCauses {
		flattened := fmt.Errorf("%w: the read ended: %v", server, errors.New("refused \"a-planted-title\"\nin a second line, a-planted-title"))
		err := fmt.Errorf("copy %q: %w", "c", errors.Join(fmt.Errorf(step+"%w", flattened), errors.New("remove copy-fills.json: denied")))
		want := `copy "c": ` + step + server.Error() + "\nremove copy-fills.json: denied"
		if safe := withoutRowText(err); safe.Error() != want || !errors.Is(safe, server) {
			t.Errorf("the message is %q, want %q", safe, want)
		}
	}
}

// TestAStopOfTheCopyStandsOnOneLine: a reader of a finished job has the last line of its log alone, so
// it holds every cause, or says how many it leaves out.
//
//nolint:paralleltest // it replaces the package variable loadgenCommands.
func TestAStopOfTheCopyStandsOnOneLine(t *testing.T) {
	was := loadgenCommands
	t.Cleanup(func() { loadgenCommands = was })
	loadgenCommands = slices.Clone(was)
	tables := make([]string, 200)
	for i := range tables {
		tables[i] = fmt.Sprintf("table \"table_%03d\" has no copy rule", i)
	}
	const refused = "copy schema refused before writing:"
	held := (lastLineLimit - len(refused) + 1) / len("; "+tables[0])
	for _, c := range []struct{ message, want string }{
		{refused + "\n" + strings.Join(tables[:2], "\n") + "\n", refused + " " + tables[0] + "; " + tables[1]},
		{refused + "\n" + strings.Join(tables, "\n"), refused + " " + strings.Join(tables[:held], "; ") + fmt.Sprintf("; and %d more", len(tables)-held)},
		{strings.Repeat("ü", lastLineLimit+7), strings.Repeat("ü", lastLineLimit) + " ... and 7 more characters"},
		{"title check: 1 column holds rows", "title check: 1 column holds rows"},
	} {
		for _, name := range []string{"copy", "copy-fills", "restore"} {
			loadgenCommands[0].name = name
			loadgenCommands[0].run = func([]string) error { return errors.New(c.message) }
			var stdout, stderr bytes.Buffer
			if code, _ := runLoadgen([]string{name}, &stdout, &stderr); code != 1 || stderr.String() != "loadgen "+name+": "+c.want+"\n" {
				t.Errorf("loadgen %s ended with %d and printed\n%s\nwant\n%s", name, code, stderr.String(), c.want)
			}
		}
	}
}
