package embedharness

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"os"
	"time"
)

// The modes of a saved run (scripts/search-measure/quality_run.py's MODES). A run the harness
// writes is a full one: a ranked answer to score, never a keyword-only control.
const (
	ModeFull         = "full"
	ModeKeywordsOnly = "keywords_only"
)

// ProgramVersion is what a saved run the harness writes names as the program that wrote it, where
// the runner of score_set.py names its own version.
const ProgramVersion = "embed-harness-1"

// SavedRun is a saved run of scripts/search-measure/score_set.py: the file its runner writes
// (quality_run.py's write_saved_run) and its scorer reads (read_saved_run), gzipped JSON Lines,
// the header first and then one line a query. It holds identifiers, ranks and scores, and no
// query or item text.
type SavedRun struct {
	Header RunHeader
	Lines  []RunLine
}

// RunHeader is a saved run's first line, the members in the order the runner writes them.
type RunHeader struct {
	Label          string  `json:"label"`
	SetVersion     int     `json:"set_version"`
	Mode           string  `json:"mode"`
	ProgramVersion string  `json:"program_version"`
	StartedAt      string  `json:"started_at"`
	Limit          int     `json:"limit"`
	PaceS          float64 `json:"pace_s"`
	// Commit is the build the run was answered by, and Settings what configured it; the runner
	// writes each only where its caller gave it.
	Commit   string         `json:"commit,omitempty"`
	Settings map[string]any `json:"settings,omitempty"`
	EndedAt  string         `json:"ended_at"`
}

// RunLine is one query's answer: every request the runner sent for it, at most two, and the
// results of the last one that answered 200, in rank order.
type RunLine struct {
	ID       string       `json:"id"`
	Requests []RunRequest `json:"requests"`
	Results  []RunResult  `json:"results"`
}

// RunRequest is one request of a query: when it was sent, how it answered (no status for a
// request no answer came back for), the time the server and the caller counted, why the server
// answered keyword-only where it did, and the class of error where it failed.
type RunRequest struct {
	At       string   `json:"at"`
	Status   *int     `json:"status"`
	TookMS   *float64 `json:"took_ms"`
	WallMS   *float64 `json:"wall_ms"`
	Degraded *string  `json:"degraded"`
	Error    *string  `json:"error"`
}

// RunResult is one ranked result: the item, the issue or project it stands under where the
// answer named one, its rank from 1, its score (the answer's own rank value) and the block of the
// item that matched, where the answer named one.
type RunResult struct {
	ID      string   `json:"id"`
	Kind    string   `json:"kind"`
	Owner   *string  `json:"owner"`
	Rank    int      `json:"rank"`
	Score   *float64 `json:"score"`
	BlockID *string  `json:"block_id"`
}

// Item is the item the result names.
func (r RunResult) Item() Item { return Item{Kind: r.Kind, ID: r.ID} }

// Standing is the last request of the line that answered 200, the one its results are of, and nil
// for a query no request answered (quality_run.py's standing_request).
func (l RunLine) Standing() *RunRequest {
	for index := len(l.Requests) - 1; index >= 0; index-- {
		if status := l.Requests[index].Status; status != nil && *status == 200 {
			return &l.Requests[index]
		}
	}
	return nil
}

// Line is the line of the query id, and false where the run holds none.
func (r SavedRun) Line(id string) (RunLine, bool) {
	for _, line := range r.Lines {
		if line.ID == id {
			return line, true
		}
	}
	return RunLine{}, false
}

// runTime is a time as a saved run writes it (quality_run.py's _now): UTC, to the microsecond,
// ending in Z.
func runTime(at time.Time) string {
	return at.UTC().Format("2006-01-02T15:04:05.000000Z")
}

// savedRunLineLimit bounds one line of a saved run. A line holds one query's results, at most the
// runner's fifty and each a few hundred bytes, so this only keeps a file that is no saved run
// from being read without end.
const savedRunLineLimit = 16 << 20

// headerLine is a saved run's first line.
type headerLine struct {
	SavedRun *RunHeader `json:"saved_run"`
}

// answerLine is one query's answer as its line gives it, which is what ReadSavedRun judges: a
// RunLine whose requests keep each status as it was written, and whose results say whether the
// line held the array at all. A RunLine's own fields say neither, since a missing member and a
// null one leave a pointer and a slice alike nil, so one decode of the line answers everything
// score_set.py's reader asks of it.
type answerLine struct {
	ID       string          `json:"id"`
	Requests []answerRequest `json:"requests"`
	Results  *[]RunResult    `json:"results"`
}

// answerRequest is one request of answerLine, with its status as the line wrote it: nil where the
// line leaves the member out, and the JSON null where it holds one, which the reader tells apart.
type answerRequest struct {
	At       string          `json:"at"`
	Status   json.RawMessage `json:"status"`
	TookMS   *float64        `json:"took_ms"`
	WallMS   *float64        `json:"wall_ms"`
	Degraded *string         `json:"degraded"`
	Error    *string         `json:"error"`
}

// line is the answer as a SavedRun holds it, and false where a request leaves its status member
// out or holds one that is neither null nor a number: the lines score_set.py's reader refuses.
func (a answerLine) line() (RunLine, bool) {
	line := RunLine{ID: a.ID, Requests: make([]RunRequest, len(a.Requests))}
	if a.Results != nil {
		line.Results = *a.Results
	}
	for index, request := range a.Requests {
		if request.Status == nil {
			return RunLine{}, false
		}
		line.Requests[index] = RunRequest{At: request.At, TookMS: request.TookMS, WallMS: request.WallMS,
			Degraded: request.Degraded, Error: request.Error}
		if err := json.Unmarshal(request.Status, &line.Requests[index].Status); err != nil {
			return RunLine{}, false
		}
	}
	return line, true
}

// ReadSavedRun reads the saved run at path as score_set.py's own reader does (read_saved_run),
// and refuses what that reader refuses: a header with no mode it knows or no set version, a query
// id that repeats, a query with no request or more than two, a request with no status member, a
// query whose results are missing or null, results out of rank order, and results on a query no
// request answered 200.
func ReadSavedRun(path string) (SavedRun, error) {
	file, err := os.Open(path)
	if err != nil {
		return SavedRun{}, fmt.Errorf("read the saved run: %w", err)
	}
	defer file.Close()
	unzipped, err := gzip.NewReader(file)
	if err != nil {
		return SavedRun{}, fmt.Errorf("read the saved run %s: it is not gzipped: %w", path, err)
	}
	defer unzipped.Close()
	lines := bufio.NewScanner(unzipped)
	lines.Buffer(make([]byte, 0, 1<<16), savedRunLineLimit)
	if !lines.Scan() {
		if err := lines.Err(); err != nil {
			return SavedRun{}, fmt.Errorf("read the saved run %s: %w", path, err)
		}
		return SavedRun{}, fmt.Errorf("read the saved run %s: it is empty", path)
	}
	var first headerLine
	if err := json.Unmarshal(lines.Bytes(), &first); err != nil || first.SavedRun == nil ||
		(first.SavedRun.Mode != ModeFull && first.SavedRun.Mode != ModeKeywordsOnly) || !hasInteger(lines.Bytes(), "saved_run", "set_version") {
		return SavedRun{}, fmt.Errorf("read the saved run %s: its header is no saved_run object with a mode and a set version", path)
	}
	run := SavedRun{Header: *first.SavedRun}
	seen := map[string]bool{}
	for number := 2; lines.Scan(); number++ {
		var answer answerLine
		if err := json.Unmarshal(lines.Bytes(), &answer); err != nil {
			return SavedRun{}, fmt.Errorf("read the saved run %s: line %d is not a query's answer", path, number)
		}
		if answer.ID == "" || seen[answer.ID] {
			return SavedRun{}, fmt.Errorf("read the saved run %s: line %d: expected a unique query id", path, number)
		}
		line, read := answer.line()
		if !read || len(line.Requests) < 1 || len(line.Requests) > 2 {
			return SavedRun{}, fmt.Errorf("read the saved run %s: query %s: expected one or two requests with statuses", path, answer.ID)
		}
		if answer.Results == nil {
			return SavedRun{}, fmt.Errorf("read the saved run %s: query %s: expected a results array", path, answer.ID)
		}
		for index, result := range line.Results {
			if result.ID == "" || result.Kind == "" || result.Rank != index+1 {
				return SavedRun{}, fmt.Errorf("read the saved run %s: query %s: expected results in rank order", path, line.ID)
			}
		}
		if len(line.Results) > 0 && line.Standing() == nil {
			return SavedRun{}, fmt.Errorf("read the saved run %s: query %s: results without a 200 answer", path, line.ID)
		}
		seen[line.ID] = true
		run.Lines = append(run.Lines, line)
	}
	if err := lines.Err(); err != nil {
		return SavedRun{}, fmt.Errorf("read the saved run %s: %w", path, err)
	}
	return run, nil
}

// hasInteger reports whether line, a JSON object, holds an integer at object.member: the reader
// of score_set.py takes a set version only as an integer, where a struct's int would read a
// missing member as zero.
func hasInteger(line []byte, object, member string) bool {
	var outer map[string]map[string]json.RawMessage
	if err := json.Unmarshal(line, &outer); err != nil {
		return false
	}
	var number json.Number
	decoder := json.NewDecoder(bytes.NewReader(outer[object][member]))
	decoder.UseNumber()
	if err := decoder.Decode(&number); err != nil {
		return false
	}
	_, err := number.Int64()
	return err == nil
}

// WriteSavedRun writes run at path as score_set.py's runner writes one (write_saved_run): gzipped
// JSON Lines, the header in a saved_run object and then each query's line. It refuses a run that
// score_set.py's reader would refuse, so a file it wrote is one that reader reads, and it leaves
// no file where it fails.
func WriteSavedRun(path string, run SavedRun) (err error) {
	if run.Header.Mode != ModeFull && run.Header.Mode != ModeKeywordsOnly {
		return fmt.Errorf("write the saved run %s: mode %q", path, run.Header.Mode)
	}
	seen := map[string]bool{}
	for _, line := range run.Lines {
		if line.ID == "" || seen[line.ID] {
			return fmt.Errorf("write the saved run %s: query %q: expected a unique query id", path, line.ID)
		}
		seen[line.ID] = true
		if len(line.Requests) < 1 || len(line.Requests) > 2 {
			return fmt.Errorf("write the saved run %s: query %s: expected one or two requests", path, line.ID)
		}
		for index, result := range line.Results {
			if result.ID == "" || result.Kind == "" || result.Rank != index+1 {
				return fmt.Errorf("write the saved run %s: query %s: expected results in rank order", path, line.ID)
			}
		}
		if len(line.Results) > 0 && line.Standing() == nil {
			return fmt.Errorf("write the saved run %s: query %s: results without a 200 answer", path, line.ID)
		}
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return fmt.Errorf("write the saved run: %w", err)
	}
	defer func() {
		if err != nil {
			// The write failed: what is left of the file is no saved run.
			_ = file.Close()
			_ = os.Remove(path)
		}
	}()
	zipped := gzip.NewWriter(file)
	encoder := json.NewEncoder(zipped)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(headerLine{SavedRun: &run.Header}); err != nil {
		return fmt.Errorf("write the saved run %s: %w", path, err)
	}
	for _, line := range run.Lines {
		if line.Results == nil {
			line.Results = []RunResult{}
		}
		if err := encoder.Encode(line); err != nil {
			return fmt.Errorf("write the saved run %s: %w", path, err)
		}
	}
	if err := zipped.Close(); err != nil {
		return fmt.Errorf("write the saved run %s: %w", path, err)
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("write the saved run %s: %w", path, err)
	}
	return nil
}
