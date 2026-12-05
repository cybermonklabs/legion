package legionbench

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// appendLog appends lines, each a line of a jsonlog file, to the file at path.
func appendLog(t *testing.T, path string, lines ...string) {
	t.Helper()
	file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatalf("open the log: %v", err)
	}
	defer file.Close()
	if _, err := file.WriteString(strings.Join(lines, "\n") + "\n"); err != nil {
		t.Fatalf("write the log: %v", err)
	}
}

// TestTheStatementLogHandsOnEachExecutionAfterTheOffset: ScanExecutions starts where FileSize said
// the log ended, so an execution written before that is not read, and hands on, in order, each
// execution after it: an extended-protocol execute and a simple query, with their statement, their
// detail and the fields their lines hold, an execution with no query id and no timestamp, and one
// whose query id is 0, among them, since which a bench keeps is its own to choose. A line that is
// no JSON, a parse or a bind line and a line that is no duration line are passed over. An error
// the caller returns ends the read with that error, and a log that is not there is refused.
func TestTheStatementLogHandsOnEachExecutionAfterTheOffset(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "postgres.json")
	appendLog(t, path, `{"timestamp":"2026-11-29 17:07:45.000 UTC","pid":1,"vxid":"1/1","message":"duration: 0.100 ms  statement: select 'before the offset'","query_id":5}`)
	offset, err := FileSize(path)
	if err != nil {
		t.Fatalf("FileSize: %v", err)
	}
	appendLog(t, path,
		`not a json line`,
		`{"timestamp":"2026-11-29 17:07:46.148 UTC","pid":41405,"vxid":"1/2","txid":0,"message":"duration: 0.779 ms  parse <unnamed>: select count(*) from eval_days where project_key = $1","query_id":802}`,
		`{"timestamp":"2026-11-29 17:07:46.148 UTC","pid":41405,"vxid":"1/2","txid":0,"message":"duration: 0.480 ms  bind <unnamed>: select count(*) from eval_days where project_key = $1","detail":"Parameters: $1 = oops","query_id":802}`,
		`{"timestamp":"2026-11-29 17:07:46.149 UTC","pid":41405,"vxid":"1/2","txid":0,"message":"duration: 0.014 ms  execute <unnamed>: select count(*) from eval_days where project_key = $1","detail":"Parameters: $1 = 'INFRA'","query_id":802}`,
		`{"pid":41406,"message":"duration: 0.020 ms  statement: select key, growth\nfrom issue_facts"}`,
		`{"timestamp":"2026-11-29 17:07:46.150 UTC","pid":41406,"vxid":"2/9","txid":753,"message":"connection authorized: user=postgres","query_id":0}`,
		`{"timestamp":"2026-11-29 17:07:46.151 UTC","pid":41407,"vxid":"3/4","txid":0,"message":"duration: 0.030 ms  execute S_1: select 1","query_id":0}`,
	)
	var handed []Execution
	if err := ScanExecutions(path, offset, func(execution Execution) error {
		handed = append(handed, execution)
		return nil
	}); err != nil {
		t.Fatalf("ScanExecutions: %v", err)
	}
	want := []Execution{
		{Timestamp: "2026-11-29 17:07:46.149 UTC", PID: 41405, VXID: "1/2", QueryID: 802,
			Text: "select count(*) from eval_days where project_key = $1", Detail: "Parameters: $1 = 'INFRA'"},
		{PID: 41406, Text: "select key, growth\nfrom issue_facts"},
		{Timestamp: "2026-11-29 17:07:46.151 UTC", PID: 41407, VXID: "3/4", Text: "select 1"},
	}
	if !slices.Equal(handed, want) {
		t.Errorf("ScanExecutions handed on\n%+v\nwant\n%+v", handed, want)
	}

	stop := errors.New("the caller's own refusal")
	calls := 0
	if err := ScanExecutions(path, offset, func(Execution) error { calls++; return stop }); !errors.Is(err, stop) || calls != 1 {
		t.Errorf("ScanExecutions whose caller refuses the first execution answered %v after %d calls, want the caller's error after 1", err, calls)
	}
	if err := ScanExecutions(filepath.Join(t.TempDir(), "missing.json"), 0, func(Execution) error { return nil }); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("ScanExecutions of a log that is not there answered %v, want its refusal for a file that does not exist", err)
	}
}

// TestAParameterDetailReadsEachLiteralAsSQLWritesIt: ParseParameters reads $1, $2, … in order, each
// literal as SQL writes it, quoted with its inner quotes doubled, or NULL, so a quoted literal that
// holds a comma, a doubled quote and text that looks like the next parameter stays one literal. A
// detail that names no parameters holds none. Parameters not numbered from 1 in order, a literal
// with no closing quote and one neither quoted nor NULL are refused, naming the parameter's index.
func TestAParameterDetailReadsEachLiteralAsSQLWritesIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		detail string
		want   []string
	}{
		{"", nil},
		{"the detail of another statement", nil},
		{"Parameters: $1 = 'INFRA'", []string{"'INFRA'"}},
		{"Parameters: $1 = 'INFRA', $2 = NULL, $3 = 'it''s, $4 = ''x'''", []string{"'INFRA'", "NULL", "'it''s, $4 = ''x'''"}},
		{"Parameters: $1 = NULL, $2 = '{INFRA-1,INFRA-2}'", []string{"NULL", "'{INFRA-1,INFRA-2}'"}},
	} {
		got, err := ParseParameters(row.detail)
		if err != nil || !slices.Equal(got, row.want) {
			t.Errorf("ParseParameters(%q) = %q, %v; want %q", row.detail, got, err, row.want)
		}
	}
	for _, row := range []struct {
		detail string
		index  int
	}{
		{"Parameters: $2 = 'x'", 1},
		{"Parameters: $1 = 'x', $3 = 'y'", 2},
		{"Parameters: $1 = 'x', $2 = 'unclosed", 2},
		{"Parameters: $1 = 42", 1},
	} {
		named := fmt.Sprintf("parameter %d ", row.index)
		if got, err := ParseParameters(row.detail); err == nil || !strings.Contains(err.Error(), named) {
			t.Errorf("ParseParameters(%q) = %q, %v; want a refusal naming parameter %d", row.detail, got, err, row.index)
		}
	}
}

// TestTheMedianOfRunsLeavesTheirOrder: Median is the middle value of an odd count and the mean of
// the two middle values of an even one, whatever their order, and leaves the values in the order
// the caller holds them, its runs' order; with no value it is -1.
func TestTheMedianOfRunsLeavesTheirOrder(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		values []float64
		want   float64
	}{
		{[]float64{5, 1, 4, 2}, 3},
		{[]float64{3, 9, 1}, 3},
		{[]float64{7}, 7},
		{[]float64{}, -1},
		{nil, -1},
	} {
		held := slices.Clone(row.values)
		if got := Median(row.values); got != row.want {
			t.Errorf("Median(%v) = %v, want %v", held, got, row.want)
		}
		if !slices.Equal(row.values, held) {
			t.Errorf("Median reordered the runs %v to %v", held, row.values)
		}
	}
}
