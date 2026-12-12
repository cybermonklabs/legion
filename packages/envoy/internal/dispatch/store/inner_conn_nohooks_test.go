//go:build !testhooks

package store

import "github.com/jackc/pgx/v5"

// InnerConnForTest answers tx.Conn() in the production build's test binary, where a store
// transaction hides its connection from every caller: the store's own InnerConnForTest is the
// testhooks build's alone (tx_testhooks.go). This package's tests that reach a transaction's
// connection compile here, and run in the testhooks build, as CI runs them.
func InnerConnForTest(tx pgx.Tx) *pgx.Conn { return tx.Conn() }
