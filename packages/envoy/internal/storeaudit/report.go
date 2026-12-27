package storeaudit

import (
	"archive/zip"
	"cmp"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/storesites"
)

// StoreOperation is one $JS.API.STREAM. request: its store, "" for a names or a list request, which
// names none, and its verb.
type StoreOperation struct {
	Store string          `json:"store"`
	Verb  storesites.Verb `json:"verb"`
}

// Validate refuses a verb the register does not know, a names or list request that names a store,
// and any other request whose store is no stream's name.
func (o StoreOperation) Validate() error {
	switch {
	case !slices.Contains(storesites.Verbs, o.Verb):
		return fmt.Errorf("unknown STREAM operation %q", o.Verb)
	case o.Verb == storesites.VerbNames || o.Verb == storesites.VerbList:
		if o.Store != "" {
			return fmt.Errorf("STREAM.%s names the store %q", o.Verb, o.Store)
		}
	case o.Store == "" || strings.ContainsAny(o.Store, ".*> \t\r\n"):
		return fmt.Errorf("STREAM.%s names no store: %q", o.Verb, o.Store)
	}
	return nil
}

func (o StoreOperation) String() string { return strings.TrimSpace(string(o.Verb) + " " + o.Store) }

// Compare orders operations by store, then by verb.
func (o StoreOperation) Compare(other StoreOperation) int {
	return cmp.Or(cmp.Compare(o.Store, other.Store), cmp.Compare(o.Verb, other.Verb))
}

// RunStarts is how many times a run starts its process: a start and its one restart.
const RunStarts = 2

// Report is what a run showed, its report line's fields.
type Report struct {
	Process     string            `json:"process"`
	Build       Build             `json:"build"`
	Command     []string          `json:"command"`
	Settings    map[string]string `json:"settings"`
	Hub         string            `json:"hub"`
	Cluster     string            `json:"cluster"`
	Account     string            `json:"account"`
	AccountRead []string          `json:"account_read"`
	Grant       string            `json:"grant"`
	Starts      []StartReport     `json:"starts"`
	// Events are the events the run drove, each as "<name>: <steps>".
	Events []string `json:"events"`
	// Timing is the rig's timing setting the launch held, which Settings leaves out: it changes when
	// a loop runs, never which store it touches.
	Timing map[string]string `json:"rig_timing"`
	// Sessions are the sessions the run's events registered with the process, whose consumers are
	// the sessions', not the process's own binds.
	Sessions []string `json:"sessions_driven,omitempty"`
	// Tasks are the periodic tasks the register names for the run's sites, each with what the run
	// showed of it.
	Tasks      []string            `json:"periodic_tasks"`
	Writes     map[string][]string `json:"writes"`
	Requested  []string            `json:"requested"`
	Sites      []string            `json:"sites,omitempty"`
	Unrecorded []string            `json:"unrecorded,omitempty"`
	// Unlisted are the storeaudit pass's records none of whose callers holds a site the register
	// lists, each as its call path.
	Unlisted  []string `json:"records_with_no_listed_site,omitempty"`
	Readiness []string `json:"failed_readiness_reads"`
	Waited    []string `json:"stores_named"`
	Binds     []string `json:"binds"`
	// Outbox is each message of the outbox's subjects the run's process published, with when the
	// admin received it: Dispatch's outbox events.
	Outbox []string `json:"outbox_published"`
	Fill   []string `json:"fill,omitempty"`
	Notes  []string `json:"notes,omitempty"`
	// AccountProblems are the connections the account read refuses, and the starts it holds no
	// connection of.
	AccountProblems []string `json:"account_problems,omitempty"`
	// Floor is how long the run's starts were to last at least together, and Lasted how long they
	// did, each from its serving point, or from its start where it served none, to its end.
	Floor  string `json:"floor,omitempty"`
	Lasted string `json:"starts_lasted"`
	// Took is the run's time, from its listen to its report.
	Took string `json:"took"`
	// ObservationProblems are the observations the rig could not classify or tie to a connection.
	ObservationProblems []string `json:"observation_problems,omitempty"`
	// Identity is the build of the binary file the run executed.
	Identity BuildIdentity `json:"build_identity"`
	// Stores are the stores the run's hub held as the run began, sorted.
	Stores []string `json:"hub_stores"`
	// Operations is the run's whole set of store requests, reads among them, sorted.
	Operations []StoreOperation `json:"operations"`
	// Complete is whether the run reached its end, so that the fields above hold all it showed.
	Complete bool `json:"complete"`
}

// EventNames are the names of the events the run drove, in order.
func (r *Report) EventNames() []string {
	names := make([]string, len(r.Events))
	for i, event := range r.Events {
		names[i], _, _ = strings.Cut(event, ":")
	}
	return names
}

// StartReport is one start of a run's process.
type StartReport struct {
	// Began and Ended are when the start began and when the rig ended it, so the report shows how
	// long each start ran.
	Began string `json:"began"`
	Ended string `json:"ended"`
	// PeriodCapLine is the line in which the process warned that the rig's timing setting caps its
	// periods, "" where it wrote none before its stop.
	PeriodCapLine string `json:"period_cap_line"`
	ServedAfter   string `json:"served_after,omitempty"`
	// NamedAfter is how long after the start the process named the store its hub lacks, in a run
	// that waits for that line.
	NamedAfter string `json:"named_after,omitempty"`
	// MissingNamed is, for a start that served, the lines that name each needed store its hub lacks.
	// NamedServing is their count for the one store a missing-alone run's hub lacks, 0 for a start
	// that served no point, and nil in any other run.
	MissingNamed []StoreNaming `json:"missing_stores_named_after_serving,omitempty"`
	NamedServing *int          `json:"naming_lines_after_serving,omitempty"`
	// ServedFor is how long the start ran on from its serving point, in a run that repeats.
	ServedFor     string `json:"served_for,omitempty"`
	ReadinessRead bool   `json:"readiness_read"`
	// ReadinessReads is how many readiness reads the start made, and FirstRead and LastRead when
	// the first and the last began, so a reader sees the span the reads cover.
	ReadinessReads  int             `json:"readiness_reads"`
	FirstRead       string          `json:"first_readiness_read,omitempty"`
	LastRead        string          `json:"last_readiness_read,omitempty"`
	NamingHold      string          `json:"naming_hold,omitempty"`
	Retries         []RetryProgress `json:"retries_after_naming,omitempty"`
	Exited          bool            `json:"exited_before_stop"`
	ExitCode        int             `json:"exit_code"`
	Observation     Observation     `json:"observation"`
	EventsCompleted string          `json:"events_completed,omitempty"`
	// Gates are the intervals the recorder held the start's requests, which no observation window
	// holds: only the storeaudit build has any.
	Gates []RecorderGate `json:"recorder_gates,omitempty"`
	// StopGate is the interval the recorder held the start's requests before the rig stopped it, once
	// its observation window had ended. It opens again as the process stops, so the record holds the
	// requests that the process sends then.
	StopGate *RecorderGate `json:"stop_gate,omitempty"`
}

// EndedItsStart is whether the process ended by itself before it served.
func (s StartReport) EndedItsStart() bool { return s.Exited && s.ServedAfter == "" }

// StoreNaming is the lines with which a start that served named one store its hub lacks.
type StoreNaming struct {
	Store string   `json:"store"`
	Lines int      `json:"lines"`
	At    []string `json:"at"`
}

// RetryProgress is what a start that lacks its store showed of the retries after its naming line:
// the outbox's attempts of the driven event (EventID), or the relay's reads of the copy reference
// at a stream sequence of the notification stream (StreamSeq).
type RetryProgress struct {
	EventID   int64  `json:"event_id,omitempty"`
	StreamSeq int64  `json:"reference_stream_seq,omitempty"`
	Initial   int    `json:"initial_attempts"`
	Final     int    `json:"final_attempts"`
	Failures  int    `json:"missing_store_retries"`
	NamedAt   string `json:"naming_line_at"`
	Ordinals  []int  `json:"retry_attempt_ordinals"`
}

// Complete is whether the proof establishes two retries of one known kind after its naming attempt.
func (p RetryProgress) Complete() bool {
	return p.CompleteFor(OutboxRetry) || p.CompleteFor(RedeliveryRetry)
}

// CompleteFor is whether the proof establishes two retries of kind after a timestamped naming attempt.
func (p RetryProgress) CompleteFor(kind RetryKind) bool {
	if _, err := time.Parse(time.RFC3339Nano, p.NamedAt); err != nil ||
		p.Initial <= 0 || p.Final < p.Initial+2 || p.Failures < 2 {
		return false
	}
	switch kind {
	case OutboxRetry:
		return p.EventID > 0 && p.StreamSeq == 0
	case RedeliveryRetry:
		return p.StreamSeq > 0 && p.EventID == 0
	}
	return false
}

// The barriers an observation window follows.
const (
	// BarrierStart is the start itself, of a process that served no point.
	BarrierStart = "start"
	// BarrierServing is the serving point.
	BarrierServing = "serving"
	// BarrierEvents is the end of the last event the rig drove before the window.
	BarrierEvents = "events"
	// BarrierNamed is the line that names the store the hub lacks.
	BarrierNamed = "named"
)

// ObservationPlan is how long a start is observed. The run's shape alone sets it, never a time the
// run measured, so the two builds of a run take equal plans however fast each is.
type ObservationPlan struct {
	// Window is how long the start runs on from its barrier.
	Window time.Duration `json:"window_ns"`
	// Serving is how long a start that serves runs on from its serving point, where it names its
	// missing store again each log period, or where the run's starts share a floor.
	Serving time.Duration `json:"serving_ns,omitempty"`
	// Retries is whether the start runs on until its driven event was retried twice.
	Retries bool `json:"retries,omitempty"`
}

// Observation is one start's observation window: the barrier it follows and when the start reached
// that, its plan, and how long the start ran on from the barrier and from its serving point.
type Observation struct {
	Barrier string          `json:"barrier"`
	Reached string          `json:"reached"`
	Plan    ObservationPlan `json:"plan"`
	Lasted  time.Duration   `json:"lasted_ns"`
	Served  time.Duration   `json:"served_ns,omitempty"`
}

// RecorderGate is one interval in which the recorder held each new request before an event of the
// rig, until every request already open had ended.
type RecorderGate struct {
	Event   string `json:"event"`
	Closed  string `json:"closed"`
	Drained string `json:"drained"`
	Opened  string `json:"opened"`
}

// The reasons for which a run needs no process: the only two the rig has.
const (
	// SkipSameGrant: the reduced grant takes nothing out of the release's, so the run under the
	// release's grant is this run.
	SkipSameGrant = "the grant less the absent stores' subjects is the release's grant"
	// SkipNoGatedWrite: the register names no create or update of the process with the variable
	// unset, so the control has no write to see.
	SkipNoGatedWrite = "the register names no create or update site of the process"
)

// Skip is the evidence of a run that needed no process, written before its target skips.
type Skip struct {
	Build Build `json:"build"`
	// Identity is the build of the binary file the run would have executed.
	Identity BuildIdentity `json:"build_identity"`
	Reason   string        `json:"reason"`
	// Stores are the stores the run's hub held, sorted, for SkipSameGrant.
	Stores []string `json:"hub_stores,omitempty"`
}

// RecordVersion identifies the format of a record file.
const RecordVersion = "storeaudit-record-v1"

// ReportRecord is one run's record file in its target's test outputs: its report, or its skip.
type ReportRecord struct {
	Version string       `json:"version"`
	Run     RunSelection `json:"run"`
	Report  *Report      `json:"report,omitempty"`
	Skip    *Skip        `json:"skip,omitempty"`
}

func (r ReportRecord) side() (Build, BuildIdentity) {
	switch {
	case r.Report != nil:
		return r.Report.Build, r.Report.Identity
	case r.Skip != nil:
		return r.Skip.Build, r.Skip.Identity
	}
	return "", BuildIdentity{}
}

const recordSuffix = ".storeaudit.json"

const bazelOutputs = "outputs.zip"

// WriteRecord writes record in dir, a target's test outputs, under a name of its run and build.
func WriteRecord(dir string, record ReportRecord) error {
	build, _ := record.side()
	name := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' {
			return r
		}
		return '.'
	}, record.Run.ID)
	record.Version = RecordVersion
	return writeJSONExclusive(filepath.Join(dir, name+"."+string(build)+recordSuffix), record)
}

// ReadRecords reads the record file at path, or each record file under it where it is a directory,
// those in Bazel's archives of test outputs among them.
func ReadRecords(path string) ([]ReportRecord, error) {
	root, err := filepath.EvalSymlinks(path)
	if err != nil {
		return nil, err
	}
	var records []ReportRecord
	err = filepath.WalkDir(root, func(file string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		switch {
		case entry.Name() == bazelOutputs:
			archive, err := zip.OpenReader(file)
			if err != nil {
				return fmt.Errorf("open %s: %w", file, err)
			}
			read, err := readArchive(&archive.Reader)
			records = append(records, read...)
			return errors.Join(err, archive.Close())
		case strings.HasSuffix(file, recordSuffix):
			record, err := readRecord(os.Open(file))
			if err != nil {
				return fmt.Errorf("read %s: %w", file, err)
			}
			records = append(records, record)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(records) == 0 {
		return nil, fmt.Errorf("%s holds no %s file", path, recordSuffix)
	}
	return records, nil
}

func readArchive(archive *zip.Reader) ([]ReportRecord, error) {
	var records []ReportRecord
	for _, file := range archive.File {
		if !strings.HasSuffix(path.Base(file.Name), recordSuffix) {
			continue
		}
		record, err := readRecord(file.Open())
		if err != nil {
			return nil, fmt.Errorf("read %s of an archive: %w", file.Name, err)
		}
		records = append(records, record)
	}
	return records, nil
}

func readRecord(file io.ReadCloser, err error) (ReportRecord, error) {
	if err != nil {
		return ReportRecord{}, err
	}
	data, err := io.ReadAll(file)
	if err := errors.Join(err, file.Close()); err != nil {
		return ReportRecord{}, err
	}
	var record ReportRecord
	if err := decodeJSON(data, &record); err != nil {
		return ReportRecord{}, err
	}
	if record.Version != RecordVersion {
		return ReportRecord{}, fmt.Errorf("the record's version is %q, want %q", record.Version, RecordVersion)
	}
	return record, nil
}
