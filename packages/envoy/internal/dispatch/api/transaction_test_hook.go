package api

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// TestRegistryConnection takes a connection of the existing process registry pool. Only the
// transaction-log test hook uses it, and only a test-hooks process supplies it.
type TestRegistryConnection func(context.Context) (*pgxpool.Conn, error)

// transactionFixtureInput is the controlled transaction the logger's real-process proof asks for.
// Every selector is a fixed way in store.RunTransactionFixture, never caller-supplied SQL.
type transactionFixtureInput struct {
	Way    string `json:"way" required:"true"`
	HoldMS int64  `json:"hold_ms" required:"true"`
	Fail   bool   `json:"fail"`
	KeepMS int64  `json:"keep_ms"`
}

type transactionFixtureAnswer struct {
	Transactions []transactionFixtureTransaction `json:"transactions"`
	ProbeCode    string                          `json:"probe_code"`
	Error        string                          `json:"error"`
}

type transactionFixtureTransaction struct {
	PID          int       `json:"pid"`
	BackendStart time.Time `json:"backend_start"`
	VXID         string    `json:"vxid"`
	Tx           string    `json:"tx"`
}

// runTransactionFixture serves the process the request reached, never the test-hook fan-out.
// The route is mounted only with test hooks, and authentication precedes all fixture work.
func (s *server) runTransactionFixture(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	var input transactionFixtureInput
	if err := decodeJSONTestHook(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if input.Way == "" || input.HoldMS <= 0 || input.HoldMS > 30000 || input.KeepMS < 0 || input.KeepMS > 30000 ||
		(input.Way == "registry" && input.HoldMS >= 10000) {
		writeError(w, r, apicode.InvalidBody, "want a fixture way, hold_ms from 1 to 30000 (under 10000 for registry), and keep_ms from 0 to 30000")
		return
	}
	result, err := s.deps.Store.Pool.RunTransactionFixture(r.Context(), store.TransactionFixture{
		Way: input.Way, Hold: time.Duration(input.HoldMS) * time.Millisecond, Fail: input.Fail,
		Keep: time.Duration(input.KeepMS) * time.Millisecond, Registry: s.deps.TestRegistryConnection,
	})
	if errors.Is(err, store.ErrUnknownTransactionFixture) {
		writeError(w, r, apicode.InvalidBody, err.Error())
		return
	}
	answer := transactionFixtureAnswer{ProbeCode: result.ProbeCode, Transactions: []transactionFixtureTransaction{}}
	for _, transaction := range result.Transactions {
		answer.Transactions = append(answer.Transactions, transactionFixtureTransaction{
			PID: transaction.PID, BackendStart: transaction.BackendStart, VXID: transaction.VXID, Tx: transaction.Tx,
		})
	}
	if err != nil {
		// A failing implicit transaction is an expected fixture result, not an HTTP failure.
		answer.Error = err.Error()
	}
	WriteJSON(w, http.StatusOK, answer)
}
