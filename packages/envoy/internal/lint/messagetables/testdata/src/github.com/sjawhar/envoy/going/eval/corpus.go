package eval

import "github.com/jackc/pgx/v5"

func corpus(tx pgx.Tx) {
	tx.Exec("select count(*) from messages") // want `^messagetables: going/eval/corpus\.go: corpus names a message table .*"from messages"`
}
