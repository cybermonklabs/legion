//go:build testhooks

package checks_test

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

func TestCheckBlockIgnoresOnlyTheBranchesAttribute(t *testing.T) {
	t.Parallel()
	const before = `:::check{#k1 run="env branches='before' go test ./..." branches="work"}` + "\nRun with branches=before.\n:::"
	for _, row := range []struct {
		name, after string
		equal       bool
	}{
		{"branches only", `:::check{#k1 run="env branches='before' go test ./..."}` + "\nRun with branches=before.\n:::", true},
		{"attribute value", `:::check{#k1 run="env branches='after' go test ./..."}` + "\nRun with branches=before.\n:::", false},
		{"body text", `:::check{#k1 run="env branches='before' go test ./..."}` + "\nRun with branches=after.\n:::", false},
		{"respelled body", `:::check{#k1 run="env branches='before' go test ./..." branches="work"}` + "\nRun with branches=before\\.\n:::", true},
		{"respelled body and branches", `:::check{#k1 run="env branches='before' go test ./..."}` + "\nRun with branches=before\\.\n:::", true},
		{"body marks", `:::check{#k1 run="env branches='before' go test ./..."}` + "\nRun with *branches*=before.\n:::", false},
		{"quoted, branches only", `:::check{#k1 run="env branches='before' go test ./..."}` + "\n> Run with branches=before.\n> :::", true},
		{"quoted, body text", `:::check{#k1 run="env branches='before' go test ./..."}` + "\n> Run with branches=after.\n> :::", false},
		{"in a list item, respelled", `:::check{#k1 run="env branches='before' go test ./..."}` + "\n  Run with branches=before\\.\n  :::", true},
		{"malformed block", `:::check{#k1 run="env branches='before' go test ./..."` + "\nRun with branches=before.\n:::", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := docs.EqualCheckWords(before, row.after); got != row.equal {
				t.Errorf("equalCheckWords = %t, want %t", got, row.equal)
			}
		})
	}
}

func TestACheckBodyWithAReferenceIsComparedAsWritten(t *testing.T) {
	t.Parallel()
	const open = `:::check{#k1 run="go test ./..."}` + "\n"
	for _, row := range []struct{ name, reference, literal string }{
		{"a footnote reference", "Run it.[^1]", `Run it.\[^1]`},
		{"a link reference", "Run [it][b].", `Run \[it\]\[b\].`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if docs.EqualCheckWords(open+row.reference+"\n:::", open+row.literal+"\n:::") {
				t.Errorf("EqualCheckWords(%q, %q) = true, want false: the reference and the literal text are other words", row.reference, row.literal)
			}
		})
	}
}

func TestAQuotedCheckWhoseBodyHoldsABracketKeepsItsWords(t *testing.T) {
	t.Parallel()
	const open = `:::check{#k1 run="go test ./..."}`
	for _, row := range []struct{ name, top, placed string }{
		{"in a block quote", open + "\nRun `args[0]` at the head.\n:::", open + "\n> Run `args[0]` at the head.\n> :::"},
		{"in a list item", open + "\nRun `args[0]` at the head.\n:::", open + "\n  Run `args[0]` at the head.\n  :::"},
		{"in a list in a block quote", open + "\nRead [a](https://example.com).\n:::", open + "\n>   Read [a](https://example.com).\n>\n>   :::"},
		{"with a line feed after it", open + "\nRead [a](https://example.com).\n:::", open + "\n> Read [a](https://example.com).\n> :::\n"},
		{"with carriage returns", open + "\nRead [a](https://example.com).\n:::", open + "\r\nRead [a](https://example.com).\r\n:::"},
		{"with a longer closing fence", open + "\nRead [a](https://example.com).\n:::", open + "\nRead [a](https://example.com).\n:::::"},
		{"with spaces after the closing fence", open + "\nRead [a](https://example.com).\n:::", open + "\nRead [a](https://example.com).\n:::   "},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if !docs.EqualCheckWords(row.top, row.placed) {
				t.Errorf("EqualCheckWords(%q, %q) = false, want true: the same check %s", row.top, row.placed, row.name)
			}
		})
	}
}

func TestAHistoricalCheckTextReadErrorDoesNotBecomeAComparison(t *testing.T) {
	t.Parallel()
	check := &displaymodel.CheckBlock{ArtifactID: "a", BlockID: "k1", Version: 2, SHA256: "digest-2"}
	result := &displaymodel.CheckResult{CheckVersion: 1, CheckSHA256: "digest-1"}
	readFailure := errors.New("historical check text read failed")
	q := &checkWordsQueryer{historicalError: readFailure}
	var memo docs.CheckWordsMemo
	moved, err := memo.Moved(t.Context(), q, check, result)
	if !errors.Is(err, readFailure) {
		t.Fatalf("moved %t, error %v; want the historical read error", moved, err)
	}
	q.historicalError = nil
	moved, err = memo.Moved(t.Context(), q, check, result)
	if err != nil || moved {
		t.Fatalf("after retry: moved %t, error %v; want false and no error", moved, err)
	}
}

type checkWordsQueryer struct {
	historicalError error
}

func (*checkWordsQueryer) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return nil, errors.New("unexpected row-set query")
}

func (q *checkWordsQueryer) QueryRow(_ context.Context, _ string, args ...any) pgx.Row {
	version := args[2].(int)
	return checkWordsRow(func(dest ...any) error {
		const body = "\nThe server builds.\n:::"
		var text string
		switch version {
		case 1:
			if q.historicalError != nil {
				return q.historicalError
			}
			text = `:::check{#k1 run="go test ./..."}` + body
		case 2:
			text = `:::check{#k1 run="go test ./..." branches="work"}` + body
		default:
			return errors.New("unexpected check version")
		}
		*dest[0].(*string) = text
		return nil
	})
}

type checkWordsRow func(...any) error

func (r checkWordsRow) Scan(dest ...any) error {
	return r(dest...)
}
