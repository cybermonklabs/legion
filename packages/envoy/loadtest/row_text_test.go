package main

import (
	"bytes"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

// TestACommandPrintsNoValueThatPostgreSQLQuotes: where a command ends with errors of PostgreSQL,
// loadgen prints each one's SQLSTATE and the names of its table, column, constraint and COPY line in
// place of its message, which can quote a row's value, and prints the command's own words as they are.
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
		return errors.Join(fmt.Errorf("write issue RST-1: %w", cast), fmt.Errorf("read issue RST-2: %w", check))
	}
	var stdout, stderr bytes.Buffer
	code, _ := runLoadgen([]string{"row-text"}, &stdout, &stderr)
	const want = "loadgen row-text: write issue RST-1: database error (SQLSTATE 22P02) at COPY items, line 3, column id\n" +
		"read issue RST-2: database error (SQLSTATE 23514), table items, constraint items_check\n"
	if code != 1 || stdout.String() != "" || stderr.String() != want {
		t.Errorf("loadgen ended with %d and printed %q and %q; want 1 and %q", code, stdout.String(), stderr.String(), want)
	}
	if server := new(pgconn.PgError); !errors.As(withoutRowText(fmt.Errorf("copy: %w", cast)), &server) || server != cast {
		t.Error("the error that withoutRowText returns does not wrap the server's error")
	}
}
