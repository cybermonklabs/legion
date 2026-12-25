package api

import (
	"net/http"

	"github.com/jackc/pgx/v5"
)

// BeginTxFunc answers the error its callback returns: here the mapped sentinel.
// corpus: mapping/begin-tx-func-callback
func (s *server) handleTxFunc(w http.ResponseWriter, r *http.Request) {
	err := pgx.BeginTxFunc(r.Context(), rowPool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		if r.Header.Get("Retired") != "" {
			return errRowRetired
		}
		return nil
	})
	if err != nil {
		s.writeHandlerError(w, r, err)
	}
}

func (s *server) judgeTxFunc(input string) (*ruleAtCall, error) { return nil, nil }

// The same, with a callback that returns only the database's own error.
// corpus: mapping/admitted-begin-tx-func-database-error
func (s *server) handleTxFuncExec(w http.ResponseWriter, r *http.Request) {
	err := pgx.BeginTxFunc(r.Context(), rowPool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		_, err := tx.Exec(r.Context(), "update rows set seen = true where key = $1", r.Header.Get("Key"))
		return err
	})
	if err != nil {
		s.writeHandlerError(w, r, err)
	}
}

func (s *server) judgeTxFuncExec(input string) (*ruleAtCall, error) { return nil, nil }
