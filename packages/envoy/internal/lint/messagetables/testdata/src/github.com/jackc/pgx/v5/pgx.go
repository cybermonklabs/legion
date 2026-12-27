package pgx

type Tx interface {
	Exec(sql string, args ...any)
}
