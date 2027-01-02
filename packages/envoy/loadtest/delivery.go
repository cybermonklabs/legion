package main

import (
	"cmp"
	"context"
	"fmt"
	"log"
	"path/filepath"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

type writeRec struct {
	Marker                  int64
	Kind                    string
	Issue                   string
	Mentions                int
	Sent, Arrival, Response int64
	ConnWait                time.Duration
	Conn                    connInfo
	Status                  int
	TransportErr            string
	Code, ConnFailure       string
	Scheduled               int64
	InWindow                bool
}

type commitRow struct {
	EventID   int64
	Type      string
	Marker    int64
	CommitNs  int64
	CreatedNs int64
}

type commitTagRow struct {
	EventID int64
	Type    string
	Tag     string
	At      *time.Time
	Created *time.Time
}

type receipt struct {
	EventID   int64
	Recv      int64
	Agent     bool
	Published int64
	Session   string
}

type sessionWindow struct {
	Class                                string
	ID                                   string
	Issues                               []string
	SubSent, SubAck, UnsubSent, UnsubAck int64
}

type windowPlace int

const (
	windowOutside windowPlace = iota
	windowExpected
	windowBoundary
)

func (w *sessionWindow) classify(commitNs int64, deadline time.Duration) windowPlace {
	switch {
	case commitNs == 0 || w.SubAck == 0 || commitNs < w.SubSent:
		return windowOutside
	case commitNs <= w.SubAck:
		return windowBoundary
	case w.UnsubAck == 0:
		return windowExpected
	case commitNs >= w.UnsubAck:
		return windowOutside
	case commitNs+int64(deadline) >= w.UnsubAck:
		return windowBoundary
	default:
		return windowExpected
	}
}

type classDelivery struct {
	Sessions  int `json:"sessions"`
	Expected  int `json:"expected"`
	Received  int `json:"received"`
	Lost      int `json:"lost"`
	Duplicate int `json:"duplicate"`
	Boundary  int `json:"boundary"`
}

type eventsSummary struct {
	Offered                    int                      `json:"offered"`
	OfferedPerS                float64                  `json:"offered_per_s"`
	Committed                  int                      `json:"committed"`
	CommittedPerS              float64                  `json:"committed_per_s"`
	ByKind                     map[string]kindSummary   `json:"by_kind"`
	DeliveryMsFromSent         stat                     `json:"delivery_ms_from_sent"`
	DeliveryMsFromArrival      stat                     `json:"delivery_ms_from_arrival"`
	DeliveryMsFromCommit       stat                     `json:"delivery_ms_from_commit"`
	DeliveryMsFromPublish      stat                     `json:"delivery_ms_from_publish"`
	IssueTopicReceipts         int                      `json:"issue_topic_receipts"`
	ExpectedIssueTopicReceipts int                      `json:"expected_issue_topic_receipts"`
	Missing                    int                      `json:"missing"`
	AgentTopicReceipts         int                      `json:"agent_topic_receipts"`
	ByClass                    map[string]classDelivery `json:"by_class,omitempty"`
	OtherEvents                int                      `json:"other_events"`
	OtherReceipts              int                      `json:"other_receipts"`
	CommitTimesMissing         int                      `json:"commit_times_missing"`
	ClockAnomalies             int                      `json:"clock_anomalies"`
	WriteErrors                writeErrors              `json:"write_errors"`
	Refusals                   refusalSummary           `json:"refusals"`
	Answered                   int                      `json:"answered"`
	ConnWaitMs                 stat                     `json:"conn_wait_ms"`
	CommitsError               string                   `json:"commits_error,omitempty"`
}

func (e eventsSummary) commitsUnread() bool { return e.CommitsError != "" }

type kindSummary struct {
	PrimaryType           string `json:"primary_type"`
	Offered               int    `json:"offered"`
	Committed             int    `json:"committed"`
	WriteMs               stat   `json:"write_ms"`
	DeliveryMsFromArrival stat   `json:"delivery_ms_from_arrival"`
	DeliveryMsFromCommit  stat   `json:"delivery_ms_from_commit"`
}

type writeErrors struct {
	Non2xx    int `json:"non_2xx"`
	Transport int `json:"transport"`
}

type deliveryJoin struct {
	writes    []writeRec
	commits   []commitRow
	receipts  []receipt
	watchers  map[string]int
	windows   []sessionWindow
	deadline  time.Duration
	durationS float64
}

type primaryWrite struct {
	w      *writeRec
	commit int64
}

func (j deliveryJoin) join() (eventsSummary, *lostPairsFile) {
	out := eventsSummary{ByKind: map[string]kindSummary{}}
	byMarker := commitsByMarker(j.commits)
	primary := map[int64]primaryWrite{}
	other := map[int64]bool{}
	writeMs := map[string][]float64{}
	classes := newClassCounts(j.windows)
	var connWait []float64
	refusals := newRefusalTally()
	for i := range j.writes {
		w := &j.writes[i]
		if !w.InWindow {
			continue
		}
		k := out.ByKind[w.Kind]
		k.PrimaryType = primaryEventType[w.Kind]
		k.Offered++
		out.Offered++
		connWait = append(connWait, float64(w.ConnWait)/1e6)
		writeLatency := float64(w.Response-w.Arrival) / 1e6
		refusals.add(w.TransportErr != "", w.ConnFailure, w.Status, w.Code, writeLatency)
		if w.Status != 0 {
			out.Answered++
		}
		switch {
		case w.TransportErr != "":
			out.WriteErrors.Transport++
		case w.Status/100 != 2:
			out.WriteErrors.Non2xx++
		default:
			writeMs[w.Kind] = append(writeMs[w.Kind], writeLatency)
		}
		first := primaryCommit(byMarker[w.Marker], k.PrimaryType)
		for _, c := range byMarker[w.Marker] {
			if first == nil || c.EventID != first.EventID {
				other[c.EventID] = true
			}
		}
		if first != nil {
			k.Committed++
			out.Committed++
			out.ExpectedIssueTopicReceipts += j.watchers[w.Issue]
			classes.expect(w.Issue, first.EventID, first.CommitNs, j.deadline)
			primary[first.EventID] = primaryWrite{w: w, commit: first.CommitNs}
			if first.CommitNs == 0 {
				out.CommitTimesMissing++
			}
		}
		out.ByKind[w.Kind] = k
	}
	out.OtherEvents = len(other)

	var fromSent, fromArrival, fromCommit, fromPublish []float64
	kindArrival := map[string][]float64{}
	kindCommit := map[string][]float64{}
	for _, r := range j.receipts {
		t, ok := primary[r.EventID]
		if !ok {
			if other[r.EventID] {
				out.OtherReceipts++
			}
			continue
		}
		if r.Agent {
			out.AgentTopicReceipts++
			continue
		}
		if classes.receive(r) {
			continue
		}
		out.IssueTopicReceipts++
		fromSent = append(fromSent, float64(r.Recv-t.w.Sent)/1e6)
		if r.Published != 0 {
			fromPublish = append(fromPublish, float64(r.Recv-r.Published)/1e6)
		}
		arrival := t.w.Arrival
		ms := float64(r.Recv-arrival) / 1e6
		fromArrival = append(fromArrival, ms)
		kindArrival[t.w.Kind] = append(kindArrival[t.w.Kind], ms)
		if t.commit != 0 {
			ms := float64(r.Recv-t.commit) / 1e6
			fromCommit = append(fromCommit, ms)
			kindCommit[t.w.Kind] = append(kindCommit[t.w.Kind], ms)
			if t.commit < arrival {
				out.ClockAnomalies++
			}
		}
	}
	out.ByClass = classes.summary()
	for _, c := range out.ByClass {
		out.ExpectedIssueTopicReceipts += c.Expected
	}
	out.Missing = out.ExpectedIssueTopicReceipts - out.IssueTopicReceipts
	out.DeliveryMsFromSent = mkStat(fromSent)
	out.DeliveryMsFromArrival = mkStat(fromArrival)
	out.DeliveryMsFromCommit = mkStat(fromCommit)
	out.DeliveryMsFromPublish = mkStat(fromPublish)
	out.ConnWaitMs = mkStat(connWait)
	out.Refusals = refusals.summary()
	for kind, k := range out.ByKind {
		k.WriteMs = mkStat(writeMs[kind])
		k.DeliveryMsFromArrival = mkStat(kindArrival[kind])
		k.DeliveryMsFromCommit = mkStat(kindCommit[kind])
		out.ByKind[kind] = k
	}
	if durationS := j.durationS; durationS > 0 {
		out.OfferedPerS = float64(out.Offered) / durationS
		out.CommittedPerS = float64(out.Committed) / durationS
	}
	return out, j.lostPairs(classes, primary)
}

type owedKey struct {
	session string
	event   int64
}

type classCounts struct {
	byID    map[string]*sessionWindow
	byIssue map[string][]*sessionWindow
	counts  map[string]*classDelivery
	owed    map[owedKey]bool
	got     map[owedKey]bool
}

func newClassCounts(windows []sessionWindow) *classCounts {
	c := &classCounts{byID: map[string]*sessionWindow{}, byIssue: map[string][]*sessionWindow{},
		counts: map[string]*classDelivery{}, owed: map[owedKey]bool{}, got: map[owedKey]bool{}}
	for i := range windows {
		w := &windows[i]
		c.byID[w.ID] = w
		for _, issue := range w.Issues {
			c.byIssue[issue] = append(c.byIssue[issue], w)
		}
		c.class(w.Class).Sessions++
	}
	return c
}

func (c *classCounts) class(name string) *classDelivery {
	cd := c.counts[name]
	if cd == nil {
		cd = &classDelivery{}
		c.counts[name] = cd
	}
	return cd
}

func (c *classCounts) expect(issue string, event, commitNs int64, deadline time.Duration) {
	for _, w := range c.byIssue[issue] {
		switch w.classify(commitNs, deadline) {
		case windowExpected:
			c.class(w.Class).Expected++
			c.owed[owedKey{session: w.ID, event: event}] = true
		case windowBoundary:
			c.class(w.Class).Boundary++
		}
	}
}

func (c *classCounts) receive(r receipt) bool {
	w := c.byID[r.Session]
	if w == nil {
		return false
	}
	k := owedKey{session: r.Session, event: r.EventID}
	if c.got[k] {
		c.class(w.Class).Duplicate++
		return true
	}
	c.got[k] = true
	c.class(w.Class).Received++
	return false
}

func (c *classCounts) summary() map[string]classDelivery {
	if len(c.byID) == 0 {
		return nil
	}
	for _, k := range c.lostKeys() {
		c.class(c.byID[k.session].Class).Lost++
	}
	out := make(map[string]classDelivery, len(c.counts))
	for name, cd := range c.counts {
		out[name] = *cd
	}
	return out
}

func (c *classCounts) lostKeys() []owedKey {
	var out []owedKey
	for k := range c.owed {
		if !c.got[k] {
			out = append(out, k)
		}
	}
	return out
}

const lostPairsName = "lost-pairs.json"

const lostPairLimit = 1000

type lostPair struct {
	EventID           int64  `json:"event_id"`
	Kind              string `json:"kind"`
	Marker            int64  `json:"marker"`
	Issue             string `json:"issue"`
	CommitNs          int64  `json:"commit_ns"`
	Session           string `json:"session"`
	Class             string `json:"class"`
	SubSentNs         int64  `json:"sub_sent_ns"`
	SubAckNs          int64  `json:"sub_ack_ns"`
	UnsubSentNs       int64  `json:"unsub_sent_ns"`
	UnsubAckNs        int64  `json:"unsub_ack_ns"`
	WriteStatus       int    `json:"write_status"`
	WriteError        string `json:"write_error,omitempty"`
	EventReceipts     int    `json:"event_receipts"`
	EventRelayFrames  int    `json:"event_relay_frames"`
	SessionReceived   int    `json:"session_received"`
	SessionLastRecvNs int64  `json:"session_last_recv_ns"`
}

type lostPairsFile struct {
	Lost      int        `json:"lost"`
	Written   int        `json:"written"`
	Limit     int        `json:"limit"`
	Truncated bool       `json:"truncated"`
	Pairs     []lostPair `json:"pairs"`
}

func (j deliveryJoin) lostPairs(c *classCounts, primary map[int64]primaryWrite) *lostPairsFile {
	keys := c.lostKeys()
	if len(keys) == 0 {
		return nil
	}
	slices.SortFunc(keys, func(a, b owedKey) int {
		return cmp.Or(cmp.Compare(primary[a.event].commit, primary[b.event].commit),
			cmp.Compare(a.event, b.event), cmp.Compare(a.session, b.session))
	})
	out := &lostPairsFile{Lost: len(keys), Limit: lostPairLimit, Truncated: len(keys) > lostPairLimit}
	if out.Truncated {
		keys = keys[:lostPairLimit]
	}
	out.Written = len(keys)

	type eventEvidence struct{ receipts, frames int }
	type sessionEvidence struct {
		received int
		last     int64
	}
	events := make(map[int64]*eventEvidence, len(keys))
	sessions := make(map[string]*sessionEvidence, len(keys))
	for _, k := range keys {
		if events[k.event] == nil {
			events[k.event] = &eventEvidence{}
		}
		if sessions[k.session] == nil {
			sessions[k.session] = &sessionEvidence{}
		}
	}
	for k := range c.got {
		if s := sessions[k.session]; s != nil {
			s.received++
		}
	}
	for _, r := range j.receipts {
		if _, ok := primary[r.EventID]; !ok {
			continue
		}
		if e := events[r.EventID]; e != nil {
			e.receipts++
			if r.Published != 0 {
				e.frames++
			}
		}
		if r.Agent {
			continue
		}
		if s := sessions[r.Session]; s != nil && r.Recv > s.last {
			s.last = r.Recv
		}
	}

	out.Pairs = make([]lostPair, 0, len(keys))
	for _, k := range keys {
		p, w := primary[k.event], c.byID[k.session]
		e, s := events[k.event], sessions[k.session]
		out.Pairs = append(out.Pairs, lostPair{
			EventID: k.event, Kind: p.w.Kind, Marker: p.w.Marker, Issue: p.w.Issue, CommitNs: p.commit,
			Session: k.session, Class: w.Class,
			SubSentNs: w.SubSent, SubAckNs: w.SubAck, UnsubSentNs: w.UnsubSent, UnsubAckNs: w.UnsubAck,
			WriteStatus: p.w.Status, WriteError: p.w.TransportErr,
			EventReceipts: e.receipts, EventRelayFrames: e.frames,
			SessionReceived: s.received, SessionLastRecvNs: s.last,
		})
	}
	return out
}

func writeLostPairs(dir string, lost *lostPairsFile, lg *log.Logger) {
	if lost == nil {
		return
	}
	writeJSONFile(filepath.Join(dir, lostPairsName), lost, 0o644, lg)
	lg.Printf("%s: %d lost (write, session) pairs, %d named", lostPairsName, lost.Lost, lost.Written)
}

func commitsByMarker(commits []commitRow) map[int64][]commitRow {
	byMarker := map[int64][]commitRow{}
	for _, c := range commits {
		byMarker[c.Marker] = append(byMarker[c.Marker], c)
	}
	return byMarker
}

func primaryCommit(rows []commitRow, primaryType string) *commitRow {
	var first *commitRow
	for j, c := range rows {
		if c.Type == primaryType && (first == nil || c.EventID < first.EventID) {
			first = &rows[j]
		}
	}
	return first
}

func readCommits(ctx context.Context, pgURL string, nonce int64, markers []int64) ([]commitRow, error) {
	if len(markers) == 0 {
		return nil, nil
	}
	conn, err := pgx.Connect(ctx, pgURL)
	if err != nil {
		return nil, fmt.Errorf("read public.loadtest_event_commits: %w", err)
	}
	defer conn.Close(context.Background())
	tags := make([]string, len(markers))
	for i, m := range markers {
		tags[i] = markerTag(nonce, m)
	}
	rows, err := conn.Query(ctx, `
		select c.event_id, c.type, c.marker,
		       case when current_setting('track_commit_timestamp') = 'on' then pg_xact_commit_timestamp(c.xmin) end,
		       (select e.created_at from public.events e where e.id = c.event_id)
		from public.loadtest_event_commits c where c.marker = any($1)`, tags)
	if err != nil {
		return nil, fmt.Errorf("read public.loadtest_event_commits (is commit-trigger.sql installed?): %w", err)
	}
	defer rows.Close()
	var read []commitTagRow
	for rows.Next() {
		var c commitTagRow
		if err := rows.Scan(&c.EventID, &c.Type, &c.Tag, &c.At, &c.Created); err != nil {
			return nil, fmt.Errorf("read public.loadtest_event_commits: %w", err)
		}
		read = append(read, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read public.loadtest_event_commits: %w", err)
	}
	return runCommits(read, nonce), nil
}

func runCommits(read []commitTagRow, nonce int64) []commitRow {
	var out []commitRow
	for _, r := range read {
		counter, ok := parseMarker(r.Tag, nonce)
		if !ok {
			continue
		}
		c := commitRow{EventID: r.EventID, Type: r.Type, Marker: counter}
		if r.At != nil {
			c.CommitNs = r.At.UnixNano()
		}
		if r.Created != nil {
			c.CreatedNs = r.Created.UnixNano()
		}
		out = append(out, c)
	}
	return out
}
