package main

import (
	"encoding/csv"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

type restartTimes struct {
	OldPID       int   `json:"old_pid"`
	NewPID       int   `json:"new_pid"`
	KillNs       int64 `json:"kill_ns"`
	FirstStartNs int64 `json:"first_start_ns"`
	RestartNs    int64 `json:"restart_ns"`
	AnsweredNs   int64 `json:"answered_ns"`
	Starts       int   `json:"starts"`
}

func (t restartTimes) validate() error {
	for _, f := range []struct {
		name string
		ns   int64
	}{{"kill_ns", t.KillNs}, {"restart_ns", t.RestartNs}, {"answered_ns", t.AnsweredNs}} {
		if f.ns <= 0 {
			return fmt.Errorf("restart times: %s is missing", f.name)
		}
	}
	if t.RestartNs < t.KillNs || t.AnsweredNs < t.RestartNs {
		return fmt.Errorf("restart times: the kill (%d), the restart (%d) and the first answer (%d) are not in order", t.KillNs, t.RestartNs, t.AnsweredNs)
	}
	return nil
}

type relayFrameRow struct {
	Session   string
	Subject   string
	Seq       uint64
	Delivered int
	StoredAt  int64
	Recv      int64
	EventID   int64
	Identity  string
	Done      bool
}

type duplicateFrame struct {
	Session     string `json:"session"`
	EventID     int64  `json:"event_id"`
	StreamSeq   uint64 `json:"stream_seq"`
	Subject     string `json:"subject"`
	When        string `json:"when"`
	RecvNs      int64  `json:"recv_ns"`
	EarlierDone bool   `json:"earlier_copy_done_answered"`
	Identity    string `json:"identity"`
	Verdict     string `json:"verdict"`
}

const (
	verdictLedgerDedupe        = "ledger_dedupe"
	verdictUnwrittenRedelivery = "unwritten_redelivery"
	verdictShownTwice          = "shown_twice"
)

type duplicateCounts struct {
	Total               int `json:"total"`
	BeforeKill          int `json:"before_the_kill"`
	AfterKill           int `json:"after_the_kill"`
	LedgerDedupe        int `json:"ledger_dedupe"`
	UnwrittenRedelivery int `json:"unwritten_redelivery"`
	ShownTwice          int `json:"shown_twice"`
}

type restartReport struct {
	Run                           string           `json:"run"`
	ListenerDownS                 float64          `json:"listener_down_s"`
	Starts                        int              `json:"starts"`
	FirstStartToRestartMs         float64          `json:"first_start_to_restart_ms"`
	RestartToFirstAnswerMs        float64          `json:"restart_to_first_answer_ms"`
	Frames                        int              `json:"frames"`
	SessionsWithBacklog           int              `json:"sessions_with_backlog"`
	BacklogFrames                 int              `json:"backlog_frames"`
	BacklogFramesPerSessionMedian float64          `json:"backlog_frames_per_session_median"`
	BacklogMsAfterRestart         stat             `json:"backlog_ms_after_restart"`
	BacklogMsAfterFirstAnswerMax  float64          `json:"backlog_ms_after_first_answer_max"`
	BacklogPublished              int              `json:"backlog_published"`
	BacklogPublishErrors          int              `json:"backlog_publish_errors"`
	BacklogReceivedOnce           int              `json:"backlog_envelopes_received_once"`
	BacklogReceivedTwice          int              `json:"backlog_envelopes_received_more_than_once"`
	BacklogMissing                int              `json:"backlog_envelopes_missing"`
	BacklogMissingIDs             []int64          `json:"backlog_envelopes_missing_ids,omitempty"`
	DuplicateCounts               duplicateCounts  `json:"duplicate_counts"`
	Duplicates                    []duplicateFrame `json:"duplicates"`
}

func (r restartReport) shownTwice() []duplicateFrame {
	var out []duplicateFrame
	for _, d := range r.Duplicates {
		if d.Verdict == verdictShownTwice {
			out = append(out, d)
		}
	}
	return out
}

const maxDuplicatesListed = 500

func buildRestartReport(frames []relayFrameRow, times restartTimes, backlog backlogSummary) restartReport {
	out := restartReport{
		ListenerDownS:          float64(times.RestartNs-times.KillNs) / 1e9,
		Starts:                 times.Starts,
		FirstStartToRestartMs:  float64(times.RestartNs-times.FirstStartNs) / 1e6,
		RestartToFirstAnswerMs: float64(times.AnsweredNs-times.RestartNs) / 1e6,
		Frames:                 len(frames),
		BacklogPublished:       backlog.Published,
		BacklogPublishErrors:   backlog.PublishErrors,
		Duplicates:             []duplicateFrame{},
	}
	type key struct {
		session string
		seq     uint64
	}
	first := map[key]relayFrameRow{}
	last := map[string]int64{}
	count := map[string]int{}
	received := map[int64]int{}
	for _, f := range frames {
		k := key{f.Session, f.Seq}
		if earlier, ok := first[k]; ok {
			out.Duplicates = append(out.Duplicates, classifyDuplicate(f, earlier, times.KillNs))
			continue
		}
		first[k] = f
		if backlog.IDFrom <= f.EventID && f.EventID <= backlog.IDTo {
			received[f.EventID]++
		}
		inOutage := times.KillNs <= f.StoredAt && f.StoredAt < times.AnsweredNs
		inFlight := f.StoredAt < times.KillNs && f.Recv >= times.KillNs
		if inOutage || inFlight {
			count[f.Session]++
			last[f.Session] = max(last[f.Session], f.Recv)
		}
	}
	for _, d := range out.Duplicates {
		out.DuplicateCounts.Total++
		if d.When == whenBeforeKill {
			out.DuplicateCounts.BeforeKill++
		} else {
			out.DuplicateCounts.AfterKill++
		}
		switch d.Verdict {
		case verdictLedgerDedupe:
			out.DuplicateCounts.LedgerDedupe++
		case verdictUnwrittenRedelivery:
			out.DuplicateCounts.UnwrittenRedelivery++
		case verdictShownTwice:
			out.DuplicateCounts.ShownTwice++
		}
	}
	if len(out.Duplicates) > maxDuplicatesListed {
		kept := out.shownTwice()
		for _, d := range out.Duplicates {
			if len(kept) >= maxDuplicatesListed {
				break
			}
			if d.Verdict != verdictShownTwice {
				kept = append(kept, d)
			}
		}
		out.Duplicates = kept
	}
	out.SessionsWithBacklog = len(last)
	var times0 []float64
	var per []float64
	var lastRecv int64
	for session, recv := range last {
		times0 = append(times0, float64(recv-times.RestartNs)/1e6)
		per = append(per, float64(count[session]))
		out.BacklogFrames += count[session]
		lastRecv = max(lastRecv, recv)
	}
	out.BacklogMsAfterRestart = mkStat(times0)
	if len(per) > 0 {
		sort.Float64s(per)
		out.BacklogFramesPerSessionMedian = pct(per, 50)
		out.BacklogMsAfterFirstAnswerMax = float64(lastRecv-times.AnsweredNs) / 1e6
	}
	for id := backlog.IDFrom; backlog.IDFrom > 0 && id <= backlog.IDTo; id++ {
		switch n := received[id]; {
		case n == 0:
			out.BacklogMissing++
			if len(out.BacklogMissingIDs) < 20 {
				out.BacklogMissingIDs = append(out.BacklogMissingIDs, id)
			}
		case n == 1:
			out.BacklogReceivedOnce++
		default:
			out.BacklogReceivedTwice++
		}
	}
	return out
}

const (
	whenBeforeKill = "before the kill"
	whenAfterKill  = "after the kill"
)

func classifyDuplicate(copied, earlier relayFrameRow, killNs int64) duplicateFrame {
	d := duplicateFrame{
		Session: copied.Session, EventID: copied.EventID, StreamSeq: copied.Seq, Subject: copied.Subject,
		When: whenAfterKill, RecvNs: copied.Recv, EarlierDone: earlier.Done, Identity: copied.Identity,
	}
	if copied.Recv < killNs {
		d.When = whenBeforeKill
	}
	switch {
	case !earlier.Done:
		d.Verdict = verdictUnwrittenRedelivery
	case d.Identity != "":
		d.Verdict = verdictLedgerDedupe
	default:
		d.Verdict = verdictShownTwice
	}
	return d
}

func readRelayFrames(path string) ([]relayFrameRow, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	rows, err := csv.NewReader(f).ReadAll()
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if len(rows) == 0 {
		return nil, fmt.Errorf("%s is empty", path)
	}
	column := map[string]int{}
	for i, name := range rows[0] {
		column[name] = i
	}
	for _, name := range []string{"session", "subject", "stream_seq", "delivered", "stored_at_ns", "recv_ns", "event_id", "identity", "done"} {
		if _, ok := column[name]; !ok {
			return nil, fmt.Errorf("%s has no %q column; it was written by a build before the restart report", path, name)
		}
	}
	out := make([]relayFrameRow, 0, len(rows)-1)
	for i, row := range rows[1:] {
		at := func(name string) string {
			if j := column[name]; j < len(row) {
				return row[j]
			}
			return ""
		}
		rec := relayFrameRow{Session: at("session"), Subject: at("subject"), Identity: at("identity")}
		rec.Seq, err = strconv.ParseUint(at("stream_seq"), 10, 64)
		if err != nil {
			return nil, fmt.Errorf("%s line %d: stream_seq %q: %w", path, i+2, at("stream_seq"), err)
		}
		for _, field := range []struct {
			name string
			dst  *int64
		}{{"stored_at_ns", &rec.StoredAt}, {"recv_ns", &rec.Recv}, {"event_id", &rec.EventID}} {
			if *field.dst, err = strconv.ParseInt(at(field.name), 10, 64); err != nil {
				return nil, fmt.Errorf("%s line %d: %s %q: %w", path, i+2, field.name, at(field.name), err)
			}
		}
		if rec.Delivered, err = strconv.Atoi(at("delivered")); err != nil {
			return nil, fmt.Errorf("%s line %d: delivered %q: %w", path, i+2, at("delivered"), err)
		}
		if rec.Done, err = strconv.ParseBool(at("done")); err != nil {
			return nil, fmt.Errorf("%s line %d: done %q: %w", path, i+2, at("done"), err)
		}
		out = append(out, rec)
	}
	return out, nil
}

func readJSONFile(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, v); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

const restartReportHelp = `Reads relay-frames.csv, restart.json and backlog.json, and prints the report and writes it as
restart-report.json. "The start" is the start of the listener that stayed up.
  listener_down_s                    the kill to the start
  starts, first_start_to_restart_ms  the start attempts, and the first of them to the start
  restart_to_first_answer_ms         the start to the listener's first answer
  backlog_ms_after_restart           the start to the last backlog frame that each session received,
                                     over the sessions that received one; it does not show that all
                                     of the backlog arrived
  backlog_ms_after_first_answer_max  the same max from the first answer
  sessions_with_backlog, backlog_frames, backlog_frames_per_session_median
                                     how much backlog was received
  backlog_published, backlog_publish_errors
                                     published and publish_errors of backlog.json
  backlog_envelopes_received_once, _received_more_than_once, _missing, _missing_ids
                                     the event-id occurrences retained in backlog.json's id range
                                     after deduplicating by (session, stream sequence): one, more
                                     than one, none, and the first 20 missing ids; these are not
                                     distinct-session counts for arbitrary input files
  frames                             every input frame, including duplicate copies
  duplicate_counts, duplicates       repeated (session, stream sequence) copies: their counts and
                                     listed frames, capped at 500 except that all shown_twice copies
                                     stay; copies are excluded from the backlog counts
A session's backlog is each frame it received that was stored from the kill to the first answer, or
stored before the kill and received after it (in flight at the kill). A duplicate is not counted in
it. The verdict of a duplicate says what the plugin does with it:
  ledger_dedupe         the session had answered the earlier copy done and the frame has a dedupe
                        identity, so the plugin's ledger drops it
  unwritten_redelivery  the earlier copy was not answered done, so the plugin had not written it: the
                        transcript holds the frame once
  shown_twice           the earlier copy was answered done and the frame has no dedupe identity, so
                        the session would be shown it again
A shown_twice frame makes the command exit 1. Missing envelopes and failed publishes do not.`

func runRestartReport(args []string) error {
	fs := newCommandFlagSet("restart-report", flag.ExitOnError)
	run := fs.String("run", "", "the run directory (relay-frames.csv, restart.json, backlog.json; required)")
	framesPath := fs.String("frames", "", "relay-frames.csv path (default <run>/relay-frames.csv)")
	restartPath := fs.String("restart", "", "restart.json path (default <run>/restart.json)")
	backlogPath := fs.String("backlog", "", "backlog.json path (default <run>/backlog.json)")
	out := fs.String("out", "", "where to write the report (default <run>/restart-report.json)")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	if *run == "" {
		return errors.New("-run is required: the directory restart-step.sh wrote")
	}
	path := func(given, name string) string {
		if given != "" {
			return given
		}
		return filepath.Join(*run, name)
	}
	frames, err := readRelayFrames(path(*framesPath, "relay-frames.csv"))
	if err != nil {
		return err
	}
	var times restartTimes
	if err := readJSONFile(path(*restartPath, "restart.json"), &times); err != nil {
		return err
	}
	if err := times.validate(); err != nil {
		return err
	}
	var backlog backlogSummary
	if err := readJSONFile(path(*backlogPath, "backlog.json"), &backlog); err != nil {
		return err
	}
	report := buildRestartReport(frames, times, backlog)
	report.Run = *run
	b, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(path(*out, "restart-report.json"), append(b, '\n'), 0o644); err != nil {
		return err
	}
	fmt.Printf("%s\n", b)
	if defects := report.shownTwice(); len(defects) > 0 {
		named := make([]string, 0, 5)
		for _, d := range defects[:min(len(defects), 5)] {
			named = append(named, fmt.Sprintf("%s stream seq %d (event %d, %s)", d.Session, d.StreamSeq, d.EventID, d.When))
		}
		return fmt.Errorf("run %s: %d relay frames would reach a session's transcript twice under the plugin's rules (a copy of a frame the session had answered done, carrying no dedupe identity the ledger could match): %s",
			*run, len(defects), strings.Join(named, "; "))
	}
	return nil
}
