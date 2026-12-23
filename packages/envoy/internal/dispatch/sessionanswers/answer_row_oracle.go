package sessionanswers

import (
	"bytes"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// compareAnswerRows holds got, what query answered as subject, to want, what mainQuery answered: the
// same columns, and the same rows in the same order, each column the same bytes the server sent
// and null only where main's is. The command outcome and targeted columns have no counterpart in
// main's query. row_answer, the ask row's own answer beside answer, is held to main's answer before
// it is removed: query reads answer off the ask's node where main's read the row's.
func compareAnswerRows(report func(string, ...any), subject string, got, want answerRows) {
	for _, added := range []string{"command_outcome", "targeted"} {
		index := got.column(added)
		if index < 0 {
			report("%s answers no %s column", subject, added)
			return
		}
		got = got.without(index)
	}
	rowAnswer, answer := got.column("row_answer"), want.column("answer")
	if rowAnswer < 0 || answer < 0 || got.columns[rowAnswer] != "row_"+want.columns[answer] {
		report("%s answers the columns %v, want main's %v with a row_answer of the type of main's answer", subject, got.columns, want.columns)
		return
	}
	rows := got.without(rowAnswer)
	if !slices.Equal(rows.columns, want.columns) {
		report("%s answers the columns %v without row_answer, want main's %v", subject, rows.columns, want.columns)
		return
	}
	if len(rows.raw) != len(want.raw) {
		report("%s answers %d rows, want main's %d:\n%s\nmain's:\n%s", subject, len(rows.raw), len(want.raw), got, want)
		return
	}
	same := func(a, b []byte) bool { return bytes.Equal(a, b) && (a == nil) == (b == nil) }
	for row := range want.raw {
		if !same(got.raw[row][rowAnswer], want.raw[row][answer]) {
			report("%s answers row %d's row_answer as %v, want main's answer %v", subject, row,
				got.values[row][rowAnswer], want.values[row][answer])
		}
		for column := range want.raw[row] {
			if !same(rows.raw[row][column], want.raw[row][column]) {
				report("%s answers row %d's %s as %v, want main's %v", subject, row, want.columns[column],
					rows.values[row][column], want.values[row][column])
			}
		}
	}
}

// answerRows is what an answers statement answered: its columns, by name and type, and each row
// both as the bytes the server sent and as pgx decodes them, which a failure prints.
type answerRows struct {
	columns []string
	raw     [][][]byte
	values  [][]any
}

func (r answerRows) String() string {
	var text strings.Builder
	for _, row := range r.values {
		fmt.Fprintf(&text, "  %v\n", row)
	}
	return text.String()
}

// column answers the index of r's column named name, or -1 where r has none.
func (r answerRows) column(name string) int {
	return slices.IndexFunc(r.columns, func(column string) bool { return strings.HasPrefix(column, name+" (type ") })
}

// without answers r with its column at index taken out of its columns and of each row. It leaves
// r's own slices as they are.
func (r answerRows) without(index int) answerRows {
	out := answerRows{columns: slices.Concat(r.columns[:index], r.columns[index+1:])}
	for row := range r.raw {
		out.raw = append(out.raw, slices.Concat(r.raw[row][:index], r.raw[row][index+1:]))
		out.values = append(out.values, slices.Concat(r.values[row][:index], r.values[row][index+1:]))
	}
	return out
}

// Use the production encoding as text because the plan reader writes string arguments as
// SQL literals for PREPARE/EXECUTE. The current statement casts it to jsonb.
var serverVisibility = string(access.VisibilityArgument(*model.ServerViewer))

// Only current statements bind visibility; the frozen main query takes three arguments.
func answerRowArguments(session string, since time.Time, viewer ...string) []any {
	args := make([]any, 0, 3+len(viewer))
	args = append(args, session, since, contracts.LegacyAgentSubject(session))
	for _, visibility := range viewer {
		args = append(args, visibility)
	}
	return args
}

// queryAnswerRows runs either SQL text with its arguments and collects its raw rows.
func queryAnswerRows(ctx context.Context, database *store.Store, statement, session string, since time.Time, viewer ...string) (answerRows, error) {
	rows, err := database.Pool.Query(ctx, statement, answerRowArguments(session, since, viewer...)...)
	if err != nil {
		return answerRows{}, fmt.Errorf("read %s's answers: %w", session, err)
	}
	defer rows.Close()
	var answered answerRows
	for _, field := range rows.FieldDescriptions() {
		answered.columns = append(answered.columns, fmt.Sprintf("%s (type %d)", field.Name, field.DataTypeOID))
	}
	for rows.Next() {
		raw := make([][]byte, 0, len(answered.columns))
		for _, value := range rows.RawValues() {
			raw = append(raw, bytes.Clone(value))
		}
		values, err := rows.Values()
		if err != nil {
			return answerRows{}, fmt.Errorf("decode %s's answers: %w", session, err)
		}
		answered.raw = append(answered.raw, raw)
		answered.values = append(answered.values, values)
	}
	if err := rows.Err(); err != nil {
		return answerRows{}, fmt.Errorf("read %s's answers: %w", session, err)
	}
	return answered, nil
}
