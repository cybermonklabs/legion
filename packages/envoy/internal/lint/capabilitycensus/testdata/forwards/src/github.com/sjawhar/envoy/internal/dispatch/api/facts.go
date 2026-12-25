package api

import "context"

// The statements and calls the facts of the forwards census's stop of keep hold: the one deleter
// and the one inserter of kept_rows that the stop names, and the two callers of keepGate it names;
// one of each that it does not name (strayKept); a delete of asks, which Census.Undeleted lists
// (dropAsk); and two deletes of a table named at run time, one Census.UnreadDeletes lists
// (sweepKept) and one it does not (sweepAny).

func addKept(ctx context.Context, key string) error {
	_, err := rowPool.Exec(ctx, "insert into kept_rows (key) values ($1)", key)
	return keepGate(err)
}

func dropKept(ctx context.Context, key string) error {
	_, err := rowPool.Exec(ctx, "delete from kept_rows where key = $1", key)
	return keepGate(err)
}

func strayKept(ctx context.Context, key string) error {
	if _, err := rowPool.Exec(ctx, "insert into kept_rows (key) values ($1)", key); err != nil {
		return err
	}
	_, err := rowPool.Exec(ctx, "truncate kept_rows")
	return keepGate(err)
}

func dropAsk(ctx context.Context, id string) error {
	_, err := rowPool.Exec(ctx, "delete from asks where id = $1", id)
	return err
}

// keepGate returns err as it is given.
func keepGate(err error) error { return err }

// sweptTables are the tables sweepKept empties.
var sweptTables = []string{"kept_rows"}

// sweepKept deletes the rows of each table of sweptTables, a name it takes at run time, which its
// entry of Census.UnreadDeletes holds to sweptTables' own.
func sweepKept(ctx context.Context) error {
	for _, table := range sweptTables {
		if _, err := rowPool.Exec(ctx, "delete from "+table); err != nil {
			return err
		}
	}
	return nil
}

// sweepAny deletes from the table its caller names, which no entry holds.
func sweepAny(ctx context.Context, table string) error {
	_, err := rowPool.Exec(ctx, "delete from "+table+" where key = $1", "")
	return err
}
