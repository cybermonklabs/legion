package messagedrop

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
)

// CompareSQL compares each message with the comment of the same id. It only reads, and it runs before the migration that takes
// the messages out of the rules and after it. Each line of its answer is a name with a number, a time, an id, a build or a word
// of the script's own, and never a word of a post.
//
// It begins no transaction and sets no limit. So whoever runs the file with psql gives it one transaction, at repeatable read and
// read only, sets a statement_timeout, runs refusals.sql before it, and sets VERBOSITY to sqlstate, since an error of Postgres can
// quote a row. The first statement fails where a read rule hides a row of a table that the script reads from the login. Three things
// can be out of its sight without that, and their lines then say "not seen": the rows of going_request_posts, the column
// send_request_key, and the facts about writers and recipients on a database whose comments have no columns for them yet.
//
// The lines up to "compared" are the comparison. What follows is what else the message tables wait for, up to the line "ended".
//
//go:embed compare.sql
var CompareSQL string

// Difference names a message that is not whole as a comment, and what differs.
type Difference struct{ Message, Reason string }

// Comparison counts what Compare read, and has a Difference for each thing in which a message and its comment differ.
type Comparison struct {
	Messages, Attempts, Dismissals int64
	Differences                    []Difference
}

const (
	differenceLine = "difference, "
	lastLine       = "compared"
	notSeen        = "not seen"
)

// Compare runs the comparison of CompareSQL in tx. It fails where the login of tx does not see everything that the comparison
// reads, so an answer without a Difference says that no message differs.
func Compare(ctx context.Context, tx pgx.Tx) (Comparison, error) {
	var read Comparison
	counts := map[string]*int64{"messages": &read.Messages, "attempts": &read.Attempts, "dismissals": &read.Dismissals}
	for index, statement := range strings.SplitAfter(CompareSQL, ";\n") {
		lines, err := linesOf(ctx, tx, statement)
		if err != nil {
			return Comparison{}, fmt.Errorf("statement %d of the comparison of the messages: %w", index+1, err)
		}
		for _, line := range lines {
			if line.Name == lastLine {
				return read, nil
			}
			if line.Value == notSeen {
				return Comparison{}, fmt.Errorf("statement %d of the comparison of the messages: %s: %s", index+1, line.Name, line.Value)
			}
			if reason, differs := strings.CutPrefix(line.Name, differenceLine); differs {
				read.Differences = append(read.Differences, Difference{Message: line.Value, Reason: reason})
			}
			if count := counts[line.Name]; count != nil {
				if *count, err = strconv.ParseInt(line.Value, 10, 64); err != nil {
					return Comparison{}, fmt.Errorf("read the number of %s: %w", line.Name, err)
				}
			}
		}
	}
	return Comparison{}, errors.New("the comparison of the messages has no last line")
}

type compareLine struct{ Name, Value string }

func linesOf(ctx context.Context, tx pgx.Tx, statement string) ([]compareLine, error) {
	rows, err := tx.Query(ctx, statement)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[compareLine])
}
