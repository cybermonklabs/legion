package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"
)

type rowTextError struct {
	text string
	err  error
}

func (e rowTextError) Error() string { return e.text }

func (e rowTextError) Unwrap() error { return e.err }

// copyPlace is the start of the context that PostgreSQL gives an error in a COPY. The value it
// refused follows the place.
var copyPlace = regexp.MustCompile(`\ACOPY \w+, line \d+(?:, column \w+)?`)

// withoutRowText returns err with a text that a log may hold. PostgreSQL's message can quote the
// value that it refused, so the text gives in its place the SQLSTATE and the table, column,
// constraint or line that PostgreSQL names. The returned error wraps err.
func withoutRowText(err error) error {
	text := err.Error()
	for _, server := range serverErrors(err) {
		safe := "database error (SQLSTATE " + server.Code + ")"
		for _, named := range []struct{ kind, name string }{
			{"table", server.TableName}, {"column", server.ColumnName}, {"constraint", server.ConstraintName},
		} {
			if named.name != "" {
				safe += ", " + named.kind + " " + named.name
			}
		}
		if place := copyPlace.FindString(server.Where); place != "" {
			safe += " at " + place
		}
		text = strings.ReplaceAll(text, server.Error(), safe)
	}
	return rowTextError{text: text, err: err}
}

// rowTextHash stands in a message for value, a row's text: the start of its SHA-256, by which
// whoever may read the database finds the row.
func rowTextHash(value string) string {
	sum := sha256.Sum256([]byte(value))
	return "sha256:" + hex.EncodeToString(sum[:4])
}

func serverErrors(err error) []*pgconn.PgError {
	if server, ok := err.(*pgconn.PgError); ok {
		return []*pgconn.PgError{server}
	}
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		var found []*pgconn.PgError
		for _, one := range joined.Unwrap() {
			found = append(found, serverErrors(one)...)
		}
		return found
	}
	if wrapped := errors.Unwrap(err); wrapped != nil {
		return serverErrors(wrapped)
	}
	return nil
}
