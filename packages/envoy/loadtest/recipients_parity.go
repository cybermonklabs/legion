package main

// loadgen recipients-parity: the comparison of the parity run (README.md, "Recipient parity
// across two builds"). It reads, by SQL, the events that one replay made with the base's build and
// the events that the same replay made with the head's build, each in a database of its own, and
// holds the head's recipients, the addressees of the rows its writes wrote at the commit
// (event_recipients, at_commit), to the base publisher's, the session and role subjects of its
// published_destinations and refused_destinations. It also holds the head's own sends to its rows.
// It names every event it lists by its key and ids, and every addressee by its session id or role
// name: it prints no row text.

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// The limits a write family's server time is held to at the head (dispatch://INFRA-6722).
const (
	parityWriteP95LimitMs = 500
	parityWriteP99LimitMs = 2000
)

// parityStep is what one replay step's directory gives the comparison: the seed's highest event
// id (meta.json replay.replay_seed_max_event_id), above which the step's own events lie, the
// window's start, from which its request lines are read, and the ids its actions produced
// (replay-ids.jsonl).
type parityStep struct {
	Dir            string
	SeedMaxEventID int64
	WindowStart    time.Time
	IDs            []replayIDRow
}

// readParityStep reads a step directory, refusing one whose meta.json names no
// replay_seed_max_event_id, since its events cannot then be told from the seed's.
func readParityStep(dir string) (parityStep, error) {
	b, err := os.ReadFile(filepath.Join(dir, "meta.json"))
	if err != nil {
		return parityStep{}, fmt.Errorf("step %s: %w", dir, err)
	}
	var meta struct {
		WindowStart time.Time `json:"window_start"`
		Replay      *struct {
			SeedMaxEventID *int64 `json:"replay_seed_max_event_id"`
		} `json:"replay"`
	}
	if err := json.Unmarshal(b, &meta); err != nil {
		return parityStep{}, fmt.Errorf("step %s: meta.json: %w", dir, err)
	}
	if meta.Replay == nil || meta.Replay.SeedMaxEventID == nil {
		return parityStep{}, fmt.Errorf("step %s: meta.json names no replay.replay_seed_max_event_id, so its replayed events cannot be told from the seed's; run the step again with a loadgen that records it", dir)
	}
	f, err := os.Open(filepath.Join(dir, replayIDsFile))
	if err != nil {
		return parityStep{}, fmt.Errorf("step %s: %w", dir, err)
	}
	defer f.Close()
	ids, err := decodeReplayIDs(f)
	if err != nil {
		return parityStep{}, fmt.Errorf("step %s: %s: %w", dir, replayIDsFile, err)
	}
	return parityStep{Dir: dir, SeedMaxEventID: *meta.Replay.SeedMaxEventID, WindowStart: meta.WindowStart, IDs: ids}, nil
}

// The kinds of addressee.
const (
	parityKindSession = "session"
	parityKindRole    = "role"
)

// parityAddressee is a session by its id, or a role by its project and name ("LINUX.lead"), the
// form each of the role's spellings reads as (contracts.CanonicalRole).
type parityAddressee struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

func (a parityAddressee) String() string { return a.Kind + ":" + a.ID }

func paritySessionOf(id string) parityAddressee {
	return parityAddressee{Kind: parityKindSession, ID: id}
}

func parityRoleOf(role string) parityAddressee {
	project, name, _ := contracts.CanonicalRole(role)
	return parityAddressee{Kind: parityKindRole, ID: project + "." + name}
}

// parityRow is one event_recipients row of a head event, as stored.
type parityRow struct {
	Kind, Addressee, Reason string
	AtCommit                bool
}

func (r parityRow) addressee() parityAddressee {
	if r.Kind == parityKindRole {
		return parityRoleOf(r.Addressee)
	}
	return paritySessionOf(r.Addressee)
}

// parityPublishedReason is the reason of a row the catch-up pass writes from an event's
// published_destinations, which no write of a marked event writes.
const parityPublishedReason = "published"

// parityEvent is one event a run's database holds, as the comparison reads it: its owner (the
// issue, the document or the project), the issue it is on (its own, or its document's), the
// document it names (its own, its comment's anchor, or the payload's artifact), its seq, type and
// payload id and reply_to, when it was created and published (zero while unpublished), the
// subjects its outbox published to and those NATS refused for good, and for a head event its mark
// and rows. Taken is the session of each taken attempt of its own mention intents in its run's
// database, "" for one that counts under no session (an unpinned role target).
type parityEvent struct {
	ID                               int64
	IssueKey, ArtifactID, ProjectKey string
	Issue, Document                  string
	Seq                              int64
	Type, PayloadID, ReplyTo         string
	CreatedAt, PublishedAt           time.Time
	Published, Refused               []string
	Marked                           bool
	Rows                             []parityRow
	Taken                            []string
}

// thread is the comment thread a comment event is in: the root it replies to, or its own.
func (ev parityEvent) thread() string {
	if !strings.HasPrefix(ev.Type, "comment.") {
		return ""
	}
	return cmp.Or(ev.ReplyTo, ev.PayloadID)
}

// reasons are the reasons of the rows the event's write wrote at the commit, each once, sorted.
func (ev parityEvent) reasons() []string {
	var out []string
	for _, r := range ev.Rows {
		if r.AtCommit && !slices.Contains(out, r.Reason) {
			out = append(out, r.Reason)
		}
	}
	slices.Sort(out)
	return out
}

// parityRun is one run: its step directory, its database's public.loadtest_replay_ids (the seed's
// map) and its events.
type parityRun struct {
	Step   parityStep
	Seed   map[[2]string]string
	Events []parityEvent
}

// replayed are the run's events above the seed's highest event id, by id: the run's own, told
// from the seed's by the corpus and never by a mark.
func (r parityRun) replayed() []parityEvent {
	var out []parityEvent
	for _, ev := range r.Events {
		if ev.ID > r.Step.SeedMaxEventID {
			out = append(out, ev)
		}
	}
	slices.SortFunc(out, func(a, b parityEvent) int { return cmp.Compare(a.ID, b.ID) })
	return out
}

// parityIDKinds are the kinds of logged object whose local ids an event names as its owner or its
// payload id.
var parityIDKinds = []string{idIssue, idArtifact, idComment, idAsk, idMessage}

// logged maps each local id of a logged object, in the seed's map and the run's own record, back
// to its logged id; where two logged ids map to one local id, the lower names it.
func (r parityRun) logged() map[string]string {
	out := map[string]string{}
	put := func(kind, logged, local string) {
		if !slices.Contains(parityIDKinds, kind) {
			return
		}
		if old, ok := out[local]; !ok || logged < old {
			out[local] = logged
		}
	}
	for k, local := range r.Seed {
		put(k[0], k[1], local)
	}
	for _, row := range r.Step.IDs {
		put(row.Kind, row.LoggedID, row.LocalID)
	}
	return out
}

// parityKey names an event the same way in both runs: its canonical owner (an issue key, a
// document's or an issue's logged id where one maps, else the local one, or a project key), its
// type, its canonical payload id (the logged id where one maps, the raw value otherwise) and its
// ordinal by seq among the run's events of those three.
type parityKey struct {
	Owner, Type, PayloadID string
	Ordinal                int
}

func (k parityKey) String() string {
	return fmt.Sprintf("%s %s %s #%d", k.Owner, k.Type, cmp.Or(k.PayloadID, "-"), k.Ordinal)
}

// keys keys each replayed event of the run by its id.
func (r parityRun) keys() map[int64]parityKey {
	logged := r.logged()
	canonical := func(id string) string {
		if l, ok := logged[id]; ok && id != "" {
			return l
		}
		return id
	}
	type group struct{ owner, typ, payload string }
	groups := map[group][]parityEvent{}
	for _, ev := range r.replayed() {
		var owner string
		switch {
		case ev.IssueKey != "":
			owner = "issue:" + canonical(ev.IssueKey)
		case ev.ArtifactID != "":
			owner = "artifact:" + canonical(ev.ArtifactID)
		default:
			owner = "project:" + ev.ProjectKey
		}
		g := group{owner, ev.Type, canonical(ev.PayloadID)}
		groups[g] = append(groups[g], ev)
	}
	keys := make(map[int64]parityKey, len(r.Events))
	for g, evs := range groups {
		slices.SortFunc(evs, func(a, b parityEvent) int { return cmp.Or(cmp.Compare(a.Seq, b.Seq), cmp.Compare(a.ID, b.ID)) })
		for i, ev := range evs {
			keys[ev.ID] = parityKey{Owner: g.owner, Type: g.typ, PayloadID: g.payload, Ordinal: i}
		}
	}
	return keys
}

// subjectAddressee reads a destination subject, in whichever form it is (contracts.TopicForms), as
// the session or the role it reaches. An owner's subject (outbox.OwnerSubjects: the envelope's
// topic and the project form of an issue's subject) and an intent: subject of the relay reach
// neither, so they are no addressee.
func subjectAddressee(subject string) (parityAddressee, bool) {
	if rest, ok := strings.CutPrefix(subject, contracts.AgentTopicPrefix); ok && rest != "" {
		// The old form names the session alone, the new one a project and then the session; a
		// session id with a dot in it has no new form, so the subject names it whole.
		for _, form := range contracts.TopicForms(subject) {
			if session, ok := strings.CutPrefix(form, contracts.AgentTopicPrefix); ok && !strings.Contains(session, ".") {
				return paritySessionOf(session), true
			}
		}
		return paritySessionOf(rest), true
	}
	if rest, ok := strings.CutPrefix(subject, contracts.RoleTopicPrefix); ok && rest != "" {
		return parityRoleOf(rest), true
	}
	return parityAddressee{}, false
}

// baseRecipients are the addressees an event's outbox sent to: the sessions and roles of its
// published_destinations and refused_destinations.
func baseRecipients(ev parityEvent) map[parityAddressee]bool {
	set := map[parityAddressee]bool{}
	for _, subjects := range [][]string{ev.Published, ev.Refused} {
		for _, s := range subjects {
			if a, ok := subjectAddressee(s); ok {
				set[a] = true
			}
		}
	}
	return set
}

// headRecipients are the addressees of the rows an event's write wrote at the commit.
func headRecipients(ev parityEvent) map[parityAddressee]bool {
	set := map[parityAddressee]bool{}
	for _, r := range ev.Rows {
		if r.AtCommit {
			set[r.addressee()] = true
		}
	}
	return set
}

// takeOut applies the mention rule to an event that holds a taken attempt of its own mention
// intents: each session that holds such an attempt (taken) leaves both sets, since the batch skips
// the copy of a mentioned session, and so does each role of named that recorded does not hold,
// since it skips the copy of the role the session holds and of a role whose own mention was taken.
// It answers how many sessions and roles it took out.
func takeOut(recorded, named map[parityAddressee]bool, taken []string) (sessions, roles int) {
	seen := map[string]bool{}
	for _, id := range taken {
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		a := paritySessionOf(id)
		if recorded[a] || named[a] {
			delete(recorded, a)
			delete(named, a)
			sessions++
		}
	}
	for a := range named {
		if a.Kind == parityKindRole && !recorded[a] {
			delete(named, a)
			roles++
		}
	}
	return sessions, roles
}

// The kinds of change the base committed between an event's creation and its publish that can
// move an addressee.
const (
	parityChangeClaim   = "claim"
	parityChangeRoute   = "route"
	parityChangeFollow  = "follow"
	parityChangeLeave   = "leave"
	parityChangeCredit  = "credit"
	parityChangeComment = "comment"
	parityChangeMention = "mention"
)

// parityChange is one such change: when the base committed it, its kind, the issue it is on, the
// thread of a comment, the comment of a failed mention attempt, and the addressees it names.
type parityChange struct {
	At                     time.Time
	Kind                   string
	Issue, Thread, Comment string
	Names                  []parityAddressee
}

func (c parityChange) String() string {
	where := "on " + c.Issue
	switch c.Kind {
	case parityChangeComment:
		where = "in thread " + c.Thread + " of " + c.Issue
	case parityChangeMention:
		where = "of comment " + c.Comment + " failed"
	}
	return fmt.Sprintf("%s %s at %s", c.Kind, where, c.At.UTC().Format(time.RFC3339Nano))
}

// concerns says whether the change is about the event's issue, its thread or its comment.
func (c parityChange) concerns(ev parityEvent) bool {
	switch c.Kind {
	case parityChangeMention:
		return c.Comment != "" && c.Comment == ev.PayloadID && strings.HasPrefix(ev.Type, "comment.")
	case parityChangeComment:
		return c.Issue == ev.Issue && ev.thread() != "" && c.Thread == ev.thread()
	}
	return c.Issue != "" && c.Issue == ev.Issue
}

// parityInput is everything one comparison reads: both runs, and of the base's database its
// changes and the sessions each issue's primary document and each document credit.
type parityInput struct {
	Base, Head      parityRun
	Changes         []parityChange
	PrimaryCredits  map[string][]string
	DocumentCredits map[string][]string
}

// apart says whether the difference at addressee a, between base event b and its head event h, is
// the move to commit time, and names the change: a change the base committed after b's creation
// and by its publish names a (a route change names the route the head's row recorded too), or a
// is a credit of the primary document or of the document and b's issue gained or lost its route or
// its session claim in that time.
func (in parityInput) apart(b, h parityEvent, a parityAddressee) (string, bool) {
	within := func(at time.Time) bool { return at.After(b.CreatedAt) && !at.After(b.PublishedAt) }
	reason := ""
	for _, r := range h.Rows {
		if r.AtCommit && r.addressee() == a {
			reason = r.Reason
		}
	}
	for _, c := range in.Changes {
		if within(c.At) && c.concerns(b) && (slices.Contains(c.Names, a) || (c.Kind == parityChangeRoute && reason == parityChangeRoute)) {
			return c.String(), true
		}
	}
	credit := a.Kind == parityKindSession &&
		(reason == parityChangeCredit || slices.Contains(in.PrimaryCredits[b.Issue], a.ID) || slices.Contains(in.DocumentCredits[b.Document], a.ID))
	if !credit {
		return "", false
	}
	for _, c := range in.Changes {
		if within(c.At) && c.concerns(b) && (c.Kind == parityChangeRoute || c.Kind == parityChangeClaim) {
			return c.String() + ", and the addressee is a credit", true
		}
	}
	return "", false
}

// The sides of a difference.
const (
	paritySideBase         = "base only"
	paritySideHead         = "head only"
	paritySidePublishedRow = "published row"
	paritySideSentNoRow    = "sent, no row"
	paritySideRowNotSent   = "row, not sent"
)

// parityDifference is one addressee that differs, the side that has it, and, for the move to
// commit time, the change that names it.
type parityDifference struct {
	Addressee parityAddressee `json:"addressee"`
	Side      string          `json:"side"`
	Change    string          `json:"change,omitempty"`
}

func (d parityDifference) String() string {
	s := d.Addressee.String() + " " + d.Side
	if d.Change != "" {
		s += ", change: " + d.Change
	}
	return s
}

// parityEventDiff is one event with its differences.
type parityEventDiff struct {
	Event       string             `json:"event"`
	Differences []parityDifference `json:"differences"`
}

// parityPercentiles are one run's request lines of a write family in its step's window.
type parityPercentiles struct {
	Count int   `json:"count"`
	P95   int64 `json:"p95_ms"`
	P99   int64 `json:"p99_ms"`
}

// parityLatency is a write family's server time in both runs; HeadOverLimit says the head's p95
// or p99 is past its limit.
type parityLatency struct {
	Family        string             `json:"family"`
	Base          *parityPercentiles `json:"base"`
	Head          *parityPercentiles `json:"head"`
	HeadOverLimit bool               `json:"head_over_limit"`
}

// parityReport is what the comparison prints, and writes as JSON under -out.
type parityReport struct {
	Compared         int               `json:"compared"`
	ByType           map[string]int    `json:"compared_by_type"`
	ByReason         map[string]int    `json:"compared_by_reason"`
	SessionsTakenOut int               `json:"sessions_taken_out"`
	RolesTakenOut    int               `json:"roles_taken_out"`
	SetAsideBase     int               `json:"set_aside_base"`
	SetAsideHead     int               `json:"set_aside_head"`
	Differing        []parityEventDiff `json:"differing"`
	Moved            []parityEventDiff `json:"moved"`
	UnmatchedBase    []string          `json:"unmatched_base"`
	UnmatchedHead    []string          `json:"unmatched_head"`
	SendsDiffer      []parityEventDiff `json:"sends_differ"`
	HeadUnpublished  []string          `json:"head_unpublished"`
	NoMark           []string          `json:"no_mark"`
	RowsPerEvent     map[int]int       `json:"rows_per_event"`
	Latency          []parityLatency   `json:"latency"`
	Failed           bool              `json:"failed"`
}

// failed says whether a counted difference remains: a differing event, an unmatched one, a head
// event whose sends and rows differ, one left unpublished whose base event was published, or one
// with no mark. A difference listed apart, as the move to commit time, fails nothing.
func (r *parityReport) failed() bool {
	return len(r.Differing)+len(r.UnmatchedBase)+len(r.UnmatchedHead)+len(r.SendsDiffer)+len(r.HeadUnpublished)+len(r.NoMark) > 0
}

// compareParity matches the replayed events of the two runs by key and compares each pair's
// recipients, then holds each replayed head event to its mark and, once published, its sends to
// its rows.
func compareParity(in parityInput) *parityReport {
	r := &parityReport{
		ByType: map[string]int{}, ByReason: map[string]int{}, RowsPerEvent: map[int]int{},
		Differing: []parityEventDiff{}, Moved: []parityEventDiff{}, UnmatchedBase: []string{}, UnmatchedHead: []string{},
		SendsDiffer: []parityEventDiff{}, HeadUnpublished: []string{}, NoMark: []string{}, Latency: []parityLatency{},
	}
	baseKeys, headKeys := in.Base.keys(), in.Head.keys()
	heads := in.Head.replayed()
	headOf := make(map[parityKey]parityEvent, len(heads))
	for _, h := range heads {
		headOf[headKeys[h.ID]] = h
	}
	matched := map[int64]bool{}
	for _, b := range in.Base.replayed() {
		key := baseKeys[b.ID]
		h, ok := headOf[key]
		if !ok {
			r.UnmatchedBase = append(r.UnmatchedBase, fmt.Sprintf("%s (base %d)", key, b.ID))
			continue
		}
		matched[h.ID] = true
		name := fmt.Sprintf("%s (base %d, head %d)", key, b.ID, h.ID)
		if b.PublishedAt.IsZero() {
			r.SetAsideBase++
			if h.PublishedAt.IsZero() {
				r.SetAsideHead++
			}
			continue
		}
		if h.PublishedAt.IsZero() {
			r.HeadUnpublished = append(r.HeadUnpublished, name)
		}
		r.Compared++
		r.ByType[b.Type]++
		for _, reason := range h.reasons() {
			r.ByReason[reason]++
		}
		recorded, named := baseRecipients(b), headRecipients(h)
		if len(b.Taken)+len(h.Taken) > 0 {
			sessions, roles := takeOut(recorded, named, append(slices.Clone(b.Taken), h.Taken...))
			r.SessionsTakenOut += sessions
			r.RolesTakenOut += roles
		}
		var counted, moved []parityDifference
		for _, a := range sortedUnion(recorded, named) {
			if recorded[a] == named[a] {
				continue
			}
			d := parityDifference{Addressee: a, Side: paritySideHead}
			if recorded[a] {
				d.Side = paritySideBase
			}
			if change, ok := in.apart(b, h, a); ok {
				d.Change = change
				moved = append(moved, d)
			} else {
				counted = append(counted, d)
			}
		}
		counted = append(counted, publishedRows(h)...)
		if len(counted) > 0 {
			r.Differing = append(r.Differing, parityEventDiff{Event: name, Differences: counted})
		}
		if len(moved) > 0 {
			r.Moved = append(r.Moved, parityEventDiff{Event: name, Differences: moved})
		}
	}
	for _, h := range heads {
		name := fmt.Sprintf("%s (head %d)", headKeys[h.ID], h.ID)
		if !matched[h.ID] {
			r.UnmatchedHead = append(r.UnmatchedHead, name)
		}
		if !h.Marked {
			r.NoMark = append(r.NoMark, name)
		}
		r.RowsPerEvent[len(headRecipients(h))]++
		if h.PublishedAt.IsZero() {
			continue
		}
		if diffs := sendsAgainstRows(h); len(diffs) > 0 {
			r.SendsDiffer = append(r.SendsDiffer, parityEventDiff{Event: name, Differences: diffs})
		}
	}
	r.Failed = r.failed()
	return r
}

// publishedRows are the published rows of a marked event, each a difference: the catch-up pass
// writes them for an event no build of the head marked.
func publishedRows(h parityEvent) []parityDifference {
	var out []parityDifference
	if !h.Marked {
		return nil
	}
	for _, row := range h.Rows {
		if row.Reason == parityPublishedReason {
			out = append(out, parityDifference{Addressee: row.addressee(), Side: paritySidePublishedRow})
		}
	}
	return out
}

// sendsAgainstRows holds a published head event's sends, read as the base's are, to the rows its
// write wrote at the commit, on the head's data alone, the mention rule applied to its own taken
// attempts.
func sendsAgainstRows(h parityEvent) []parityDifference {
	sent, rows := baseRecipients(h), headRecipients(h)
	if len(h.Taken) > 0 {
		takeOut(sent, rows, h.Taken)
	}
	var out []parityDifference
	for _, a := range sortedUnion(sent, rows) {
		switch {
		case sent[a] && !rows[a]:
			out = append(out, parityDifference{Addressee: a, Side: paritySideSentNoRow})
		case rows[a] && !sent[a]:
			out = append(out, parityDifference{Addressee: a, Side: paritySideRowNotSent})
		}
	}
	return append(out, publishedRows(h)...)
}

func sortedUnion(a, b map[parityAddressee]bool) []parityAddressee {
	set := maps.Clone(a)
	maps.Copy(set, b)
	return slices.SortedFunc(maps.Keys(set), func(x, y parityAddressee) int { return strings.Compare(x.String(), y.String()) })
}

// parityWriteMethods are the methods of a write family's requests.
var parityWriteMethods = []string{"POST", "PUT", "PATCH", "DELETE"}

// parityLatencies are the p95 and p99 of each write family (a write method and route pattern)
// that either run's request lines hold, by family.
func parityLatencies(base, head latencyLog) []parityLatency {
	families := map[routeKey]bool{}
	for _, l := range []latencyLog{base, head} {
		for k := range l.routes {
			if slices.Contains(parityWriteMethods, k.method) {
				families[k] = true
			}
		}
	}
	percentiles := func(l latencyLog, k routeKey) *parityPercentiles {
		rl := l.routes[k]
		if rl == nil || len(rl.elapsed) == 0 {
			return nil
		}
		return &parityPercentiles{Count: len(rl.elapsed), P95: nearestRank(rl.elapsed, 95), P99: nearestRank(rl.elapsed, 99)}
	}
	out := []parityLatency{}
	for _, k := range slices.SortedFunc(maps.Keys(families), func(a, b routeKey) int { return strings.Compare(a.String(), b.String()) }) {
		row := parityLatency{Family: k.String(), Base: percentiles(base, k), Head: percentiles(head, k)}
		row.HeadOverLimit = row.Head != nil && (row.Head.P95 > parityWriteP95LimitMs || row.Head.P99 > parityWriteP99LimitMs)
		out = append(out, row)
	}
	return out
}

// write prints the report.
func (r *parityReport) write(w io.Writer) {
	p := func(format string, args ...any) { fmt.Fprintf(w, format+"\n", args...) }
	list := func(title string, events []string) {
		p("%s: %d", title, len(events))
		for _, e := range events {
			p("  %s", e)
		}
	}
	diffs := func(title string, events []parityEventDiff) {
		p("%s: %d", title, len(events))
		for _, e := range events {
			parts := make([]string, len(e.Differences))
			for i, d := range e.Differences {
				parts[i] = d.String()
			}
			p("  %s: %s", e.Event, strings.Join(parts, "; "))
		}
	}
	p("compared events: %d", r.Compared)
	for _, t := range slices.Sorted(maps.Keys(r.ByType)) {
		p("  %s: %d", t, r.ByType[t])
	}
	reasons := []string{}
	for _, reason := range slices.Sorted(maps.Keys(r.ByReason)) {
		reasons = append(reasons, fmt.Sprintf("%s %d", reason, r.ByReason[reason]))
	}
	p("by reason: %s", cmp.Or(strings.Join(reasons, ", "), "none"))
	p("taken out for a taken mention attempt: %d sessions, %d roles", r.SessionsTakenOut, r.RolesTakenOut)
	p("set aside: %d base events left unpublished, %d head events whose base event was also left unpublished", r.SetAsideBase, r.SetAsideHead)
	diffs("differing events", r.Differing)
	diffs("moved to commit time", r.Moved)
	list("unmatched base events", r.UnmatchedBase)
	list("unmatched head events", r.UnmatchedHead)
	diffs("head events whose sends and rows differ", r.SendsDiffer)
	list("head events left unpublished whose base event was published", r.HeadUnpublished)
	list("replayed head events with no mark", r.NoMark)
	p("head rows per event:")
	for _, n := range slices.Sorted(maps.Keys(r.RowsPerEvent)) {
		p("  %d rows: %d events", n, r.RowsPerEvent[n])
	}
	p("write families' server time in ms, held to p95 %d ms and p99 %d ms at the head:", parityWriteP95LimitMs, parityWriteP99LimitMs)
	cell := func(pc *parityPercentiles) string {
		if pc == nil {
			return "no request"
		}
		return fmt.Sprintf("p95 %d p99 %d (%d requests)", pc.P95, pc.P99, pc.Count)
	}
	for _, l := range r.Latency {
		verdict := "within"
		if l.HeadOverLimit {
			verdict = "OVER"
		}
		p("  %s: base %s; head %s; %s", l.Family, cell(l.Base), cell(l.Head), verdict)
	}
	if r.failed() {
		p("FAIL: %d differing, %d unmatched, %d whose sends and rows differ, %d left unpublished, %d with no mark",
			len(r.Differing), len(r.UnmatchedBase)+len(r.UnmatchedHead), len(r.SendsDiffer), len(r.HeadUnpublished), len(r.NoMark))
	} else {
		p("PASS")
	}
}

// --- reading the databases -------------------------------------------------------------------------

// parityEventsSQL reads the events above $1. An event's issue is its own or its document's, and
// the document it names is its own, its comment's anchor, its thread root's, or the payload's
// artifact_id.
const parityEventsSQL = `
select e.id, coalesce(e.issue_key, ''), coalesce(e.artifact_id::text, ''), coalesce(e.project_key, ''),
	coalesce(e.issue_key, a.issue_key, ''),
	coalesce(e.artifact_id::text, e.payload->'anchor'->>'artifact_id', root.anchor->>'artifact_id', root.artifact_id::text,
		e.payload->>'artifact_id', ''),
	e.seq, e.type, coalesce(e.payload->>'id', ''), coalesce(e.payload->>'reply_to', ''),
	e.created_at, e.published_at, e.published_destinations,
	coalesce(array(select jsonb_object_keys(e.refused_destinations) order by 1), '{}')
from public.events e
left join public.artifacts a on a.id = e.artifact_id
left join public.comments root on root.id::text = e.payload->>'reply_to'
where e.id > $1
order by e.id`

// parityTakenSQL reads, for the events above $1, each taken attempt of their own mention intents
// and the session it counts under ("" for none).
var parityTakenSQL = `
select di.event_id, coalesce(` + model.MentionSessionSQL("cd") + `, '')
from public.delivery_intents di
join public.comment_deliveries cd on cd.comment_id = di.post_id and cd.target = di.target and cd.attempt = di.attempt
where di.event_id > $1 and di.post_kind = 'comment' and di.reason = 'mention' and cd.state in ` + model.DeliveryTakenStatesSQL

// parityChangeTypes are the event types that make a change the move to commit time can follow.
var parityChangeTypes = []string{
	"issue.claimed", "issue.released", "issue.updated", "issue.closed",
	"ask.follower_added", "ask.follower_removed", "thread.follower_added", "thread.follower_removed", "subscription.removed",
	"artifact.created", "artifact.version", "artifact.human_edited", "comment.created",
}

const parityChangesSQL = `
select e.created_at, e.type, coalesce(e.issue_key, a.issue_key, ''), coalesce(e.actor->>'kind', ''), coalesce(e.actor->>'id', ''), e.payload
from public.events e
left join public.artifacts a on a.id = e.artifact_id
where e.id > $1 and e.type = any($2)`

// parityFailedMentionsSQL reads each mention intent of a comment above $1 that ended failed or
// refused, when it settled, and the session or target it was for.
var parityFailedMentionsSQL = `
select di.settled_at, di.post_id::text, coalesce(` + model.MentionSessionSQL("cd") + `, ''), di.target
from public.delivery_intents di
left join public.comment_deliveries cd on cd.comment_id = di.post_id and cd.target = di.target and cd.attempt = di.attempt
where di.event_id > $1 and di.post_kind = 'comment' and di.reason = 'mention' and di.state in ('failed', 'refused')
	and di.settled_at is not null`

// parityCreditsSQL reads the sessions each document of the issues $1 and each document $2 credits:
// its creator and each version's authors.
const parityCreditsSQL = `
select distinct coalesce(a.issue_key, ''), a.id::text, a.is_primary, c.actor->>'id'
from public.artifacts a
cross join lateral (
	select a.created_by
	union all
	select x.value from public.artifact_versions v
	cross join lateral jsonb_array_elements(case when jsonb_typeof(v.authors) = 'array' then v.authors else '[]'::jsonb end) x
	where v.artifact_id = a.id
) c(actor)
where a.kind = 'doc' and c.actor->>'kind' = 'session' and coalesce(c.actor->>'id', '') <> ''
	and (a.issue_key = any($1) or a.id::text = any($2))`

// readParityRun reads one run's database: the seed's map, its events above the step's seed id with
// their taken mention attempts, and, of a head, each event's rows and mark.
func readParityRun(ctx context.Context, conn *pgx.Conn, step parityStep, head bool) (parityRun, error) {
	run := parityRun{Step: step}
	var err error
	if run.Seed, err = readReplayIDs(ctx, conn); err != nil {
		return run, err
	}
	rows, err := conn.Query(ctx, parityEventsSQL, step.SeedMaxEventID)
	if err != nil {
		return run, fmt.Errorf("events: %w", err)
	}
	var ev parityEvent
	var published *time.Time
	if _, err := pgx.ForEachRow(rows, []any{&ev.ID, &ev.IssueKey, &ev.ArtifactID, &ev.ProjectKey, &ev.Issue, &ev.Document, &ev.Seq, &ev.Type,
		&ev.PayloadID, &ev.ReplyTo, &ev.CreatedAt, &published, &ev.Published, &ev.Refused}, func() error {
		ev.PublishedAt = time.Time{}
		if published != nil {
			ev.PublishedAt = *published
		}
		run.Events = append(run.Events, ev)
		ev = parityEvent{}
		return nil
	}); err != nil {
		return run, fmt.Errorf("events: %w", err)
	}
	at := make(map[int64]int, len(run.Events))
	for i, e := range run.Events {
		at[e.ID] = i
	}
	var id int64
	var session string
	if err := forEach(ctx, conn, "taken mention attempts", parityTakenSQL, []any{step.SeedMaxEventID}, []any{&id, &session}, func() {
		if i, ok := at[id]; ok {
			run.Events[i].Taken = append(run.Events[i].Taken, session)
		}
	}); err != nil {
		return run, err
	}
	if !head {
		return run, nil
	}
	var row parityRow
	if err := forEach(ctx, conn, "event_recipients", `select event_id, addressee_kind, addressee, reason, at_commit from public.event_recipients where event_id > $1`,
		[]any{step.SeedMaxEventID}, []any{&id, &row.Kind, &row.Addressee, &row.Reason, &row.AtCommit}, func() {
			if i, ok := at[id]; ok {
				run.Events[i].Rows = append(run.Events[i].Rows, row)
			}
		}); err != nil {
		return run, err
	}
	if err := forEach(ctx, conn, "event_recipients_written", `select event_id from public.event_recipients_written where event_id > $1`,
		[]any{step.SeedMaxEventID}, []any{&id}, func() {
			if i, ok := at[id]; ok {
				run.Events[i].Marked = true
			}
		}); err != nil {
		return run, err
	}
	return run, nil
}

// forEach runs query and calls fn after each row is scanned into dest.
func forEach(ctx context.Context, conn *pgx.Conn, what, query string, args, dest []any, fn func()) error {
	rows, err := conn.Query(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	if _, err := pgx.ForEachRow(rows, dest, func() error { fn(); return nil }); err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	return nil
}

// readParityChanges reads the changes the base committed above its seed's highest event id.
func readParityChanges(ctx context.Context, conn *pgx.Conn, seedMax int64) ([]parityChange, error) {
	var changes []parityChange
	var at time.Time
	var typ, issue, actorKind, actorID string
	var payload []byte
	if err := forEach(ctx, conn, "changes", parityChangesSQL, []any{seedMax, parityChangeTypes}, []any{&at, &typ, &issue, &actorKind, &actorID, &payload}, func() {
		if c, ok := parityChangeOf(at, typ, issue, actorKind, actorID, payload); ok {
			changes = append(changes, c)
		}
	}); err != nil {
		return nil, err
	}
	var settled time.Time
	var comment, session, target string
	if err := forEach(ctx, conn, "failed mention intents", parityFailedMentionsSQL, []any{seedMax}, []any{&settled, &comment, &session, &target}, func() {
		c := parityChange{At: settled, Kind: parityChangeMention, Comment: comment}
		if session != "" {
			c.Names = []parityAddressee{paritySessionOf(session)}
		} else if role, ok := strings.CutPrefix(target, "role:"); ok {
			c.Names = []parityAddressee{parityRoleOf(role)}
		}
		changes = append(changes, c)
	}); err != nil {
		return nil, err
	}
	return changes, nil
}

// parityChangeOf reads one event of parityChangeTypes as a change, ok false where it changes no
// addressee's standing: a claim with no session on either side, an issue update that left its
// route alone, a version or a comment by no session.
func parityChangeOf(at time.Time, typ, issue, actorKind, actorID string, payload []byte) (parityChange, bool) {
	var fields map[string]json.RawMessage
	if json.Unmarshal(payload, &fields) != nil {
		return parityChange{}, false
	}
	c := parityChange{At: at, Issue: issue}
	bySession := actorKind == parityKindSession && actorID != ""
	switch typ {
	case "issue.claimed", "issue.released":
		c.Kind = parityChangeClaim
		for _, side := range []string{"claim", "previous_claim"} {
			var claim struct {
				Actor struct {
					Kind string `json:"kind"`
					ID   string `json:"id"`
				} `json:"actor"`
			}
			if json.Unmarshal(fields[side], &claim) == nil && claim.Actor.Kind == parityKindSession && claim.Actor.ID != "" {
				c.Names = append(c.Names, paritySessionOf(claim.Actor.ID))
			}
		}
		return c, len(c.Names) > 0
	case "issue.updated", "issue.closed":
		var changed []string
		if json.Unmarshal(fields["changed"], &changed) != nil || !slices.Contains(changed, "route") {
			return c, false
		}
		c.Kind = parityChangeRoute
		route := rawText(fields["route"])
		if id, ok := strings.CutPrefix(route, "session:"); ok {
			c.Names = []parityAddressee{paritySessionOf(id)}
		} else if role, ok := strings.CutPrefix(route, "role:"); ok {
			c.Names = []parityAddressee{parityRoleOf(role)}
		}
		return c, true
	case "ask.follower_added", "thread.follower_added", "ask.follower_removed", "thread.follower_removed", "subscription.removed":
		c.Kind = parityChangeLeave
		if strings.HasSuffix(typ, "_added") {
			c.Kind = parityChangeFollow
		}
		session := rawText(fields["session_id"])
		c.Names = []parityAddressee{paritySessionOf(session)}
		return c, session != ""
	case "artifact.created", "artifact.version", "artifact.human_edited":
		c.Kind = parityChangeCredit
		c.Names = []parityAddressee{paritySessionOf(actorID)}
		return c, bySession
	case "comment.created":
		c.Kind = parityChangeComment
		c.Names = []parityAddressee{paritySessionOf(actorID)}
		c.Thread = cmp.Or(rawText(fields["reply_to"]), rawText(fields["id"]))
		return c, bySession && c.Thread != ""
	}
	return c, false
}

// rawText is a JSON string's text, or a number's digits; "" for anything else.
func rawText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var n json.Number
	if json.Unmarshal(raw, &n) == nil {
		return n.String()
	}
	return ""
}

// readParityCredits reads the sessions each issue's primary document credits and those each
// document credits, of the issues and documents the base's events are on.
func readParityCredits(ctx context.Context, conn *pgx.Conn, events []parityEvent) (primary, document map[string][]string, err error) {
	var issues, documents []string
	for _, ev := range events {
		if ev.Issue != "" && !slices.Contains(issues, ev.Issue) {
			issues = append(issues, ev.Issue)
		}
		if ev.Document != "" && !slices.Contains(documents, ev.Document) {
			documents = append(documents, ev.Document)
		}
	}
	primary, document = map[string][]string{}, map[string][]string{}
	var issue, doc, session string
	var isPrimary bool
	err = forEach(ctx, conn, "credits", parityCreditsSQL, []any{issues, documents}, []any{&issue, &doc, &isPrimary, &session}, func() {
		if isPrimary && issue != "" {
			primary[issue] = append(primary[issue], session)
		}
		document[doc] = append(document[doc], session)
	})
	return primary, document, err
}

// readParityLatency reduces a step's dispatch.log from its window's start to the log's end.
func readParityLatency(step parityStep) (latencyLog, error) {
	f, err := os.Open(filepath.Join(step.Dir, "dispatch.log"))
	if err != nil {
		return latencyLog{}, fmt.Errorf("step %s: %w", step.Dir, err)
	}
	defer f.Close()
	l, err := readLatencyLog(f, step.WindowStart, time.Time{})
	if err != nil {
		return l, fmt.Errorf("step %s: dispatch.log: %w", step.Dir, err)
	}
	return l, nil
}

// The figures measured again where the head exceeds a limit: each write family over the replay's
// steps, and the answers poll over polls-limits.sh's polls steps.
const (
	parityFigureWrites  = "writes"
	parityFigureAnswers = "answers"
)

// parityAnswersRoutes are the answers poll's routes, the answers figure's families.
var parityAnswersRoutes = []routeKey{{"GET", "/api/v1/agents/{session_id}/answers"}, {"GET", "/api/v2/agents/{session_id}/answers"}}

// parityRemeasureRow is one family of a figure measured again: the p95 and p99 of each run of each
// build, in run order, and whether the head passes: its lowest p95 and its lowest p99 are no
// higher than the base's highest.
type parityRemeasureRow struct {
	Family           string
	BaseP95, BaseP99 []int64
	HeadP95, HeadP99 []int64
	Pass             bool
}

// parityRemeasure judges a figure over the runs of each build, each family that every run holds.
func parityRemeasure(figure string, base, head []latencyLog) []parityRemeasureRow {
	in := func(k routeKey) bool {
		if figure == parityFigureAnswers {
			return slices.Contains(parityAnswersRoutes, k)
		}
		return slices.Contains(parityWriteMethods, k.method)
	}
	families := map[routeKey]bool{}
	for _, l := range append(slices.Clone(base), head...) {
		for k := range l.routes {
			if in(k) {
				families[k] = true
			}
		}
	}
	var out []parityRemeasureRow
	for _, k := range slices.SortedFunc(maps.Keys(families), func(a, b routeKey) int { return strings.Compare(a.String(), b.String()) }) {
		row := parityRemeasureRow{Family: k.String()}
		held := true
		read := func(logs []latencyLog, p95, p99 *[]int64) {
			for _, l := range logs {
				rl := l.routes[k]
				if rl == nil || len(rl.elapsed) == 0 {
					held = false
					continue
				}
				*p95 = append(*p95, nearestRank(rl.elapsed, 95))
				*p99 = append(*p99, nearestRank(rl.elapsed, 99))
			}
		}
		read(base, &row.BaseP95, &row.BaseP99)
		read(head, &row.HeadP95, &row.HeadP99)
		row.Pass = held && slices.Min(row.HeadP95) <= slices.Max(row.BaseP95) && slices.Min(row.HeadP99) <= slices.Max(row.BaseP99)
		out = append(out, row)
	}
	return out
}

// writeRemeasure prints a figure's verdict, and answers an error where it fails: a family fails,
// or the runs hold none.
func writeRemeasure(w io.Writer, figure string, rows []parityRemeasureRow) error {
	fmt.Fprintf(w, "figure %s measured again: the head passes a family where its lowest p95 and p99 are no higher than the base's highest\n", figure)
	var failed []string
	for _, r := range rows {
		verdict := "pass"
		if !r.Pass {
			verdict = "FAIL"
			failed = append(failed, r.Family)
		}
		fmt.Fprintf(w, "  %s: base p95 %v p99 %v; head p95 %v p99 %v; %s\n", r.Family, r.BaseP95, r.BaseP99, r.HeadP95, r.HeadP99, verdict)
	}
	switch {
	case len(rows) == 0:
		fmt.Fprintln(w, "FAIL: the runs hold no request of the figure")
		return fmt.Errorf("figure %s: the runs hold no request of it", figure)
	case len(failed) > 0:
		fmt.Fprintf(w, "FAIL: %s\n", strings.Join(failed, ", "))
		return fmt.Errorf("figure %s fails: %s", figure, strings.Join(failed, ", "))
	}
	fmt.Fprintln(w, "PASS")
	return nil
}

// readStepLatencies reads each step directory's request lines from its window's start.
func readStepLatencies(dirs []string) ([]latencyLog, error) {
	var out []latencyLog
	for _, dir := range dirs {
		var meta struct {
			WindowStart time.Time `json:"window_start"`
		}
		if err := readJSONFile(filepath.Join(dir, "meta.json"), &meta); err != nil {
			return nil, fmt.Errorf("step %s: %w", dir, err)
		}
		l, err := readParityLatency(parityStep{Dir: dir, WindowStart: meta.WindowStart})
		if err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, nil
}

// --- loadgen recipients-parity -----------------------------------------------------------------------

func runRecipientsParity(args []string) error {
	fs := flag.NewFlagSet("recipients-parity", flag.ContinueOnError)
	var ef endpointFlags
	ef.register(fs)
	baseDB := fs.String("base-db", "", "the database the base's replay step left (required)")
	headDB := fs.String("head-db", "", "the database the head's replay step left (required)")
	baseStep := fs.String("base-step", "", "the base's replay step directory: its meta.json, replay-ids.jsonl and dispatch.log (required)")
	headStep := fs.String("head-step", "", "the head's replay step directory (required)")
	out := fs.String("out", "", "write the report as JSON to this file too")
	remeasure := fs.String("remeasure", "", "judge a figure measured again, writes or answers, over -remeasure-base and -remeasure-head instead")
	remeasureBase := fs.String("remeasure-base", "", "the base's step directories of the figure measured again, comma-separated")
	remeasureHead := fs.String("remeasure-head", "", "the head's step directories of the figure measured again, comma-separated")
	if err := parseArgs(fs, args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if *remeasure != "" {
		if *remeasure != parityFigureWrites && *remeasure != parityFigureAnswers {
			return fmt.Errorf("-remeasure takes %s or %s, not %q", parityFigureWrites, parityFigureAnswers, *remeasure)
		}
		if *remeasureBase == "" || *remeasureHead == "" {
			return errors.New("-remeasure needs -remeasure-base and -remeasure-head")
		}
		base, err := readStepLatencies(strings.Split(*remeasureBase, ","))
		if err != nil {
			return err
		}
		head, err := readStepLatencies(strings.Split(*remeasureHead, ","))
		if err != nil {
			return err
		}
		return writeRemeasure(os.Stdout, *remeasure, parityRemeasure(*remeasure, base, head))
	}
	for _, f := range []struct{ name, value string }{{"-base-db", *baseDB}, {"-head-db", *headDB}, {"-base-step", *baseStep}, {"-head-step", *headStep}} {
		if f.value == "" {
			return fmt.Errorf("%s is required", f.name)
		}
	}
	ep, err := ef.resolve()
	if err != nil {
		return err
	}
	var in parityInput
	ctx := context.Background()
	for _, side := range []struct {
		db, dir string
		head    bool
	}{{*baseDB, *baseStep, false}, {*headDB, *headStep, true}} {
		step, err := readParityStep(side.dir)
		if err != nil {
			return err
		}
		u, err := withDatabase(ep.pg, side.db)
		if err != nil {
			return err
		}
		conn, err := pgx.Connect(ctx, u)
		if err != nil {
			return fmt.Errorf("database %s: %w", side.db, err)
		}
		run, err := readParityRun(ctx, conn, step, side.head)
		if err == nil && !side.head {
			if in.Changes, err = readParityChanges(ctx, conn, step.SeedMaxEventID); err == nil {
				in.PrimaryCredits, in.DocumentCredits, err = readParityCredits(ctx, conn, run.replayed())
			}
		}
		conn.Close(context.Background())
		if err != nil {
			return fmt.Errorf("database %s: %w", side.db, err)
		}
		if side.head {
			in.Head = run
		} else {
			in.Base = run
		}
	}
	report := compareParity(in)
	baseLog, err := readParityLatency(in.Base.Step)
	if err != nil {
		return err
	}
	headLog, err := readParityLatency(in.Head.Step)
	if err != nil {
		return err
	}
	report.Latency = parityLatencies(baseLog, headLog)
	report.write(os.Stdout)
	if *out != "" {
		b, err := json.MarshalIndent(report, "", "  ")
		if err == nil {
			err = os.WriteFile(*out, append(b, '\n'), 0o644)
		}
		if err != nil {
			return fmt.Errorf("-out %s: %w", *out, err)
		}
	}
	if report.failed() {
		return errors.New("a counted difference remains (above)")
	}
	return nil
}
