package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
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

// flattenedCauses are the errors of the server that reach a command with a cause that the server
// prints and does not wrap. That text can quote a row, and nothing in it tells where, so a message
// ends with the error's own words. The copy itself puts errDocumentUnread in place of what the
// server's readers of a document's text answer.
var flattenedCauses = []error{
	versions.ErrRewriteUnread,
	docs.ErrServiceUnavailable,
}

// withoutRowText returns err with a text that a log may hold. PostgreSQL's message can quote the
// value that it refused, so the text gives in its place the SQLSTATE and the table, column,
// constraint or line that PostgreSQL names. The migrations' runner writes PostgreSQL's detail, a key's
// values, into its own words, which stay without it. The returned error wraps err.
func withoutRowText(err error) error {
	text := withoutFlattenedCause(err)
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
		if server.Detail != "" {
			text = strings.ReplaceAll(text, server.Detail, "(PostgreSQL's detail is left out.)")
		}
	}
	return rowTextError{text: text, err: err}
}

// withoutFlattenedCause is err's text up to the end of the first of flattenedCauses in it. Of several
// errors joined into one, each keeps its own part.
func withoutFlattenedCause(err error) string {
	text := err.Error()
	for part := err; part != nil; part = errors.Unwrap(part) {
		joined, ok := part.(interface{ Unwrap() []error })
		if !ok {
			continue
		}
		whole, kept := []string{}, []string{}
		for _, one := range joined.Unwrap() {
			whole, kept = append(whole, one.Error()), append(kept, withoutFlattenedCause(one))
		}
		if lines := strings.Join(whole, "\n"); lines == part.Error() {
			return strings.Replace(text, lines, strings.Join(kept, "\n"), 1)
		}
		break
	}
	end := len(text)
	for _, server := range flattenedCauses {
		if at := strings.Index(text, server.Error()); at >= 0 && errors.Is(err, server) {
			end = min(end, at+len(server.Error()))
		}
	}
	return text[:end]
}

// lastLineLimit is how many characters of a stop's causes its one line in a log holds.
const lastLineLimit = 4000

// onOneLine joins the lines of a message, each of them a cause, for a reader who has the last line of a
// log alone. The causes past lastLineLimit are counted in their place.
func onOneLine(message string) string {
	var causes []string
	for line := range strings.Lines(message) {
		if line = strings.TrimSpace(line); line != "" {
			causes = append(causes, line)
		}
	}
	var line []rune
	for i, cause := range causes {
		switch {
		case i == 0:
		case line[len(line)-1] == ':':
			cause = " " + cause
		default:
			cause = "; " + cause
		}
		next := append(line, []rune(cause)...)
		if len(next) > lastLineLimit {
			if i > 0 {
				return fmt.Sprintf("%s; and %d more", string(line), len(causes)-i)
			}
			return fmt.Sprintf("%s ... and %d more characters", string(next[:lastLineLimit]), len(next)-lastLineLimit)
		}
		line = next
	}
	return string(line)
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
