package cijobs

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// ActionsStateSource is the source a saved answer names when an Actions-history directory, not
// GitHub, answered it.
const ActionsStateSource = "actions-state"

var (
	emptyRunList = json.RawMessage(`{"total_count":0,"workflow_runs":[]}`)
	emptyJobList = json.RawMessage(`{"total_count":0,"jobs":[]}`)
)

// ActionsState is a directory in the Actions-history cache format: owner, listed.tsv, runs.tsv
// and jobs/DAY.tsv. It answers only the Actions reads whose GitHub answer holds no record: a run
// list of a range it holds no run in, and the jobs of attempts it holds as having none. The
// counting rules read record fields it lacks (a run's run_started_at and repository object, a
// job's created_at and steps, every record's whole bytes for its size), so a read that returns a
// record is GitHub's.
type ActionsState struct {
	dir     string
	owner   string
	floor   time.Time
	days    map[string]bool
	listed  map[string]listing
	created map[string][]int64
	runs    map[int64]heldRun
	// attempts holds, by job file day, each attempt the file has a line of: true when it ran a job.
	attempts map[string]map[heldAttempt]bool
}

type listing struct {
	start, end time.Time
}

type heldRun struct {
	repo    string
	day     string
	attempt int
	// awaitingApproval is a latest attempt GitHub holds for a maintainer's approval (conclusion
	// action_required, no job); approval gives the run its next attempt.
	awaitingApproval bool
}

type heldAttempt struct {
	run     int64
	attempt int
}

// OpenActionsState reads the directory's owner, spans and runs, refusing a line outside the
// format: a run it skipped would make a range it holds look empty. Job files are read on first use.
func OpenActionsState(dir string) (*ActionsState, error) {
	h := &ActionsState{dir: dir, days: map[string]bool{}, listed: map[string]listing{}, created: map[string][]int64{}, runs: map[int64]heldRun{}, attempts: map[string]map[heldAttempt]bool{}}
	owner, err := os.ReadFile(filepath.Join(dir, "owner"))
	if err != nil {
		return nil, err
	}
	if h.owner = strings.TrimSpace(string(owner)); h.owner == "" {
		return nil, fmt.Errorf("%s names no owner", filepath.Join(dir, "owner"))
	}
	entries, err := os.ReadDir(filepath.Join(dir, "jobs"))
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		day, ok := strings.CutSuffix(e.Name(), ".tsv")
		if !ok {
			continue
		}
		if _, err := time.Parse(time.DateOnly, day); err != nil {
			return nil, fmt.Errorf("jobs/%s is not a DAY.tsv job file", e.Name())
		}
		h.days[day] = true
	}
	if err = readTSV(dir, "listed.tsv", func(line int, cols [][]byte) error {
		if len(cols) < 3 {
			return fmt.Errorf("listed.tsv line %d has %d columns, not repository, start and end", line, len(cols))
		}
		start, err1 := strconv.ParseInt(string(cols[1]), 10, 64)
		end, err2 := strconv.ParseInt(string(cols[2]), 10, 64)
		if err1 != nil || err2 != nil {
			return fmt.Errorf("listed.tsv line %d: the listing start %q or end %q is not epoch seconds", line, cols[1], cols[2])
		}
		h.listed[strings.ToLower(string(cols[0]))] = listing{time.Unix(start, 0).UTC(), time.Unix(end, 0).UTC()}
		return nil
	}); err != nil {
		return nil, err
	}
	if err = readTSV(dir, "runs.tsv", func(line int, cols [][]byte) error {
		if len(cols) < 11 {
			return fmt.Errorf("runs.tsv line %d has %d columns; a run row has at least 11", line, len(cols))
		}
		id, err1 := strconv.ParseInt(string(cols[1]), 10, 64)
		created, err2 := time.Parse(time.RFC3339, string(cols[5]))
		attempt, err3 := strconv.Atoi(string(cols[8]))
		if err1 != nil || err2 != nil || err3 != nil || attempt < 1 {
			return fmt.Errorf("runs.tsv line %d: id %q, created_at %q or run_attempt %q is malformed", line, cols[1], cols[5], cols[8])
		}
		repo := strings.ToLower(string(cols[0]))
		created = created.UTC()
		h.runs[id] = heldRun{repo: repo, day: created.Format(time.DateOnly), attempt: attempt, awaitingApproval: string(cols[7]) == "action_required"}
		h.created[repo] = append(h.created[repo], created.Unix())
		return nil
	}); err != nil {
		return nil, err
	}
	for _, times := range h.created {
		slices.Sort(times)
	}
	return h, nil
}

// readTSV calls row with each line's tab-separated columns, which alias the read buffer.
func readTSV(dir, name string, row func(line int, cols [][]byte) error) error {
	f, err := os.Open(filepath.Join(dir, name))
	if err != nil {
		return err
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64<<10), 64<<20)
	var cols [][]byte
	for line := 1; scanner.Scan(); line++ {
		cols = slices.AppendSeq(cols[:0], bytes.SplitSeq(scanner.Bytes(), []byte{'\t'}))
		if err = row(line, cols); err != nil {
			return err
		}
	}
	return scanner.Err()
}

// answer is the directory's answer to the collector's read q of repo (owner/name), when it holds
// that answer and the answer holds no record. attempts is the run's attempt count from the run
// list, since a jobs read with filter=all answers every attempt up to it.
func (h *ActionsState) answer(repo string, q Request, attempts int) (Answer, bool, error) {
	owner, name, ok := strings.Cut(repo, "/")
	if h == nil || !ok || !strings.EqualFold(owner, h.owner) || q.Page > 1 {
		return Answer{}, false, nil
	}
	name = strings.ToLower(name)
	held := Answer{Status: 200, Source: ActionsStateSource}
	switch q.Purpose {
	case "runs":
		span, ok := h.listed[name]
		if !ok || q.From.Before(span.start) || !q.To.Before(span.end) {
			return Answer{}, false, nil
		}
		floor, err := h.spanFloor()
		if err != nil || floor.IsZero() || q.From.Before(floor) {
			return Answer{}, false, err
		}
		created := h.created[name]
		i, _ := slices.BinarySearch(created, q.From.Unix())
		if i < len(created) && created[i] <= q.To.Unix() {
			return Answer{}, false, nil
		}
		held.Body = emptyRunList
	case "jobs", "attempt-jobs":
		run, ok := h.runs[q.RunID]
		if !ok || run.repo != name {
			return Answer{}, false, nil
		}
		first, last := q.Attempt, q.Attempt
		if q.Purpose == "jobs" {
			if run.attempt != attempts || run.awaitingApproval {
				return Answer{}, false, nil
			}
			first, last = 1, attempts
		}
		day, err := h.day(run.day)
		if err != nil || day == nil {
			return Answer{}, false, err
		}
		for n := first; n <= last; n++ {
			if ran, ok := day[heldAttempt{q.RunID, n}]; !ok || ran {
				return Answer{}, false, nil
			}
		}
		held.Body = emptyJobList
	default:
		return Answer{}, false, nil
	}
	return held, true, nil
}

// spanFloor is the first day of the newest unbroken run of job-file days, or the day after the
// newest job file of that run that holds a run runs.tsv lacks. The loader cuts runs.tsv at 00:00Z
// of a day but deletes the job files of the days before it only when its run finishes, so such a
// file is of a day runs.tsv no longer holds whole, and so is each day before it. A loader run with
// a past window adds job files of days before the cut and deletes none, so a job file before a day
// with none says nothing of runs.tsv. It reads the job files of that run of days once.
func (h *ActionsState) spanFloor() (time.Time, error) {
	if !h.floor.IsZero() {
		return h.floor, nil
	}
	days := slices.Sorted(maps.Keys(h.days))
	for i, day := range slices.Backward(days) {
		held, err := h.day(day)
		if err != nil {
			return time.Time{}, err
		}
		at, _ := time.Parse(time.DateOnly, day)
		for key := range held {
			if _, ok := h.runs[key.run]; !ok {
				h.floor = at.AddDate(0, 0, 1)
				return h.floor, nil
			}
		}
		if i == 0 || days[i-1] != at.AddDate(0, 0, -1).Format(time.DateOnly) {
			h.floor = at
			return h.floor, nil
		}
	}
	return h.floor, nil
}

// day is the attempts one job file holds, or nil when the directory has no file of that day. The
// loader writes a job file only with a line in it, so it refuses an empty one: it would say nothing
// of its day, and spanFloor would start a span over a day runs.tsv may no longer hold.
func (h *ActionsState) day(day string) (map[heldAttempt]bool, error) {
	if held, ok := h.attempts[day]; ok || !h.days[day] {
		return held, nil
	}
	held := map[heldAttempt]bool{}
	name := filepath.Join("jobs", day+".tsv")
	if err := readTSV(h.dir, name, func(line int, cols [][]byte) error {
		marker := len(cols) > 2 && string(cols[2]) == "-"
		if marker && (len(cols) != 4 || string(cols[3]) != "none") || !marker && len(cols) < 11 {
			return fmt.Errorf("%s line %d is neither a job line of 11 columns nor an attempt's no-job marker", name, line)
		}
		run, err1 := strconv.ParseInt(string(cols[0]), 10, 64)
		attempt, err2 := strconv.Atoi(string(cols[1]))
		if err1 != nil || err2 != nil {
			return fmt.Errorf("%s line %d: run %q or attempt %q is not a number", name, line, cols[0], cols[1])
		}
		key := heldAttempt{run, attempt}
		held[key] = held[key] || !marker
		return nil
	}); err != nil {
		return nil, err
	}
	if len(held) == 0 {
		return nil, fmt.Errorf("%s holds no line; the loader writes a job file only with a line in it", name)
	}
	h.attempts[day] = held
	return held, nil
}
