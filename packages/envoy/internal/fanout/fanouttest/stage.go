package fanouttest

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/contracts"
)

// StageInputs are the directories that Stage reads, which hold a copy of one past day, and the day. The
// program cmd/fanout-pastday wrote them. This tree does not hold it: at commit 487a64ff55 its README gives
// each file's form, and docs/queries/pastday_fanout.sql the rules by which the listener had a session.
type StageInputs struct {
	Stream     string
	Prepared   string
	Logs       string
	Monitoring string
	From, To   time.Time
}

// StageReport is what Stage counted. A message's copies are its To: the sessions the listener had for
// it by pastday_fanout.sql's rules, each session's topics narrowed by its unsubscribes in force
// (versions.jsonl), and a session that gets direct mail after its own end. CopiesUnion counts the
// listener's sessions alone, with each session's topics the union of its subscribe lines, as that
// query's κ_f does.
type StageReport struct {
	LogFirstSeq, LogEndSeq uint64
	Messages               int64
	DataBytes              int64
	Sessions               int
	SessionsListed         int
	Lists                  int64
	Copies, CopiesUnion    int64
	CopiesByFamily         map[string]int64
	CopiesUnionByFamily    map[string]int64
	TimesBack              int64
	ListsDiffer            int64
}

// The kinds of list entry a replay holds: a session's list, and its own end, which ends its
// topics.
const (
	ListKind   = "list"
	OwnEndKind = "own_end"
)

// ReplayForm names the form of a staged replay.
const ReplayForm = "fanout-pace-replay/1"

// ReplayHeader opens a replay: the day, the log's range and the sessions a message's To indexes.
type ReplayHeader struct {
	Form        string    `json:"form"`
	From        time.Time `json:"from"`
	To          time.Time `json:"to"`
	LogFirstSeq uint64    `json:"log_first_seq"`
	LogEndSeq   uint64    `json:"log_end_seq"`
	Sessions    []string  `json:"sessions"`
}

// ReplayMessage is one message of the day's log, as the stream copy keeps it, with To, the
// sessions that are owed a copy: those the listener had for it, and the session whose direct mail it is
// for DirectAfterOwnEnd after that session's own end.
type ReplayMessage struct {
	Seq         uint64    `json:"seq"`
	Time        time.Time `json:"time"`
	Subject     string    `json:"subject"`
	DataBytes   int       `json:"data_bytes"`
	HeaderNames []string  `json:"header_names"`
	Source      string    `json:"source"`
	DeadLetter  bool      `json:"dead_letter"`
	RoleForward string    `json:"role_forward"`
	To          []int32   `json:"to"`
}

// ReplayList is one list entry of a session, which governs the messages after it.
type ReplayList struct {
	Time    time.Time `json:"time"`
	Session string    `json:"session"`
	Kind    string    `json:"kind"`
	Topics  []string  `json:"topics"`
}

// ReplayEnd closes a replay with its counts.
type ReplayEnd struct {
	Messages int64 `json:"messages"`
	Lists    int64 `json:"lists"`
	Copies   int64 `json:"copies"`
}

// ReplayRecord is one line of a replay: a message or a list entry.
type ReplayRecord struct {
	Header  *ReplayHeader  `json:"header,omitempty"`
	Message *ReplayMessage `json:"message,omitempty"`
	List    *ReplayList    `json:"list,omitempty"`
	End     *ReplayEnd     `json:"end,omitempty"`
}

// DirectAfterOwnEnd is how long after a session's own end fan-out still copies its direct mail. The
// listener had no session for such mail. An own end ends the session's topics at once.
const DirectAfterOwnEnd = 72 * time.Hour

type ownEnds map[string]time.Time

func (e ownEnds) take(entry ReplayList) {
	if entry.Kind == OwnEndKind {
		e[entry.Session] = entry.Time
	} else {
		delete(e, entry.Session)
	}
}

func addresseeOf(subject string) (session string, ok bool) {
	if session, ok = strings.CutPrefix(subject, contracts.AgentTopicPrefix); !ok {
		return "", false
	}
	if parent, ok := contracts.TaskSubagentTopicOwner(subject); ok {
		session = parent
	} else if twin, ok := contracts.LegacyTwin(subject); ok {
		session = strings.TrimPrefix(twin, contracts.AgentTopicPrefix)
	}
	return session, true
}

func (e ownEnds) addressee(subject string) (session string, end time.Time, ok bool) {
	if session, ok = addresseeOf(subject); !ok {
		return "", end, false
	}
	end, ok = e[session]
	return session, end, ok
}

func (e ownEnds) addresseeIn(m *ReplayMessage, sessions []string) (place int, end time.Time) {
	session, end, ok := e.addressee(m.Subject)
	if !ok {
		return -1, end
	}
	return slices.IndexFunc(m.To, func(i int32) bool { return sessions[i] == session }), end
}

// Stage writes the replay of the day in to out, zstd-compressed JSON lines: the header, then
// each message of the stream copy in log order with each list entry before the first message at or
// after its time, then the end.
//
// A session's list entries follow when the listener had it, by pastday_fanout.sql's rules: from
// its newest subscribe or refusal line at or after S, the earliest start of the pods then
// running, or with a kept line after it before its next one, until a reaper line; its topics are
// the union of its subscribe lines (epochs.jsonl), narrowed by each unsubscribe in force
// (versions.jsonl). An entry is a list when it starts to have the session or its topics change,
// and an own end when it stops.
//
// A session whose newest entry is its own end gets the messages on its direct names for DirectAfterOwnEnd
// after that entry's time. The day has no other direct names than a session's agent subject and those of its
// subagents. A session that has no entry yet gets nothing.
func Stage(in StageInputs, out io.Writer) (StageReport, error) {
	report := StageReport{CopiesByFamily: map[string]int64{}, CopiesUnionByFamily: map[string]int64{}}
	state, chunks, err := readStreamCopy(in.Stream)
	if err != nil {
		return report, err
	}
	report.LogFirstSeq, report.LogEndSeq = state.FirstSeq, state.EndSeq
	day, err := readDay(in)
	if err != nil {
		return report, err
	}
	report.Sessions = len(day.sessions)
	entries := day.timeline()
	listed := map[int32]bool{}
	for _, e := range entries {
		listed[e.session] = true
	}
	report.SessionsListed = len(listed)

	enc, err := zstd.NewWriter(out)
	if err != nil {
		return report, err
	}
	buffered := bufio.NewWriterSize(enc, 1<<20)
	encoder := json.NewEncoder(buffered)
	encoder.SetEscapeHTML(false)
	ids := make([]string, len(day.sessions))
	for i, s := range day.sessions {
		ids[i] = s.id
	}
	if err := encoder.Encode(ReplayRecord{Header: &ReplayHeader{
		Form: ReplayForm, From: in.From.UTC(), To: in.To.UTC(), LogFirstSeq: state.FirstSeq, LogEndSeq: state.EndSeq, Sessions: ids,
	}}); err != nil {
		return report, err
	}

	inForce, ends := make([]listState, len(day.sessions)), ownEnds{}
	next := 0
	flush := func(until int64) error {
		for ; next < len(entries) && entries[next].at <= until; next++ {
			e := entries[next]
			inForce[e.session] = e.state
			s := day.sessions[e.session]
			list := ReplayList{Time: time.UnixMicro(e.at).UTC(), Session: s.id, Kind: OwnEndKind, Topics: []string{}}
			if e.state.listed {
				list.Kind, list.Topics = ListKind, s.topicsOf(e.state.version)
			}
			ends.take(list)
			if err := encoder.Encode(ReplayRecord{List: &list}); err != nil {
				return err
			}
			report.Lists++
		}
		return nil
	}
	var to []int32
	latest := int64(math.MinInt64)
	err = eachStreamRow(chunks, state, func(m ReplayMessage) error {
		at := m.Time.UnixMicro()
		if at < latest {
			report.TimesBack++
		}
		latest = max(latest, at)
		if err := flush(at); err != nil {
			return err
		}
		family := eventline.SubjectFamily(m.Subject)
		if m.Source == "envoy" && m.DeadLetter {
			family = "sender_notice"
		}
		to = to[:0]
		minute := day.minuteOf(at)
		differs := false
		for _, i := range day.matches[m.Subject] {
			s := day.sessions[i]
			version, listed := s.at(at, day.bound(minute))
			if listed {
				report.CopiesUnion++
				report.CopiesUnionByFamily[family]++
			}
			copied := listed && s.carries(version, m.Subject)
			if copied {
				to = append(to, i)
			}
			if f := inForce[i]; copied != (f.listed && s.carries(f.version, m.Subject)) {
				differs = true
			}
		}
		if differs {
			report.ListsDiffer++
		}
		if session, end, ok := ends.addressee(m.Subject); ok && m.Time.Sub(end) < DirectAfterOwnEnd {
			i := day.index[session]
			if place, held := slices.BinarySearch(to, i); !held {
				to = slices.Insert(to, place, i)
			}
		}
		report.Messages++
		report.DataBytes += int64(m.DataBytes)
		report.Copies += int64(len(to))
		report.CopiesByFamily[family] += int64(len(to))
		m.To = to
		return encoder.Encode(ReplayRecord{Message: &m})
	})
	if err != nil {
		return report, err
	}
	if err := flush(math.MaxInt64); err != nil {
		return report, err
	}
	if err := encoder.Encode(ReplayRecord{End: &ReplayEnd{Messages: report.Messages, Lists: report.Lists, Copies: report.Copies}}); err != nil {
		return report, err
	}
	if err := buffered.Flush(); err != nil {
		return report, err
	}
	return report, enc.Close()
}

// ReadReplay calls each with the header and then every message and list entry of the replay r,
// in order, and returns its header and end once it has checked the end's counts against what it
// read.
func ReadReplay(r io.Reader, each func(ReplayRecord) error) (ReplayHeader, ReplayEnd, error) {
	var header ReplayHeader
	dec, err := zstd.NewReader(r)
	if err != nil {
		return header, ReplayEnd{}, err
	}
	defer dec.Close()
	scanner := bufio.NewScanner(dec)
	scanner.Buffer(make([]byte, 0, 1<<20), 64<<20)
	var counted ReplayEnd
	var end *ReplayEnd
	line := 0
	for scanner.Scan() {
		line++
		var record ReplayRecord
		if err := json.Unmarshal(scanner.Bytes(), &record); err != nil {
			return header, counted, fmt.Errorf("replay line %d: %w", line, err)
		}
		switch {
		case end != nil:
			return header, counted, fmt.Errorf("replay line %d follows the end", line)
		case line == 1:
			if record.Header == nil || record.Header.Form != ReplayForm {
				return header, counted, fmt.Errorf("replay line 1 is no header of form %s", ReplayForm)
			}
			header = *record.Header
		case record.End != nil:
			end = record.End
			continue
		case record.Message != nil:
			counted.Messages++
			counted.Copies += int64(len(record.Message.To))
		case record.List != nil:
			counted.Lists++
		default:
			return header, counted, fmt.Errorf("replay line %d is neither a message nor a list entry", line)
		}
		if err := each(record); err != nil {
			return header, counted, err
		}
	}
	if err := scanner.Err(); err != nil {
		return header, counted, err
	}
	if end == nil {
		return header, counted, errors.New("replay has no end")
	}
	if *end != counted {
		return header, counted, fmt.Errorf("replay's end counts %+v; it holds %+v", *end, counted)
	}
	return header, counted, nil
}

type streamState struct {
	FirstSeq uint64 `json:"first_seq"`
	EndSeq   uint64 `json:"end_seq"`
	NextSeq  uint64 `json:"next_seq"`
	Totals   *struct {
		Kept    uint64 `json:"kept"`
		Deleted uint64 `json:"deleted"`
	} `json:"totals"`
}

type chunk struct {
	path        string
	first, last uint64
}

func readStreamCopy(dir string) (streamState, []chunk, error) {
	var state streamState
	data, err := os.ReadFile(filepath.Join(dir, "state.json"))
	if err != nil {
		return state, nil, err
	}
	if err := json.Unmarshal(data, &state); err != nil {
		return state, nil, fmt.Errorf("state.json: %w", err)
	}
	if state.NextSeq != state.EndSeq || state.FirstSeq >= state.EndSeq {
		return state, nil, fmt.Errorf("state.json: the copy of [%d, %d) stopped at %d", state.FirstSeq, state.EndSeq, state.NextSeq)
	}
	paths, err := filepath.Glob(filepath.Join(dir, "stream-*-*.jsonl"))
	if err != nil {
		return state, nil, err
	}
	var chunks []chunk
	for _, path := range paths {
		first, last, ok := strings.Cut(strings.TrimSuffix(strings.TrimPrefix(filepath.Base(path), "stream-"), ".jsonl"), "-")
		c := chunk{path: path}
		var errFirst, errLast error
		c.first, errFirst = strconv.ParseUint(first, 10, 64)
		c.last, errLast = strconv.ParseUint(last, 10, 64)
		if !ok || errFirst != nil || errLast != nil || c.last < c.first {
			return state, nil, fmt.Errorf("%s names no range of sequences", path)
		}
		chunks = append(chunks, c)
	}
	slices.SortFunc(chunks, func(a, b chunk) int { return compareUint(a.first, b.first) })
	want := state.FirstSeq
	for _, c := range chunks {
		if c.first != want {
			return state, nil, fmt.Errorf("the chunks hold no sequences %d through %d, or hold them twice (%s)", want, c.first-1, c.path)
		}
		want = c.last + 1
	}
	if want != state.EndSeq {
		return state, nil, fmt.Errorf("no chunk holds sequences %d through %d of the state's range", want, state.EndSeq-1)
	}
	return state, chunks, nil
}

func compareUint(a, b uint64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

func eachStreamRow(chunks []chunk, state streamState, each func(ReplayMessage) error) error {
	var kept uint64
	for _, c := range chunks {
		previous := c.first - 1
		err := eachLine(c.path, func(data []byte) error {
			var m ReplayMessage
			if err := json.Unmarshal(data, &m); err != nil {
				return err
			}
			if m.Seq <= previous || m.Seq > c.last {
				return fmt.Errorf("sequence %d after %d, outside [%d, %d] or out of order", m.Seq, previous, c.first, c.last)
			}
			if state.Totals == nil && m.Seq != previous+1 {
				return fmt.Errorf("sequences %d through %d are missing, and state.json names no deletions", previous+1, m.Seq-1)
			}
			previous = m.Seq
			kept++
			return each(m)
		})
		if err != nil {
			return err
		}
		if state.Totals == nil && previous != c.last {
			return fmt.Errorf("%s: sequences %d through %d are missing, and state.json names no deletions", c.path, previous+1, c.last)
		}
	}
	if state.Totals != nil && (kept != state.Totals.Kept || kept+state.Totals.Deleted != state.EndSeq-state.FirstSeq) {
		return fmt.Errorf("the chunks hold %d messages; state.json counts %d kept and %d deleted of %d", kept, state.Totals.Kept, state.Totals.Deleted, state.EndSeq-state.FirstSeq)
	}
	return nil
}

func eachLine(path string, each func([]byte) error) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 0, 1<<16), 64<<20)
	for scanner.Scan() {
		if err := each(scanner.Bytes()); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

func eachRow(pattern string, each func([]byte) error) error {
	paths, err := filepath.Glob(pattern)
	if err != nil {
		return err
	}
	slices.Sort(paths)
	for _, path := range paths {
		if err := eachLine(path, each); err != nil {
			return err
		}
	}
	return nil
}

const (
	subscribeLine = "subscribe"
	refusalLine   = "refusal"
	keptLine      = "kept"
	reapedLine    = "reaped"
)

const noBound = int64(math.MinInt64)

type version struct {
	since, until int64
	topics       []string
	subjects     map[string]bool
}

type stagedSession struct {
	id                  string
	topics              []string
	marks, reaps, kepts []int64
	versions            []version
}

type listState struct {
	listed  bool
	version int
}

type listEntry struct {
	at      int64
	session int32
	state   listState
}

type stagedDay struct {
	from, to  int64
	sessions  []*stagedSession
	index     map[string]int32
	matches   map[string][]int32
	minutes   []int64
	bounds    []int64
	changesAt []int64
}

func readDay(in StageInputs) (*stagedDay, error) {
	index := map[string]int32{}
	day := &stagedDay{from: in.From.UnixMicro(), to: in.To.UnixMicro(), index: index, matches: map[string][]int32{}}
	err := eachLine(filepath.Join(in.Prepared, "epochs.jsonl"), func(data []byte) error {
		var row struct {
			SessionID string   `json:"session_id"`
			Topics    []string `json:"topics"`
		}
		if err := json.Unmarshal(data, &row); err != nil {
			return err
		}
		if _, ok := index[row.SessionID]; ok {
			return fmt.Errorf("session %s has two epochs", row.SessionID)
		}
		index[row.SessionID] = int32(len(day.sessions))
		day.sessions = append(day.sessions, &stagedSession{id: row.SessionID, topics: row.Topics})
		return nil
	})
	if err != nil {
		return nil, err
	}
	err = eachLine(filepath.Join(in.Prepared, "matches.jsonl"), func(data []byte) error {
		var row struct {
			SessionID string `json:"session_id"`
			Subject   string `json:"subject"`
		}
		if err := json.Unmarshal(data, &row); err != nil {
			return err
		}
		i, ok := index[row.SessionID]
		if !ok {
			return fmt.Errorf("a match names session %s, which has no epoch", row.SessionID)
		}
		if !slices.Contains(day.matches[row.Subject], i) {
			day.matches[row.Subject] = append(day.matches[row.Subject], i)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	for subject := range day.matches {
		slices.Sort(day.matches[subject])
	}
	err = eachLine(filepath.Join(in.Prepared, "lines.jsonl"), func(data []byte) error {
		var row struct {
			Kind      string    `json:"kind"`
			SessionID string    `json:"session_id"`
			Timestamp time.Time `json:"timestamp"`
		}
		if err := json.Unmarshal(data, &row); err != nil {
			return err
		}
		i, ok := index[row.SessionID]
		if !ok {
			return nil
		}
		s, at := day.sessions[i], row.Timestamp.UnixMicro()
		switch row.Kind {
		case subscribeLine, refusalLine:
			s.marks = append(s.marks, at)
		case reapedLine:
			s.reaps = append(s.reaps, at)
		case keptLine:
			s.kepts = append(s.kepts, at)
		default:
			return fmt.Errorf("a line of kind %q", row.Kind)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	err = eachLine(filepath.Join(in.Prepared, "versions.jsonl"), func(data []byte) error {
		var row struct {
			SessionID string     `json:"session_id"`
			Since     time.Time  `json:"since"`
			Until     *time.Time `json:"until"`
			Topics    []string   `json:"topics"`
			Subjects  []string   `json:"subjects"`
		}
		if err := json.Unmarshal(data, &row); err != nil {
			return err
		}
		i, ok := index[row.SessionID]
		if !ok {
			return fmt.Errorf("a version names session %s, which has no epoch", row.SessionID)
		}
		v := version{since: row.Since.UnixMicro(), until: math.MaxInt64, topics: row.Topics, subjects: map[string]bool{}}
		if row.Until != nil {
			v.until = row.Until.UnixMicro()
		}
		for _, subject := range row.Subjects {
			v.subjects[subject] = true
		}
		day.sessions[i].versions = append(day.sessions[i].versions, v)
		return nil
	})
	if err != nil {
		return nil, err
	}
	for _, s := range day.sessions {
		slices.Sort(s.marks)
		slices.Sort(s.reaps)
		slices.Sort(s.kepts)
		slices.SortFunc(s.versions, func(a, b version) int { return compareInt(a.since, b.since) })
		for i := 1; i < len(s.versions); i++ {
			if s.versions[i].since < s.versions[i-1].until {
				return nil, fmt.Errorf("session %s has versions that overlap at %d", s.id, s.versions[i].since)
			}
		}
	}
	return day, day.readBounds(in)
}

func (d *stagedDay) readBounds(in StageInputs) error {
	starts := map[string]int64{}
	err := eachRow(filepath.Join(in.Logs, "lifetime-*.jsonl"), func(data []byte) error {
		var row struct {
			Timestamp time.Time `json:"timestamp"`
			Pod       string    `json:"pod"`
		}
		if err := json.Unmarshal(data, &row); err != nil {
			return err
		}
		at := row.Timestamp.UnixMicro()
		if started, ok := starts[row.Pod]; !ok || at < started {
			starts[row.Pod] = at
		}
		return nil
	})
	if err != nil {
		return err
	}
	firstMarks := map[string]int64{}
	err = eachLine(filepath.Join(in.Prepared, "pods.jsonl"), func(data []byte) error {
		var row struct {
			FirstMark time.Time `json:"first_mark"`
			Pod       string    `json:"pod"`
		}
		if err := json.Unmarshal(data, &row); err != nil {
			return err
		}
		firstMarks[row.Pod] = row.FirstMark.UnixMicro()
		return nil
	})
	if err != nil {
		return err
	}
	ran := map[int64]map[string]bool{}
	ranIn := func(minute time.Time, pod string) {
		m := minute.UTC().Truncate(time.Minute).UnixMicro()
		if ran[m] == nil {
			ran[m] = map[string]bool{}
		}
		ran[m][pod] = true
	}
	err = eachRow(filepath.Join(in.Monitoring, "gauge-*.jsonl"), func(data []byte) error {
		var row struct {
			Time time.Time `json:"time"`
			Pod  string    `json:"pod"`
		}
		if err := json.Unmarshal(data, &row); err != nil {
			return err
		}
		ranIn(row.Time, row.Pod)
		return nil
	})
	if err != nil {
		return err
	}
	err = eachRow(filepath.Join(in.Monitoring, "entries-*.jsonl"), func(data []byte) error {
		var row struct {
			Minute time.Time `json:"minute"`
			Pod    string    `json:"pod"`
			Lines  float64   `json:"lines"`
		}
		if err := json.Unmarshal(data, &row); err != nil {
			return err
		}
		if row.Lines > 0 {
			ranIn(row.Minute, row.Pod)
		}
		return nil
	})
	if err != nil {
		return err
	}
	runMinutes := slices.Sorted(maps.Keys(ran))
	minute := int64(time.Minute / time.Microsecond)
	for m := in.From.UTC().Truncate(time.Minute).UnixMicro(); m < d.to; m += minute {
		bound := noBound
		k := sort.Search(len(runMinutes), func(i int) bool { return runMinutes[i] > m }) - 1
		if k >= 0 {
			counted := false
			since := int64(math.MaxInt64)
			for _, rm := range runMinutes[max(0, k-60) : k+1] {
				for pod := range ran[rm] {
					first, ok := firstMarks[pod]
					if !ok || first >= m+minute {
						continue
					}
					started, ok := starts[pod]
					if !ok {
						started = noBound
					}
					since, counted = min(since, started), true
				}
			}
			if counted {
				bound = since
			}
		}
		if n := len(d.bounds); n > 0 && d.bounds[n-1] != bound {
			d.changesAt = append(d.changesAt, m)
		}
		d.minutes = append(d.minutes, m)
		d.bounds = append(d.bounds, bound)
	}
	return nil
}

func (d *stagedDay) minuteOf(at int64) int {
	return sort.Search(len(d.minutes), func(i int) bool { return d.minutes[i] > at }) - 1
}

func (d *stagedDay) bound(minute int) int64 {
	if minute < 0 {
		return d.bounds[0]
	}
	return d.bounds[minute]
}

func (s *stagedSession) at(t, bound int64) (int, bool) {
	i := sort.Search(len(s.marks), func(i int) bool { return s.marks[i] > t }) - 1
	if i < 0 {
		return -1, false
	}
	mark := s.marks[i]
	if r := firstAfter(s.reaps, mark); r != math.MaxInt64 && r <= t {
		return -1, false
	}
	next := firstAfter(s.marks, mark)
	kept := firstAfter(s.kepts, mark)
	if mark < bound && !(kept != math.MaxInt64 && kept < next) {
		return -1, false
	}
	for v, ver := range s.versions {
		if ver.since <= t && t < ver.until {
			return v, true
		}
	}
	return -1, true
}

func firstAfter(sorted []int64, t int64) int64 {
	i := sort.Search(len(sorted), func(i int) bool { return sorted[i] > t })
	if i == len(sorted) {
		return math.MaxInt64
	}
	return sorted[i]
}

func (s *stagedSession) carries(version int, subject string) bool {
	return version < 0 || s.versions[version].subjects[subject]
}

func (s *stagedSession) topicsOf(version int) []string {
	if version < 0 {
		return s.topics
	}
	return s.versions[version].topics
}

func (d *stagedDay) timeline() []listEntry {
	var entries []listEntry
	for i, s := range d.sessions {
		times := []int64{d.from}
		inDay := func(at int64) {
			if at > d.from && at < d.to {
				times = append(times, at)
			}
		}
		for _, at := range s.marks {
			inDay(at)
		}
		for _, at := range s.reaps {
			inDay(at)
		}
		for _, v := range s.versions {
			inDay(v.since)
			inDay(v.until)
		}
		for _, at := range d.changesAt {
			inDay(at)
		}
		slices.Sort(times)
		times = slices.Compact(times)
		previous := listState{version: -1}
		for _, at := range times {
			v, listed := s.at(at, d.bound(d.minuteOf(at)))
			now := listState{listed: listed, version: v}
			if !listed {
				now.version = -1
			}
			if now != previous && (listed || previous.listed) {
				entries = append(entries, listEntry{at: at, session: int32(i), state: now})
			}
			previous = now
		}
	}
	slices.SortStableFunc(entries, func(a, b listEntry) int {
		if a.at != b.at {
			return compareInt(a.at, b.at)
		}
		return int(a.session - b.session)
	})
	return entries
}

func compareInt(a, b int64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}
