package advisorystore

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// TakeKey is one advisory key of a take, for a caller that builds its own statement over keys of
// several takes (store's turn queue). Text names the key, the same for every take of it: its row's
// name and the take's input, as the take spells it (in lower case where the key's SQL lowers it).
// SQL is the key as the arguments of an advisory lock function, one bigint or two int4s, with at
// most one placeholder, $1, which Args binds. Its key is the one each of its row's statements takes
// for the same input (TestEveryTakeKeyTakesItsRowsKey).
type TakeKey struct {
	Text string
	SQL  string
	Args []any

	row    *Row
	member string
	mode   Mode
}

// Row returns the take's row; its Name is the lock's class in the lock order.
func (t Take) Row() *Row { return t.row }

// Mode returns the mode of the take's statement: Exclusive, Shared, or Tried for an exclusive try.
func (t Take) Mode() Mode { return t.statement.Mode }

// Scope returns the scope of the take's statement.
func (t Take) Scope() Scope { return t.statement.Scope }

// Keys returns the take's keys, one for each distinct key and in the order the take holds them. A
// take whose keys only its statement's answer names (TryBacklinkCountsMarkedAsks) gives none.
func (t Take) Keys() []TakeKey {
	mode := t.statement.Mode
	if mode == Tried {
		mode = Exclusive
	}
	var keys []TakeKey
	for _, id := range t.members {
		input := id.key
		if id.row == &OwnerIssue || id.row == &OwnerArtifact || id.row == &OwnerProject {
			_, input, _ = strings.Cut(input, ":")
		}
		sql, args := keySQL(id.row.Key, input)
		keys = append(keys, TakeKey{Text: id.row.Name + "/" + input, SQL: sql, Args: args, row: id.row, member: id.key, mode: mode})
	}
	return keys
}

func keySQL(key Key, input string) (string, []any) {
	if key.Second.Form == 0 {
		return keyPartSQL(key.First, input, "int8")
	}
	first, firstArgs := keyPartSQL(key.First, input, "int4")
	second, secondArgs := keyPartSQL(key.Second, input, "int4")
	return first + ", " + second, append(firstArgs, secondArgs...)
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
		return "pg_catalog.hashtext($1)", []any{part.Text + input}
	case ExtendedHashInput:
		return "pg_catalog.hashtextextended($1, 0)", []any{part.Text + input}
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

func quoted(text string) string {
	return "'" + strings.ReplaceAll(text, "'", "''") + "'"
}

// Report records keys that a statement of the caller's own, built from TakeKey, took in tx's
// transaction. Call it right after that statement returns, with the keys it took in the order
// Postgres granted them, whether or not the caller's round of takes goes on: a waiting statement
// with tried false, a try with tried true. started and granted bound the statement's wait in
// Postgres alone, which is zero for a try. A key a try found busy, and the keys of a wait that was
// cut off, are no take, and are not reported.
//
// Each reported key that tx's transaction does not hold already starts a hold at granted, which
// the transaction's end, or the rollback of a savepoint begun before it, ends, as for a take the
// registry sends; each row among those keys observes one wait; and the recorder writes one line
// with those keys, in order, beside what the transaction held before them.
func Report(ctx context.Context, tx pgx.Tx, tried bool, started, granted time.Time, keys ...TakeKey) {
	state := tracked(tx.Conn())
	timers, rec := activeMetrics.Load(), recording()
	var held, takes []Taken
	var site string
	if rec {
		held, site = state.heldClasses(), callSite()
	}
	waited := map[*Row]bool{}
	for _, key := range keys {
		id := lockID{row: key.row, key: key.member, mode: key.mode}
		if state.holdsTransaction(id) {
			continue
		}
		h := &hold{row: key.row, started: granted}
		if timers != nil {
			if !waited[key.row] {
				observe(timers.wait, key.row, granted.Sub(started))
				waited[key.row] = true
			}
			h.metric = timers.hold
		}
		if rec {
			h.class, h.site = classOf(ctx, key.row, key.member), site
			takes = append(takes, Taken{h.class, h.site})
		}
		if state.tx == nil {
			state.tx = make(map[lockID]txHold)
		}
		state.tx[id] = txHold{h, len(state.savepoints)}
	}
	if len(takes) != 0 {
		write(Record{Takes: takes, Held: held, Tried: tried})
	}
}
