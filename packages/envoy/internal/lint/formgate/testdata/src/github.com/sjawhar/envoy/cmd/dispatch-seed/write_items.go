// Command dispatch-seed fills an empty database, its asks through a copy.
package main

import "github.com/jackc/pgx/v5"

func writeAsks(tx pgx.Conn, rows any) { // allowed: a writer formgate.AskOpeningWriterCensus names
	tx.CopyFrom(nil, pgx.Identifier{"asks"}, []string{"id", "state"}, rows)
}

func main() {}
