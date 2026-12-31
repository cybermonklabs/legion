package advisorystore

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// TakeKey is one advisory key of a transaction take, for a caller that builds its own statement
// over keys of several takes (store's turn queue). Text names the key, the same for every take of
// it: its row's name and the take's input, as the take spells it. SQL is the key as the arguments
// of an advisory lock function, one bigint or two int4s, with at most one placeholder, $1, which
// Args binds: the take's own argument where the row's key form transforms it in Postgres, so
// Postgres folds it as the row's statements do, and else the input as the take spells it. Its key
// is the one each of its row's statements takes for the same input
// (TestEveryTakeKeyTakesItsRowsKey).
type TakeKey struct {
	Text string
	SQL  string
	Args []any

	row    *Row
	member string
	mode   Mode
}

// Row returns the key's row; its Name is the lock's class in the lock order.
func (k TakeKey) Row() *Row { return k.row }

// Row returns the take's row; its Name is the lock's class in the lock order. A take of several
// owners (OwnerLocks), whose keys can belong to the issue, artifact and project rows, returns the
// issue's row, and each of its keys names its own (TakeKey.Row).
func (t Take) Row() *Row { return t.row }

// Mode returns the mode of the take's statement: Exclusive, Shared, or Tried for an exclusive try.
func (t Take) Mode() Mode { return t.statement.Mode }

// Scope returns the scope of the take's statement.
func (t Take) Scope() Scope { return t.statement.Scope }

// Keys returns the keys of a transaction take, each key once, in the order its constructor names
// them; Postgres may take them in another. A take whose keys only its statement's answer names
// (TryBacklinkCountsMarkedAsks) gives none. It panics for a take held for a session.
func (t Take) Keys() []TakeKey {
	if t.statement.Scope != Transaction {
		panic("advisorystore: a session take of " + t.row.Name + " gives no keys")
	}
	mode := t.statement.Mode
	if mode == Tried {
		mode = Exclusive
	}
	var keys []TakeKey
	seen := map[string]bool{}
	for _, id := range t.members {
		input := id.key
		if id.row == &OwnerIssue || id.row == &OwnerArtifact || id.row == &OwnerProject {
			_, input, _ = strings.Cut(input, ":")
		}
		text := id.row.Name + "/" + input
		if seen[text] {
			continue
		}
		seen[text] = true
		sql, args := keySQL(id.row.Key, input)
		if transformed(id.row.Key) && t.keys == nil && len(t.args) == 1 {
			args = t.args
		}
		keys = append(keys, TakeKey{Text: text, SQL: sql, Args: args, row: id.row, member: id.key, mode: mode})
	}
	return keys
}

func keySQL(key Key, input string) (string, []any) {
	if key.Second.Form == 0 {
		return keyPartSQL(key.First, input, "int8")
	}
	if inputPart(key.First) && inputPart(key.Second) {
		panic("advisorystore: a key of two inputs has no one-placeholder form")
	}
	first, firstArgs := keyPartSQL(key.First, input, "int4")
	second, secondArgs := keyPartSQL(key.Second, input, "int4")
	return first + ", " + second, append(firstArgs, secondArgs...)
}

func inputPart(part KeyPart) bool {
	return part.Form == HashInput || part.Form == ExtendedHashInput || part.Form == InputNumber
}

func transformed(key Key) bool {
	return key.First.Transform != 0 || key.Second.Transform != 0
}

func keyPartSQL(part KeyPart, input, width string) (string, []any) {
	switch part.Form {
	case Literal:
		return "(" + strconv.FormatInt(part.Number, 10) + ")::pg_catalog." + width, nil
	case HashLiteral:
		return "pg_catalog.hashtext(" + quoted(part.Text) + ")", nil
	case ExtendedHashLiteral:
		return "pg_catalog.hashtextextended(" + quoted(part.Text) + ", 0)", nil
	case HashInput:
		return "pg_catalog.hashtext(" + hashed(part) + ")", []any{input}
	case ExtendedHashInput:
		return "pg_catalog.hashtextextended(" + hashed(part) + ", 0)", []any{input}
	case InputNumber:
		number, err := strconv.ParseInt(input, 10, 64)
		if err != nil {
			panic("advisorystore: a numbered key's input is no number: " + input)
		}
		return "$1::pg_catalog.int8", []any{number}
	case BackendPID:
		return "pg_catalog.pg_backend_pid()", nil
	}
	panic("advisorystore: unknown key form")
}

func hashed(part KeyPart) string {
	value := "$1"
	if part.Transform == LowerBTrim {
		value = "pg_catalog.lower(pg_catalog.btrim($1))"
	}
	if part.Text == "" {
		return value
	}
	return quoted(part.Text) + " || " + value
}

func quoted(text string) string {
	return "'" + strings.ReplaceAll(text, "'", "''") + "'"
}

// Reported is what a statement of the caller's own, built from TakeKey, did with keys of one row and
// one mode. Tried says the statement tried and did not wait; Took that it took the keys reported,
// false for a try that found them busy and for a statement that failed or was cut off. Sent and
// Answered are the client's clock just before the statement went out and when its answer or its
// failure arrived.
type Reported struct {
	Tried, Took    bool
	Sent, Answered time.Time
}

var errNotTaken = errors.New("advisorystore: a reported statement took no key")

// Report records what a statement of the caller's own did with keys of one row and one mode in tx's
// transaction. Call it right after that statement returns, whether or not the caller's round of
// takes goes on, once for each row and mode the statement covered, in the order Postgres granted
// them: each report's record holds the rows reported before it, so their order is the edge the
// lock order learns.
//
// The registry treats the keys as one statement of its own: the row observes one wait, from Sent
// to Answered, if any key was not held already. When the statement took them, on a connection with
// the registry's tracer the keys that were not held share one hold from Answered, which the
// transaction's end, or the rollback of a savepoint begun before it, ends, and the recorder writes
// the row as one take, tried or not, beside what the transaction held. A statement that took none
// of them starts no hold and records nothing, as the registry's own take that answers false or
// fails. It panics for keys of two rows or two modes.
func Report(ctx context.Context, tx pgx.Tx, r Reported, keys ...TakeKey) {
	if len(keys) == 0 {
		return
	}
	row, mode := keys[0].row, keys[0].mode
	members := make([]string, 0, len(keys))
	for _, key := range keys {
		if key.row != row || key.mode != mode {
			panic("advisorystore: a report of keys of " + row.Name + " and " + key.row.Name + " or of two modes")
		}
		members = append(members, key.member)
	}
	a := &attempt{
		take:        Take{row: row, statement: Statement{Mode: mode, Scope: Transaction}, keys: members},
		metrics:     activeMetrics.Load(),
		started:     r.Sent,
		reportedTry: r.Tried,
	}
	conn := tx.Conn()
	state, _ := conn.PgConn().CustomData()[stateKey].(*connection)
	if state != nil && recording() {
		a.site = callSite()
	}
	var err error
	if !r.Took {
		err = errNotTaken
	}
	a.finish(ctx, conn, state, r.Answered, err, false)
}
