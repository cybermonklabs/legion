package main

import (
	"context"
	"fmt"
	"regexp"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/legion/legionbench"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The board's reads of the stored facts as the server ran them, with the arguments each was bound
// with, taken from Postgres's statement log (log_min_duration_statement 0, in jsonlog), so the
// facts reads' plans and times are measured on the statements a request of the board ran, with
// the board's keys and roots, as TestTheBoardsFactsReadUnderAGenericPlanStaysWithinItsBudget takes
// them from its traced pool.

// factsRead is one of the board's reads of the stored facts as the statement log holds it: its
// text and its parameters' literals, in order.
type factsRead struct {
	SQL    string   `json:"sql"`
	Params []string `json:"params"`
}

// factsReads is the board's two reads of the stored facts: of the project's open rows
// (legionfacts.ReadOpen), and of the closed rows of the trees and the cards it shows
// (legionfacts.ReadShownClosed).
type factsReads struct {
	Open   factsRead `json:"open"`
	Closed factsRead `json:"closed"`
}

// openFactsReadStatement and closedFactsReadStatement match the board's two reads of the stored
// facts: the board's columns (growth the last of them) of the open rows alone, which the facts
// consumer's own read of the open rows (its issue keys alone) does not match, and of the closed
// rows of the trees by root and of the cards by key, the two arms of issue_facts keyed on
// closed_at.
var (
	openFactsReadStatement   = regexp.MustCompile(`(?s)\bgrowth\s+from issue_facts\s+where project_key = \$1 and closed_at is null\s*$`)
	closedFactsReadStatement = regexp.MustCompile(`(?s)\bgrowth\s+from issue_facts\s+where project_key = \$1 and root_key = any\(\$3\) and closed_at is not null\b.*\bunion all\b`)
)

// captureFactsReads turns the statement log on (legionbench.SetStatementLog), has read make the
// board's request, turns the log off, and answers the two facts reads the log holds from that
// request, waiting up to a minute for the logging collector to write them.
func captureFactsReads(ctx context.Context, pool *store.Pool, pgLog string, read func() error) (factsReads, error) {
	offset, err := legionbench.FileSize(pgLog)
	if err != nil {
		return factsReads{}, fmt.Errorf("read the statement log's size: %w", err)
	}
	if err := legionbench.SetStatementLog(ctx, pool, true); err != nil {
		return factsReads{}, err
	}
	// The reload reaches each backend at its next command; a moment lets the server's pooled
	// connections take it before the request.
	time.Sleep(time.Second)
	readErr := read()
	if err := legionbench.SetStatementLog(ctx, pool, false); err != nil {
		return factsReads{}, err
	}
	if readErr != nil {
		return factsReads{}, readErr
	}
	deadline := time.Now().Add(time.Minute)
	for {
		found, err := readFactsReads(pgLog, offset)
		if err != nil || found != nil {
			if found == nil {
				return factsReads{}, err
			}
			return *found, err
		}
		if time.Now().After(deadline) {
			return factsReads{}, fmt.Errorf("the statement log %s holds no pair of the board's reads of issue_facts a minute after its request", pgLog)
		}
		time.Sleep(time.Second)
	}
}

// readFactsReads answers the last of each of the board's two reads of the stored facts the
// jsonlog file at path holds after offset, nil where it holds no pair of them. It takes every
// execution the log holds (legionbench.ScanExecutions), with a query id or none and a timestamp or
// none, and reads the parameters of the board's two reads alone, so no other statement's detail
// can fail the read.
func readFactsReads(path string, offset int64) (*factsReads, error) {
	var open, closed *factsRead
	err := legionbench.ScanExecutions(path, offset, func(execution legionbench.Execution) error {
		into := &open
		switch {
		case openFactsReadStatement.MatchString(execution.Text):
		case closedFactsReadStatement.MatchString(execution.Text):
			into = &closed
		default:
			return nil
		}
		params, err := legionbench.ParseParameters(execution.Detail)
		if err != nil {
			return fmt.Errorf("read the parameters of the board's facts read: %w", err)
		}
		*into = &factsRead{SQL: execution.Text, Params: params}
		return nil
	})
	if err != nil || open == nil || closed == nil {
		return nil, err
	}
	return &factsReads{Open: *open, Closed: *closed}, nil
}
