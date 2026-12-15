package cijobs

import (
	"bufio"
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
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

// recordTime is the form of the updated_at that names a run record; names in it sort as times do.
const recordTime = "2006-01-02T15:04:05Z"

// listedRunCap is the most runs GitHub lists for one query. Its page past them answers a
// total_count of 0, and whether its total_count of a longer list is a count or a cap is not
// known, so a range that holds as many runs is GitHub's to answer.
const listedRunCap = 1000

// ActionsState is a directory in the Actions-history cache format (owner, listed.tsv, runs.tsv
// and jobs/DAY.tsv) and, once UseRecords names it, the records directory of the same owner. The
// cache alone answers only the Actions reads whose answer holds no record: a run list of a range
// it holds no run in, and the jobs of attempts it holds as having none. The counting rules read
// record fields it lacks (a run's run_started_at and repository object, a job's created_at and
// steps, every record's whole bytes for its size), which the records hold: with them it also
// answers each run list, jobs, attempt jobs and attempt read whose whole answer the two hold.
type ActionsState struct {
	dir, records, owner string
	floor               time.Time
	days                map[string]bool
	listed              map[string]listing
	// created holds each repository's runs in order of creation.
	created map[string][]listedRun
	runs    map[int64]heldRun
	// attempts holds, by job file day, each attempt the file has a line of and its count of jobs.
	attempts map[string]map[heldAttempt]int
	// last is the list the latest list read built, nil when the directories do not hold it whole.
	// A read's pages follow one another, so the later ones take it instead of reading every
	// record again.
	last struct {
		key   listKey
		list  *recordList
		built bool
	}
}

type listKey struct {
	purpose, repo     string
	from, to, run     int64
	attempt, attempts int
}

type listing struct {
	start, end time.Time
}

type heldRun struct {
	// repo is the repository's bare name in lower case, as reads are matched; name is the name
	// runs.tsv writes, which names the run's directory of records.
	repo, name, day  string
	attempt          int
	created, updated int64
	// awaitingApproval is a latest attempt GitHub holds for a maintainer's approval (conclusion
	// action_required, no job); approval gives the run its next attempt.
	awaitingApproval bool
}

type listedRun struct{ created, id int64 }

type heldAttempt struct {
	run     int64
	attempt int
}

// OpenActionsState reads the directory's owner, spans and runs, refusing a line outside the
// format: a run it skipped would make a range it holds look empty. Job files are read on first use.
func OpenActionsState(dir string) (*ActionsState, error) {
	h := &ActionsState{dir: dir, days: map[string]bool{}, listed: map[string]listing{}, created: map[string][]listedRun{}, runs: map[int64]heldRun{}, attempts: map[string]map[heldAttempt]int{}}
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
	names := map[string][2]string{}
	if err = readTSV(dir, "runs.tsv", func(line int, cols [][]byte) error {
		if len(cols) < 11 {
			return fmt.Errorf("runs.tsv line %d has %d columns; a run row has at least 11", line, len(cols))
		}
		id, err1 := strconv.ParseInt(string(cols[1]), 10, 64)
		created, err2 := time.Parse(time.RFC3339, string(cols[5]))
		updated, err3 := time.Parse(time.RFC3339, string(cols[6]))
		attempt, err4 := strconv.Atoi(string(cols[8]))
		if err := errors.Join(err1, err2, err3, err4); err != nil || attempt < 1 {
			return fmt.Errorf("runs.tsv line %d: id %q, created_at %q, updated_at %q or run_attempt %q is malformed", line, cols[1], cols[5], cols[6], cols[8])
		}
		name, ok := names[string(cols[0])]
		if !ok {
			name = [2]string{strings.ToLower(string(cols[0])), string(cols[0])}
			names[name[1]] = name
		}
		created = created.UTC()
		h.runs[id] = heldRun{repo: name[0], name: name[1], day: created.Format(time.DateOnly), attempt: attempt, created: created.Unix(), updated: updated.Unix(), awaitingApproval: string(cols[7]) == "action_required"}
		h.created[name[0]] = append(h.created[name[0]], listedRun{created.Unix(), id})
		return nil
	}); err != nil {
		return nil, err
	}
	for _, runs := range h.created {
		slices.SortFunc(runs, func(a, b listedRun) int { return cmp.Or(cmp.Compare(a.created, b.created), cmp.Compare(a.id, b.id)) })
	}
	return h, nil
}

// UseRecords answers also from dir, the records directory of the directory's owner.
func (h *ActionsState) UseRecords(dir string) error {
	info, err := os.Stat(dir)
	if err == nil && !info.IsDir() {
		err = fmt.Errorf("%s is not a directory", dir)
	}
	if err == nil {
		h.records = dir
	}
	return err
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
// all of it. attempts is the run's attempt count from the run list, since a jobs read with
// filter=all answers every attempt up to it.
func (h *ActionsState) answer(repo string, q Request, attempts int) (Answer, bool, error) {
	owner, name, ok := strings.Cut(repo, "/")
	if h == nil || !ok || !strings.EqualFold(owner, h.owner) {
		return Answer{}, false, nil
	}
	name = strings.ToLower(name)
	var body json.RawMessage
	var err error
	switch q.Purpose {
	case "runs":
		body, err = h.runList(name, q)
	case "jobs", "attempt-jobs":
		body, err = h.jobList(name, q, attempts)
	case "run-attempt":
		body, err = h.attemptRecord(name, q)
	}
	if body == nil || err != nil {
		return Answer{}, false, err
	}
	return Answer{Status: 200, Source: ActionsStateSource, Body: body}, true, nil
}

// runList is GitHub's list of the runs created in q's range, newest first, when the range lies
// inside the repository's span and either holds no run or the records hold each of its runs.
func (h *ActionsState) runList(name string, q Request) (json.RawMessage, error) {
	span, ok := h.listed[name]
	if !ok || q.From.Before(span.start) || !q.To.Before(span.end) {
		return nil, nil
	}
	floor, err := h.spanFloor()
	if err != nil || floor.IsZero() || q.From.Before(floor) {
		return nil, err
	}
	list, err := h.cachedList(listKey{purpose: q.Purpose, repo: name, from: q.From.Unix(), to: q.To.Unix()}, func() (*recordList, error) {
		created := func(r listedRun, at int64) int { return cmp.Compare(r.created, at) }
		listed := h.created[name]
		from, _ := slices.BinarySearchFunc(listed, q.From.Unix(), created)
		to, _ := slices.BinarySearchFunc(listed, q.To.Unix()+1, created)
		runs := listed[from:to]
		if len(runs) > 0 && (h.records == "" || len(runs) >= listedRunCap) {
			return nil, nil
		}
		for i := 1; i < len(runs); i++ {
			// GitHub orders the runs of one second by a finer creation time than a record holds.
			if runs[i].created == runs[i-1].created {
				return nil, nil
			}
		}
		list := &recordList{}
		for i := len(runs) - 1; i >= 0; i-- {
			if ok, err := h.runRecord(list, runs[i].id); !ok || err != nil {
				return nil, err
			}
		}
		return list, nil
	})
	if list == nil || err != nil {
		return nil, err
	}
	return list.page("workflow_runs", q), nil
}

// cachedList is the list key names, which build builds once for all the pages of its read.
func (h *ActionsState) cachedList(key listKey, build func() (*recordList, error)) (*recordList, error) {
	if h.last.built && h.last.key == key {
		return h.last.list, nil
	}
	list, err := build()
	if err != nil {
		return nil, err
	}
	h.last.key, h.last.list, h.last.built = key, list, true
	return list, nil
}

// runRecord adds the run's newest record to list when it is no older than the cache's row of the
// run and the run will not change: completed and not held for approval. An older one means the
// record of a change the cache saw is missing, and a run still going or held for approval changes
// after the listing that wrote its record.
func (h *ActionsState) runRecord(list *recordList, id int64) (bool, error) {
	run := h.runs[id]
	dir := filepath.Join(h.records, run.name, run.day, "runs", strconv.FormatInt(id, 10))
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	newest := ""
	for _, e := range entries {
		at, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok {
			continue
		}
		if _, err := time.Parse(recordTime, at); err != nil || len(at) != len(recordTime) {
			return false, fmt.Errorf("%s is not named by a run's updated_at", filepath.Join(dir, e.Name()))
		}
		newest = max(newest, at)
	}
	updated, err := time.Parse(recordTime, newest)
	if err != nil || updated.Unix() < run.updated {
		return false, nil
	}
	path := filepath.Join(dir, newest+".json")
	raw, err := os.ReadFile(path)
	if err != nil {
		return false, err
	}
	var record struct {
		ID         int64      `json:"id"`
		Created    string     `json:"created_at"`
		Updated    string     `json:"updated_at"`
		Status     string     `json:"status"`
		Conclusion string     `json:"conclusion"`
		Repository repository `json:"repository"`
	}
	if err := list.add(raw, &record); err != nil {
		return false, fmt.Errorf("%s: %w", path, err)
	}
	created := time.Unix(run.created, 0).UTC().Format(recordTime)
	if record.ID != id || record.Updated != newest || record.Created != created || !strings.EqualFold(record.Repository.FullName, h.owner+"/"+run.name) {
		return false, fmt.Errorf("%s is not the record of %s/%s run %d created at %s and updated at %s", path, h.owner, run.name, id, created, newest)
	}
	return record.Status == "completed" && record.Conclusion != "action_required", nil
}

// jobList is GitHub's jobs list of q: one attempt's jobs as its records hold them, or with
// filter=all each attempt's in turn. An attempt the job file holds as having no job needs no
// records.
func (h *ActionsState) jobList(name string, q Request, attempts int) (json.RawMessage, error) {
	list, err := h.cachedList(listKey{purpose: q.Purpose, repo: name, run: q.RunID, attempt: q.Attempt, attempts: attempts}, func() (*recordList, error) {
		run, ok := h.runs[q.RunID]
		if !ok || run.repo != name {
			return nil, nil
		}
		first, last := q.Attempt, q.Attempt
		if q.Purpose == "jobs" {
			if run.attempt != attempts || run.awaitingApproval {
				return nil, nil
			}
			first, last = 1, attempts
		}
		day, err := h.day(run.day)
		if err != nil {
			return nil, err
		}
		list := &recordList{}
		runURL := fmt.Sprintf("/repos/%s/%s/actions/runs/%d", h.owner, run.name, q.RunID)
		for n := first; n <= last; n++ {
			lines, listed := day[heldAttempt{q.RunID, n}]
			path := h.recordPath(run, "jobs", q.RunID, strconv.Itoa(n)+".jsonl")
			raw, found, err := h.readRecord(path)
			if err != nil {
				return nil, err
			}
			if !found {
				if listed && lines == 0 {
					continue
				}
				return nil, nil
			}
			jobs := 0
			for line := range bytes.Lines(raw) {
				jobs++
				var job struct {
					RunURL  string `json:"run_url"`
					Attempt int    `json:"run_attempt"`
				}
				if err := list.add(line, &job); err != nil {
					return nil, fmt.Errorf("%s line %d: %w", path, jobs, err)
				}
				if len(job.RunURL) < len(runURL) || !strings.EqualFold(job.RunURL[len(job.RunURL)-len(runURL):], runURL) {
					return nil, fmt.Errorf("%s line %d is a job of %q, not of %s/%s run %d", path, jobs, job.RunURL, h.owner, run.name, q.RunID)
				}
				// How filter=all lists an attempt's job that names another attempt is not known.
				if q.Purpose == "jobs" && job.Attempt != n {
					return nil, nil
				}
			}
			if listed && jobs != lines {
				return nil, nil
			}
		}
		return list, nil
	})
	if list == nil || err != nil {
		return nil, err
	}
	return list.page("jobs", q), nil
}

// attemptRecord is GitHub's answer to the read of one earlier attempt of a run.
func (h *ActionsState) attemptRecord(name string, q Request) (json.RawMessage, error) {
	run, ok := h.runs[q.RunID]
	if !ok || run.repo != name {
		return nil, nil
	}
	path := h.recordPath(run, "attempts", q.RunID, strconv.Itoa(q.Attempt)+".json")
	raw, found, err := h.readRecord(path)
	if !found || err != nil {
		return nil, err
	}
	var list recordList
	var record struct {
		ID         int64      `json:"id"`
		Attempt    int        `json:"run_attempt"`
		Repository repository `json:"repository"`
	}
	if err := list.add(raw, &record); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if record.ID != q.RunID || record.Attempt != q.Attempt || !strings.EqualFold(record.Repository.FullName, h.owner+"/"+run.name) {
		return nil, fmt.Errorf("%s is not the record of %s/%s run %d attempt %d", path, h.owner, run.name, q.RunID, q.Attempt)
	}
	return list.buf.Bytes(), nil
}

func (h *ActionsState) recordPath(run heldRun, kind string, id int64, file string) string {
	return filepath.Join(h.records, run.name, run.day, kind, strconv.FormatInt(id, 10), file)
}

// repository is the repository object of a run record, which names the run's owner and name.
type repository struct {
	FullName string `json:"full_name"`
}

// readRecord is the object at path; found is false when the records directory holds none.
func (h *ActionsState) readRecord(path string) (raw []byte, found bool, err error) {
	if h.records == "" {
		return nil, false, nil
	}
	raw, err = os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	return raw, err == nil, err
}

// recordList holds records compacted, a comma between each two, so that a page of them is one
// slice of its bytes.
type recordList struct {
	buf  bytes.Buffer
	ends []int
}

// add appends raw compacted, as GitHub sends a record, and decodes it into v.
func (l *recordList) add(raw []byte, v any) error {
	if len(l.ends) > 0 {
		l.buf.WriteByte(',')
	}
	start := l.buf.Len()
	if err := json.Compact(&l.buf, raw); err != nil {
		return err
	}
	l.ends = append(l.ends, l.buf.Len())
	return json.Unmarshal(l.buf.Bytes()[start:], v)
}

// page is page q.Page of the list at q's page size, under the whole list's total_count.
func (l *recordList) page(key string, q Request) json.RawMessage {
	page, per := max(q.Page, 1), q.pageSize()
	from, to := min((page-1)*per, len(l.ends)), min(page*per, len(l.ends))
	body := fmt.Appendf(nil, `{"total_count":%d,"%s":[`, len(l.ends), key)
	if from < to {
		start := 0
		if from > 0 {
			start = l.ends[from-1] + 1
		}
		body = append(body, l.buf.Bytes()[start:l.ends[to-1]]...)
	}
	return append(body, "]}"...)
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
func (h *ActionsState) day(day string) (map[heldAttempt]int, error) {
	if held, ok := h.attempts[day]; ok || !h.days[day] {
		return held, nil
	}
	held := map[heldAttempt]int{}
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
		jobs := held[key]
		if !marker {
			jobs++
		}
		held[key] = jobs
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
