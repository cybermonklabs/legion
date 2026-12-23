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
	"github.com/sjawhar/envoy/internal/dispatch/recipients"
)

// The limits a write family's server time is held to at the head (dispatch://INFRA-6722).
const (
	parityWriteP95LimitMs = 500
	parityWriteP99LimitMs = 2000
)

// parityStep is what one replay step's directory gives the comparison: the seed's highest event
// id (meta.json replay.replay_seed_max_event_id), above which the step's own events lie, the
// window's start, from which its request lines are read, the ids its actions produced
// (replay-ids.jsonl), and how its outbox wait ended (meta.json replay.outbox_wait.ended; "" where
// the step recorded no wait).
type parityStep struct {
	Dir            string
	SeedMaxEventID int64
	WindowStart    time.Time
	IDs            []replayIDRow
	OutboxWait     string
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
			SeedMaxEventID *int64            `json:"replay_seed_max_event_id"`
			OutboxWait     *replayOutboxWait `json:"outbox_wait"`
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
	step := parityStep{Dir: dir, SeedMaxEventID: *meta.Replay.SeedMaxEventID, WindowStart: meta.WindowStart, IDs: ids}
	if meta.Replay.OutboxWait != nil {
		step.OutboxWait = meta.Replay.OutboxWait.Ended
	}
	return step, nil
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

// parityEvent is one event a run's database holds, as the comparison reads it: its owner (the
// issue, the document or the project), the issue it is on (its own, or its document's), the
// document it names (its own, its comment's anchor, or the payload's artifact), the ask it is on
// (its payload's ask_id, or an ask event's own id), its seq, type and payload id, whether it
// notifies, its actor and the payload fields the route table's arms read (recipients.Payload), when
// it was created and published (zero while unpublished), the subjects its outbox published to and
// those NATS refused for good, and for a head event its mark and rows. Taken is the session of
// each taken attempt of its own mention intents in its run's database, "" for one that counts
// under no session (an unpinned role target).
type parityEvent struct {
	ID                               int64
	IssueKey, ArtifactID, ProjectKey string
	Issue, Document, Ask             string
	Seq                              int64
	Type, PayloadID                  string
	Notify                           bool
	ActorKind, ActorID               string
	Payload                          recipients.Payload
	CreatedAt, PublishedAt           time.Time
	Published, Refused               []string
	Marked                           bool
	Rows                             []parityRow
	Taken                            []string
}

// parityRules are the model's rules as the route table's arms read them (recipients.Rules), which
// the comparison hands recipients.Arms only to learn the arms an event admits.
var parityRules = recipients.Rules{
	MentionSession:      model.MentionSessionSQL,
	MentionAbandoned:    model.MentionAbandonedSQL,
	RoleRoutePattern:    model.RoleRoutePattern,
	SessionRoutePattern: model.SessionRoutePattern,
	PersonWordsTypes:    model.PersonWordsEventTypesSQL,
}

// routes are the numbers of the arms of the route table that the event's type, notify, actor,
// owner and payload admit (recipients.Arms): the arms its write applies at the commit, and the
// routes the outbox's lookup path applies at its publish.
func (ev parityEvent) routes() map[string]bool {
	event := recipients.Event{Type: ev.Type, Notify: ev.Notify, ActorKind: ev.ActorKind, ActorID: ev.ActorID, Payload: ev.Payload}
	if ev.IssueKey != "" {
		event.IssueKey = &ev.IssueKey
	}
	if ev.ArtifactID != "" {
		event.ArtifactID = &ev.ArtifactID
	}
	routes := map[string]bool{}
	for _, arm := range recipients.Arms(event, parityRules, func(any) string { return "$1" }) {
		routes[arm.Route] = true
	}
	return routes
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

// subjectAddressee reads a destination subject as the session or the role it reaches: its session,
// as the store's catch-up pass reads one (contracts.SessionOfSubject), or the first of its forms
// (contracts.TopicForms) that is contracts.RoleTopicPrefix, a project and one role, which
// contracts.CanonicalRole reads as the new form and which is no wildcard. An owner's subject
// (outbox.OwnerSubjects: the envelope's topic and the project form of an issue's subject), an
// intent: subject of the relay and a wildcard reach neither, so they are no addressee.
func subjectAddressee(subject string) (parityAddressee, bool) {
	if session, ok := contracts.SessionOfSubject(subject); ok {
		return paritySessionOf(session), true
	}
	for _, form := range contracts.TopicForms(subject) {
		role, ok := strings.CutPrefix(form, contracts.RoleTopicPrefix)
		if !ok {
			continue
		}
		if project, name, legacy := contracts.CanonicalRole(role); !legacy && name != "*" && name != ">" {
			return parityAddressee{Kind: parityKindRole, ID: project + "." + name}, true
		}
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
// root of the thread of a comment or of a thread's follow or leave, the ask of an ask's follow or
// leave or of a comment in the ask's thread, the document of a credit, the comment of a failed
// mention attempt, and the addressees it names. GainedOrLost, on a claim or a route, says the issue
// gained or lost its session claim or its route; a claim or a route that moved from one holder to
// another did neither.
type parityChange struct {
	At                                    time.Time
	Kind                                  string
	Issue, Thread, Comment, Ask, Document string
	Names                                 []parityAddressee
	GainedOrLost                          bool
}

func (c parityChange) String() string {
	where := "on " + c.Issue
	switch {
	case c.Kind == parityChangeComment && c.Ask != "":
		where = "in the thread of ask " + c.Ask + " on " + c.Issue
	case c.Kind == parityChangeComment:
		where = "in thread " + c.Thread + " of " + c.Issue
	case c.Kind == parityChangeMention:
		where = "of comment " + c.Comment + " failed"
	case c.Ask != "":
		where = "of ask " + c.Ask + " on " + c.Issue
	case c.Thread != "":
		where = "of thread " + c.Thread + " on " + c.Issue
	case c.Document != "":
		where = "of document " + c.Document
	}
	return fmt.Sprintf("%s %s at %s", c.Kind, where, c.At.UTC().Format(time.RFC3339Nano))
}

// parityInput is everything one comparison reads: both runs, and of the base's database its
// changes, each issue's primary document and the sessions each document credits.
type parityInput struct {
	Base, Head      parityRun
	Changes         []parityChange
	PrimaryDocument map[string]string
	DocumentCredits map[string][]string
}

// concerns says whether change c moves an addressee of an arm of the route table that event ev
// admits (routes): a claim of ev's issue moves the claimant's arm (2), and a route of its issue the
// route's (1); a follow or a leave of its ask, or a session's comment in the ask's thread, which
// follows the ask, the followers' (5); a follow or a leave of its thread, or a later comment in it,
// which ends a leave, the arms that read the thread's members or its leavers (3 and 4a to 4c, the
// thread as recipients.EventThread reads it); a credit of its issue's primary document the spec's
// credits' (3), and one of its document the arms that read that document's credits (4a, 4b and
// 4f). A failed mention attempt of ev's comment concerns ev too.
func (in parityInput) concerns(c parityChange, ev parityEvent, routes map[string]bool) bool {
	admits := func(arms ...string) bool {
		return slices.ContainsFunc(arms, func(arm string) bool { return routes[arm] })
	}
	switch c.Kind {
	case parityChangeMention:
		return c.Comment != "" && c.Comment == ev.PayloadID && strings.HasPrefix(ev.Type, "comment.")
	case parityChangeClaim:
		return admits("2") && c.Issue != "" && c.Issue == ev.Issue
	case parityChangeRoute:
		return admits("1") && c.Issue != "" && c.Issue == ev.Issue
	case parityChangeFollow, parityChangeLeave, parityChangeComment:
		if c.Ask != "" {
			return admits("5") && c.Ask == ev.Ask
		}
		return admits("3", "4a", "4b", "4c") && c.Thread != "" && c.Thread == recipients.EventThread(ev.Type, ev.Payload)
	case parityChangeCredit:
		return c.Document != "" && (admits("3") && c.Document == in.PrimaryDocument[ev.Issue] ||
			admits("4a", "4b", "4f") && c.Document == ev.Document)
	}
	return false
}

// apart says whether the difference at addressee a, between base event b and its head event h, is
// the move to commit time, and names the change: a change the base committed after b's creation
// and by its publish concerns b and names a; or a is a credit (by h's row, or by the base's
// database) that an arm b admits reads only while the issue's routing lets it, and b's issue gained
// or lost that routing in that time. Arm 3 reads the primary document's credits only on an issue
// with no route and no session claimant, and arms 4a and 4b leave out the credits of b's document
// while a session claims the issue, where the claimant hears b (recipients.TellsClaimant).
func (in parityInput) apart(b, h parityEvent, a parityAddressee) (string, bool) {
	within := func(at time.Time) bool { return at.After(b.CreatedAt) && !at.After(b.PublishedAt) }
	routes := b.routes()
	for _, c := range in.Changes {
		if within(c.At) && in.concerns(c, b, routes) && slices.Contains(c.Names, a) {
			return c.String(), true
		}
	}
	if a.Kind != parityKindSession {
		return "", false
	}
	headCredit := slices.ContainsFunc(h.Rows, func(r parityRow) bool {
		return r.AtCommit && r.Reason == model.RecipientReasonCredit && r.addressee() == a
	})
	credits := func(document string) bool {
		return document != "" && (headCredit || slices.Contains(in.DocumentCredits[document], a.ID))
	}
	spec := routes["3"] && credits(in.PrimaryDocument[b.Issue])
	claimed := (routes["4a"] || routes["4b"]) && recipients.TellsClaimant(b.Type, b.ActorKind, b.IssueKey != "") && credits(b.Document)
	for _, c := range in.Changes {
		if within(c.At) && c.GainedOrLost && c.Issue != "" && c.Issue == b.Issue && (spec || claimed && c.Kind == parityChangeClaim) {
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
	BaseOutboxWait   string            `json:"base_outbox_wait"`
	HeadOutboxWait   string            `json:"head_outbox_wait"`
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

// failed says whether the run fails: it compared no event, either step's outbox wait did not end
// quiet, or a counted difference remains: a differing event, an unmatched one, a head event whose
// sends and rows differ, one left unpublished whose base event was published, or one with no mark.
// A comparison of no event holds the head to nothing, and a wait that did not end quiet left out
// the events its outbox still owed. A difference listed apart, as the move to commit time, fails
// nothing.
func (r *parityReport) failed() bool {
	return r.Compared == 0 || r.BaseOutboxWait != replayOutboxQuiet || r.HeadOutboxWait != replayOutboxQuiet ||
		len(r.Differing)+len(r.UnmatchedBase)+len(r.UnmatchedHead)+len(r.SendsDiffer)+len(r.HeadUnpublished)+len(r.NoMark) > 0
}

// compareParity matches the replayed events of the two runs by key and compares each pair's
// recipients, then holds each replayed head event to its mark and, once published, its sends to
// its rows.
func compareParity(in parityInput) *parityReport {
	r := &parityReport{
		ByType: map[string]int{}, ByReason: map[string]int{}, RowsPerEvent: map[int]int{},
		BaseOutboxWait: in.Base.Step.OutboxWait, HeadOutboxWait: in.Head.Step.OutboxWait,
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
		if row.Reason == model.RecipientReasonPublished {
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
	baseWait, headWait := cmp.Or(r.BaseOutboxWait, "none"), cmp.Or(r.HeadOutboxWait, "none")
	p("outbox wait ended: base %s, head %s", baseWait, headWait)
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
		p("FAIL: %d compared, %d differing, %d unmatched, %d whose sends and rows differ, %d left unpublished, %d with no mark; outbox wait ended %s at the base and %s at the head",
			r.Compared, len(r.Differing), len(r.UnmatchedBase)+len(r.UnmatchedHead), len(r.SendsDiffer), len(r.HeadUnpublished), len(r.NoMark), baseWait, headWait)
	} else {
		p("PASS")
	}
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
				in.PrimaryDocument, in.DocumentCredits, err = readParityCredits(ctx, conn, run.replayed())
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
		return errors.New("the comparison fails (above)")
	}
	return nil
}
