package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The board's two reads of the stored facts, as a statement log's execute lines hold them.
const (
	openRead   = "select key, growth from issue_facts where project_key = $1 and closed_at is null"
	closedRead = "select key, growth from issue_facts where project_key = $1 and root_key = any($3) and closed_at is not null union all select key, growth from issue_facts where project_key = $1 and key = any($2) and closed_at is not null"
)

// writeLog writes lines, each a line of a jsonlog file, to a file of the test's own and answers its
// path.
func writeLog(t *testing.T, lines ...string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "postgres.json")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatalf("write the log: %v", err)
	}
	return path
}

// TestTheFactsReadIsTheLastOfEachOfTheBoardsReads: readFactsReads takes each of the board's two
// reads of the stored facts from the statement log whether or not its line names a query id or a
// timestamp, as a Postgres that computes no query id writes it, and keeps the last of each. It
// reads the parameters of those two reads alone, so another statement whose parameters do not
// parse fails nothing, while a read of the board's whose parameters do not parse fails the read. A
// log that holds one of the two reads and not the other holds no pair.
func TestTheFactsReadIsTheLastOfEachOfTheBoardsReads(t *testing.T) {
	t.Parallel()
	path := writeLog(t,
		`{"pid":7,"message":"duration: 0.400 ms  execute <unnamed>: `+openRead+`","detail":"Parameters: $1 = 'INFRA'","query_id":0}`,
		`{"timestamp":"2026-11-29 17:07:46.149 UTC","pid":7,"message":"duration: 0.100 ms  execute <unnamed>: select 1 where $1","detail":"Parameters: $1 = true"}`,
		`{"pid":8,"message":"duration: 0.900 ms  execute <unnamed>: `+closedRead+`","detail":"Parameters: $1 = 'INFRA', $2 = '{INFRA-7}', $3 = '{INFRA-1,INFRA-2}'"}`,
		`{"pid":7,"message":"duration: 0.300 ms  execute <unnamed>: `+openRead+`","detail":"Parameters: $1 = 'OPS'"}`,
	)
	got, err := readFactsReads(path, 0)
	if err != nil {
		t.Fatalf("readFactsReads of a log whose other statement's parameters do not parse: %v", err)
	}
	if got == nil || got.Open.SQL != openRead || !slices.Equal(got.Open.Params, []string{"'OPS'"}) ||
		got.Closed.SQL != closedRead || !slices.Equal(got.Closed.Params, []string{"'INFRA'", "'{INFRA-7}'", "'{INFRA-1,INFRA-2}'"}) {
		t.Errorf("readFactsReads read %+v; want the last open read, with 'OPS', and the closed read with its three parameters", got)
	}

	if got, err := readFactsReads(writeLog(t, `{"message":"duration: 0.400 ms  execute <unnamed>: `+openRead+`","detail":"Parameters: $1 = 'INFRA'"}`), 0); got != nil || err != nil {
		t.Errorf("readFactsReads of a log holding the open read alone answered %+v and %v, want no pair and no error", got, err)
	}

	broken := writeLog(t,
		`{"message":"duration: 0.400 ms  execute <unnamed>: `+openRead+`","detail":"Parameters: $1 = INFRA"}`,
		`{"message":"duration: 0.900 ms  execute <unnamed>: `+closedRead+`","detail":"Parameters: $1 = 'INFRA', $2 = '{}', $3 = '{}'"}`,
	)
	if got, err := readFactsReads(broken, 0); got != nil || err == nil {
		t.Errorf("readFactsReads of a board's read whose parameters do not parse answered %+v and %v, want its refusal", got, err)
	}
}
