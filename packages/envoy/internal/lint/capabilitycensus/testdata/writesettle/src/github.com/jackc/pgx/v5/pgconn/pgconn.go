// Package pgconn stands in for pgconn's error, whose code and constraint a write's mapping reads.
package pgconn

type PgError struct {
	Code           string
	ConstraintName string
	Message        string
}

func (e *PgError) Error() string { return e.Message }
