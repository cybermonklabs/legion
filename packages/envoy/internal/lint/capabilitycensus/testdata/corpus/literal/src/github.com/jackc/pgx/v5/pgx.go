// Package pgx stands in for pgx: the not-found error a read answers and a row.
package pgx

import "errors"

// ErrNoRows is the error a read answers where it finds no row.
var ErrNoRows = errors.New("no rows in result set")

type Row interface{ Scan(dest ...any) error }
