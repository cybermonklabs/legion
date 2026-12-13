//go:build !testhooks

package store

import (
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// InnerConnForTest answers tx.Conn() in the production build's test binary, where a store
// transaction hides its connection from every caller: the store's own InnerConnForTest is the
// testhooks build's alone (tx_testhooks.go). This package's tests that reach a transaction's
// connection compile here, and run in the testhooks build, as CI runs them; here a store
// transaction's refusal (RefusedMethodError) becomes a panic that names the tag, and any other
// panic goes on as it was.
func InnerConnForTest(tx pgx.Tx) *pgx.Conn {
	defer func() {
		refused := recover()
		if err, ok := refused.(error); ok && errors.As(err, new(*RefusedMethodError)) {
			panic(fmt.Sprintf("store.InnerConnForTest reaches a store transaction's connection only in the testhooks build: run the test with -tags testhooks (%v)", err))
		}
		if refused != nil {
			panic(refused)
		}
	}()
	return tx.Conn()
}
