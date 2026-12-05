package legionbench

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The instrument both benches measure with (the package comment names them). Postgres's statement
// log (log_min_duration_statement 0, in jsonlog) holds each statement a server ran with the
// literals it was bound with; what each bench takes from it, and in what order it filters and
// reads it, is its own.

// SetStatementLog turns Postgres's log of every statement, with its parameters, on, or resets
// log_min_duration_statement to the server's own setting, and reloads the configuration. It sets
// the whole server's configuration (alter system), so the role must be a superuser.
func SetStatementLog(ctx context.Context, pool *store.Pool, on bool) error {
	change := `alter system reset log_min_duration_statement`
	if on {
		change = `alter system set log_min_duration_statement = 0`
	}
	if _, err := pool.Exec(ctx, change); err != nil {
		return fmt.Errorf("set the statement log (the role must be a superuser): %w", err)
	}
	if _, err := pool.Exec(ctx, `select pg_reload_conf()`); err != nil {
		return fmt.Errorf("reload Postgres's configuration: %w", err)
	}
	return nil
}

// FileSize is how long path is now, where a later read of what was appended to it starts.
func FileSize(path string) (int64, error) {
	info, err := os.Stat(path)
	if err != nil {
		return 0, err
	}
	return info.Size(), nil
}

// Execution is one execution the statement log holds: a jsonlog line whose message is the duration
// line of an extended-protocol execute or of a simple query. Text is the statement it ran and
// Detail the line's detail, which holds its parameters where it was bound with any
// (ParseParameters). The other fields are the line's own as Postgres wrote them, each zero or empty
// where the line holds none: its timestamp, the backend that ran it (PID), its virtual transaction
// id (VXID), the transaction id that transaction holds (TxID) and its query id (QueryID, zero where
// the server computes none).
type Execution struct {
	Timestamp string
	PID       int64
	VXID      string
	TxID      int64
	QueryID   int64
	Text      string
	Detail    string
}

// executed matches a duration line's statement: an extended-protocol execute or a simple query.
var executed = regexp.MustCompile(`(?s)^duration: [0-9.]+ ms  (?:execute [^:]*|statement): (.*)$`)

// ScanExecutions hands each every execution the jsonlog file at path holds after offset, in the
// file's order, and returns the first error each returns, or the read's own. It passes over a line
// that is no JSON object of a jsonlog line's fields and one whose message is no execution's
// duration line, a parse's or a bind's among them; it filters on no other field.
func ScanExecutions(path string, offset int64, each func(Execution) error) error {
	file, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open the statement log: %w", err)
	}
	defer file.Close()
	if _, err := file.Seek(offset, io.SeekStart); err != nil {
		return err
	}
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 1<<20), 64<<20)
	for scanner.Scan() {
		var line struct {
			Timestamp string `json:"timestamp"`
			PID       int64  `json:"pid"`
			VXID      string `json:"vxid"`
			TxID      int64  `json:"txid"`
			Message   string `json:"message"`
			Detail    string `json:"detail"`
			QueryID   int64  `json:"query_id"`
		}
		if json.Unmarshal(scanner.Bytes(), &line) != nil {
			continue
		}
		match := executed.FindStringSubmatch(line.Message)
		if match == nil {
			continue
		}
		if err := each(Execution{Timestamp: line.Timestamp, PID: line.PID, VXID: line.VXID, TxID: line.TxID, QueryID: line.QueryID,
			Text: match[1], Detail: line.Detail}); err != nil {
			return err
		}
	}
	return scanner.Err()
}

// ParseParameters reads a statement log's detail, `Parameters: $1 = '…', $2 = NULL`, into the
// parameters' literals in order, each as SQL writes it: quoted, its quotes doubled inside, or NULL.
// A detail that names no parameters holds none. One whose parameters are not numbered from 1 in
// order, or whose literal is neither quoted nor NULL or has no closing quote, is refused.
func ParseParameters(detail string) ([]string, error) {
	rest, found := strings.CutPrefix(detail, "Parameters: ")
	if !found {
		return nil, nil
	}
	var params []string
	for index := 1; rest != ""; index++ {
		head := "$" + strconv.Itoa(index) + " = "
		if !strings.HasPrefix(rest, head) {
			return nil, fmt.Errorf("parameter %d does not start %q", index, head)
		}
		rest = rest[len(head):]
		var literal string
		switch {
		case strings.HasPrefix(rest, "NULL"):
			literal, rest = "NULL", rest[len("NULL"):]
		case strings.HasPrefix(rest, "'"):
			end := 1
			for {
				next := strings.IndexByte(rest[end:], '\'')
				if next < 0 {
					return nil, fmt.Errorf("parameter %d has no closing quote", index)
				}
				end += next + 1
				if end < len(rest) && rest[end] == '\'' {
					end++
					continue
				}
				break
			}
			literal, rest = rest[:end], rest[end:]
		default:
			return nil, fmt.Errorf("parameter %d is neither quoted nor NULL", index)
		}
		params = append(params, literal)
		rest = strings.TrimPrefix(rest, ", ")
	}
	return params, nil
}

// Median is the middle of values, the mean of the two middle ones for an even count, and -1 for
// none, which JSON carries where NaN would not encode. It sorts a copy, so values keeps its order.
func Median(values []float64) float64 {
	if len(values) == 0 {
		return -1
	}
	sorted := slices.Sorted(slices.Values(values))
	middle := len(sorted) / 2
	if len(sorted)%2 == 0 {
		return (sorted[middle-1] + sorted[middle]) / 2
	}
	return sorted[middle]
}
