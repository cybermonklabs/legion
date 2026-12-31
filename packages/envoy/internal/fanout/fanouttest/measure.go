package fanouttest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// The pace a slice must keep (R12, spec-v105's "Values"): 290 messages a second over the day and its
// busiest 15 minutes, 700 over its busiest two minutes, and over the day ten times the copies a second
// the listener's sessions had.
const (
	SustainedMessagesASecond = 290
	BusiestMessagesASecond   = 700
	CopiesTimes              = 10
)

// The times a load that keeps the day's pace is judged by, each from when the log stored a message.
const (
	// CopyWithin and ReadWithin hold for all but LateShare of a slice's copies and reads.
	CopyWithin = 2 * time.Second
	ReadWithin = 2 * time.Second
	LateShare  = 0.01
	// LostAfter is how long after the window's last message a copy is taken as lost.
	LostAfter = 5 * time.Minute
	// DayWithin is how long after its first message of the whole day a slice may store its last copy: a
	// tenth of the day, which is CopiesTimes its real copies a second.
	DayWithin = 24 * time.Hour / CopiesTimes
	// SentWithin is how long after its time a message may be sent, and LoggedWithin how long after
	// the loader was ready to send it the log may store it, for all but LateShare of the window's messages.
	SentWithin   = time.Second
	LoggedWithin = time.Second
	// QuietAfter is how long without mail makes a session quiet. The copy of the message that ends such a
	// time on the day is left out of CopyWithin, since the program writes few of them at once.
	QuietAfter = 2 * time.Minute
)

// ClocksWithin is the most by which two of a run's machines' clocks can differ for that to count against the
// run. Above it their difference is taken off each time that two of them made.
const ClocksWithin = 100 * time.Millisecond

// MostBodyBytes is the most that the text of an ordinary copy may take, written as a JSON string and without
// the envelope's github_body. The copy of a longer one is the notice too_large.
//
// Judge measures it with none of fan-out's code, so that a fault there shows. It makes the loader's text again,
// which holds no github_body and is as long in each set, and only where the text would be over the limit if JSON
// wrote each of its bytes in the longest form. A message that the loader cannot make is in no log.
const MostBodyBytes = 1_000_000

const longestEscape = len(`\u0000`)

// noClocks is above each time of a run. Taken off one, it leaves nothing that is late.
const noClocks = 1000 * 24 * time.Hour

// Terms are what the rules ask of a run beside its times.
type Terms struct {
	// Apart is what the clocks of two of the run's machines can have differed by, and NoClocks says that the
	// record lacks it.
	Apart    time.Duration
	NoClocks bool
	// OneLeader says that one server led the log and the mailboxes from the first message to the replica's
	// end, so that one clock made the stored times of the messages and of their copies.
	OneLeader bool
	// ByHand is when a signal stopped the run, or zero.
	ByHand time.Time
	// LogRead says that the run's LogTimes hold each message that the log had stored when the replica ended.
	LogRead bool
}

// slack is what is added to a time, by whether one clock made both of its ends, before it is held to a limit.
func (t Terms) slack(oneClock bool) time.Duration {
	switch {
	case oneClock:
		return 0
	case t.NoClocks:
		return -noClocks
	case t.Apart > ClocksWithin:
		return -t.Apart
	}
	return t.Apart
}

// Lateness is how long each of some copies, messages or reads took, in seconds.
type Lateness struct {
	Sessions int   `json:"sessions"`
	Copies   int64 `json:"copies"`
	Late     int64 `json:"late"`
	// ByClock are those of the Late that are so only because two machines' clocks can have differed, and Excused
	// those that are not among the Late for the same reason.
	ByClock int64   `json:"by_clock,omitempty"`
	Excused int64   `json:"excused,omitempty"`
	Median  float64 `json:"median"`
	P99     float64 `json:"p99"`
	Most    float64 `json:"most"`
}

// Share is the share of the copies that were late.
func (l Lateness) Share() float64 {
	if l.Copies == 0 {
		return 0
	}
	return float64(l.Late) / float64(l.Copies)
}

// Reads are a slice's reads of the window's messages: how many a second from the first that it has to
// the last, how many it had, and how many seconds after the log stored each the slice had it.
type Reads struct {
	Messages  int64   `json:"messages"`
	Had       int64   `json:"had"`
	PerSecond float64 `json:"per_second"`
	Late      int64   `json:"late"`
	ByClock   int64   `json:"by_clock,omitempty"`
	Excused   int64   `json:"excused,omitempty"`
	P99       float64 `json:"p99"`
	Most      float64 `json:"most"`
}

// SliceJudged is one slice over the window.
type SliceJudged struct {
	Slice int   `json:"slice"`
	Reads Reads `json:"reads"`
	// PlaceSeconds is how long the slice's place took from the window's first message to its last.
	PlaceSeconds float64 `json:"place_seconds"`
	// Judged are the copies the slice is judged by, and LeftOut those that the day's record leaves out.
	// Whole are both. In a burst none of the three holds the copies to the sessions that get an event of
	// the fault, which are Flooded.
	Judged  Lateness `json:"judged"`
	LeftOut Lateness `json:"left_out"`
	Whole   Lateness `json:"whole"`
	Flooded Lateness `json:"flooded"`
	// Apart are the Judged by whether they stood behind a copy to a quiet session, by each of the
	// BehindReadings.
	Apart []Apart `json:"apart"`
	// Held are the copies that the program itself takes as ones to quiet sessions, by the time it sent
	// its newest copy to the session, and HeldJudged those of them that are Judged.
	Held       int64 `json:"held"`
	HeldJudged int64 `json:"held_judged"`
	// Omitted are the LeftOut whose session rested only because the load leaves out the fault's events.
	Omitted int64 `json:"omitted"`
	// Waiting are the judged copies that were not stored CopyWithin after their message when the run was
	// stopped.
	Waiting int64 `json:"waiting"`
	// UpToStop is what a run that a signal stopped is judged by.
	UpToStop *UpToStop `json:"up_to_stop,omitempty"`
	// BusiestMinute is the most copies that a whole or begun minute from the window's first copy stored.
	BusiestMinute int64 `json:"busiest_minute"`
	// CopiesPerSecond runs from when the slice has its first message to its last stored copy.
	CopiesPerSecond     float64 `json:"copies_per_second"`
	RealCopiesPerSecond float64 `json:"real_copies_per_second"`
}

// UpToStop are the judged copies, and the window's messages, of which the message was stored, or ready to be
// sent, more than CopyWithin and ReadWithin before a signal stopped the run. Late are those that came later
// than that, or not at all.
type UpToStop struct {
	Copies       int64 `json:"copies"`
	CopiesLate   int64 `json:"copies_late"`
	Messages     int64 `json:"messages"`
	MessagesLate int64 `json:"messages_late"`
}

// BehindReadings are the moments of a message by which its copy stood behind a quiet one: at that moment
// the program held or wrote a copy to the same session that it took as one to a quiet session, or a copy
// that itself stood behind such a one. Neither count decides a run, which is judged by all of them.
var BehindReadings = [2]string{WhenStored, WhenHad}

const (
	WhenStored = "when the log stored the message"
	WhenHad    = "when the slice had the message"
)

// Apart are a slice's judged copies that stood behind a quiet one, and the others with what the late ones
// of them waited for.
type Apart struct {
	Reading     string   `json:"reading"`
	BehindQuiet Lateness `json:"behind_quiet"`
	Others      Lateness `json:"others"`
	// Unknown are the Others of which the record cannot tell it, since a write before them in their session
	// got no answer that stored it.
	Unknown int64 `json:"unknown"`
	Waits   Waits `json:"waits"`
}

// Waits counts late copies by the longest part of their time: until the slice had the message, from then
// until the program sent the copy, which waits for the one before it in its session, and until it was stored.
type Waits struct {
	Read  int64 `json:"read"`
	Line  int64 `json:"line"`
	Write int64 `json:"write"`
}

// SessionJudged is one session's copies and how often it was marked behind.
type SessionJudged struct {
	Session string `json:"session"`
	Slice   int    `json:"slice"`
	Flooded bool   `json:"flooded"`
	Marked  int64  `json:"marked"`
	Lateness
}

// Copies are the copies the window owes against those that ENVOY_MAILBOXES holds.
type Copies struct {
	Owed       int64 `json:"owed"`
	Stored     int64 `json:"stored"`
	Missing    int64 `json:"missing"`
	TooLate    int64 `json:"too_late"`
	Doubled    int64 `json:"doubled"`
	OutOfOrder int64 `json:"out_of_order"`
	// Unowed are stored entries that the day does not owe their session: the message does not name the session
	// in its To, or the length of its text asks for the other kind (MostBodyBytes).
	Unowed   int64    `json:"unowed"`
	Examples []string `json:"examples"`
}

// QuietCopies are the window's copies to sessions that had rested on the day, whether the run judges them or
// not: how long each took from when the log stored its message to when the mailbox stored it, and how long
// the program waited for the answer to it. A copy that was sent and got no answer counts with the time until
// the program's end, and is one of the Unanswered.
type QuietCopies struct {
	Lateness
	Answer     Lateness `json:"answer"`
	Unanswered int64    `json:"unanswered,omitempty"`
}

// Judged is a run measured from its stores and its replica's record.
type Judged struct {
	Copies Copies `json:"copies"`
	// Slices count each time of a copy and of a read from when the log stored the message, and
	// SlicesFromSent, for a load that keeps the day's pace, from when the loader was ready to send it.
	Slices         []SliceJudged `json:"slices"`
	SlicesFromSent []SliceJudged `json:"slices_from_sent,omitempty"`
	// Lead are the copies of the messages before the window, which are not judged.
	Lead Copies `json:"lead"`
	// Messages are the window's messages in all sets. Sent is how long after its time each message was
	// sent, taken once for all sets, SentOwn the same without the time that the publish calls took, in
	// which the servers hold the loader up: how long after its time the loader was ready to send it. Logged is
	// how long after that the log stored each, so the time in which a server held the loader up is in it.
	Messages int64    `json:"messages"`
	Sent     Lateness `json:"sent"`
	SentOwn  Lateness `json:"sent_own"`
	Logged   Lateness `json:"logged"`
	// Writes are how long the answers to the copies' writes took, from the window's first message on, and
	// RowWrites the same of the rows' writes.
	Writes    Lateness `json:"writes"`
	RowWrites Lateness `json:"row_writes"`
	// FirstCopies is how many sessions got a write of a copy, and FirstRefused of how many the server refused
	// the first: the replica then did not know the newest copy in the session's mailbox.
	FirstCopies  int `json:"first_copies"`
	FirstRefused int `json:"first_refused"`
	// CopiesPerSecond runs from the first message that a slice has to the last stored copy.
	CopiesPerSecond float64     `json:"copies_per_second"`
	FloodedSessions int         `json:"flooded_sessions"`
	OtherSessions   int         `json:"other_sessions"`
	FloodedMarked   int         `json:"flooded_marked"`
	OthersMarked    int         `json:"others_marked"`
	Quiet           QuietCopies `json:"quiet"`
	// Named are the flooded sessions, and each other session with more than LateShare of its copies late.
	Named []SessionJudged `json:"named"`
	// EndedBefore is the mail that the window owes nobody, though the day does.
	EndedBefore EndedBefore `json:"ended_before"`
	// Lost says that copies are missing, doubled, out of order or owed to nobody, which no late loader excuses.
	Lost []string `json:"lost"`
	// Failures are the bars missed by the times from the log, and FailuresFromSent by those from the loader.
	Failures         []string `json:"failures"`
	FailuresFromSent []string `json:"failures_from_sent,omitempty"`
	// SentLate says that the loader was not on time by its own doing, and LoggedLate that the log stored
	// the messages late, each where it was so in a load that keeps the day's pace and is judged.
	SentLate   string `json:"sent_late,omitempty"`
	LoggedLate string `json:"logged_late,omitempty"`
}

// JudgedCopy is one stored copy as the judge took it, for the run's raw record.
type JudgedCopy struct {
	StoredCopy
	Slice int
	// SentAt is when the loader sent the message, and ReadyAt when it was ready to, without the time for which
	// the servers held up its publish calls, in nanoseconds since 1970, or 0.
	SentAt, ReadyAt int64
	// HadAt is when the slice had the message, WrittenAt when the program first sent the copy, and AnsweredAt
	// when it had the answer that the copy is stored, in nanoseconds since 1970, each 0 where the replica
	// recorded none.
	HadAt, WrittenAt, AnsweredAt int64
	// Lead is a copy of a message before the window, Quiet one to a session that had rested on the day, LeftOut
	// one of those that the run does not judge, Held one that the program took as a copy to a quiet session.
	Lead, Flooded, Quiet, LeftOut, Omitted, Held bool
	// BehindQuiet says by each of the BehindReadings whether the copy stood behind a quiet one.
	BehindQuiet, unknown [len(BehindReadings)]bool
}

func percentile(sorted []float64, share float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	return sorted[max(0, int(math.Ceil(share*float64(len(sorted))))-1)]
}

func (j *judge) quietCopies(all []JudgedCopy) QuietCopies {
	q := QuietCopies{Lateness: j.lateness(all, false, func(c JudgedCopy) bool { return c.Quiet })}
	ended := j.run.Started.Add(time.Duration(j.run.Seconds * float64(time.Second))).UnixNano()
	var took []float64
	for key, write := range j.writes {
		if key.seq < j.first || !j.owed[key.session].isRested(key.seq) {
			continue
		}
		answered := write[1]
		if answered == 0 {
			q.Unanswered++
			answered = max(ended, write[0])
		}
		took = append(took, time.Duration(answered-write[0]).Seconds())
	}
	q.Answer = latenessOf(took, CopyWithin, 0)
	return q
}

func (j *judge) lateness(copies []JudgedCopy, fromSent bool, take func(JudgedCopy) bool) Lateness {
	var took []float64
	sessions := map[string]bool{}
	for _, c := range copies {
		if c.Lead || !take(c) {
			continue
		}
		from := c.LogTime
		if fromSent {
			from = c.ReadyAt
		}
		took = append(took, time.Duration(c.StoredAt-from).Seconds())
		sessions[c.Session] = true
	}
	l := latenessOf(took, CopyWithin, j.copySlack(fromSent))
	l.Sessions = len(sessions)
	return l
}

// copySlack is the slack of the time to when a mailbox stored a copy: from when the log stored the message, or
// from when the loader was ready to send it.
func (j *judge) copySlack(fromSent bool) time.Duration {
	return j.terms.slack(j.terms.OneLeader && !fromSent)
}

// readSlack is the same of the time to when a slice had the message, whose machine is the loader's.
func (j *judge) readSlack(fromSent bool) time.Duration { return j.terms.slack(fromSent) }

// latenessOf counts a time as late where it is over within once slack is added to it. The other figures are of
// the times as they were read.
func latenessOf(took []float64, within, slack time.Duration) Lateness {
	slices.Sort(took)
	l := Lateness{Copies: int64(len(took)), Median: percentile(took, 0.5), P99: percentile(took, 1-LateShare), Most: percentile(took, 1)}
	for _, seconds := range took {
		read, counted := seconds > within.Seconds(), seconds-within.Seconds() > -slack.Seconds()
		if counted {
			l.Late++
		}
		if counted && !read {
			l.ByClock++
		}
		if read && !counted {
			l.Excused++
		}
	}
	return l
}

type owedCopies struct {
	seqs            []uint64
	rested, omitted map[uint64]bool
}

func (o *owedCopies) isRested(seq uint64) bool { return o != nil && o.rested[seq] }

// owedTo is each session's copies of the load by the log numbers of their messages, in order, with
// those that the day's record leaves out, and which sessions get an event of the fault in the window.
func owedTo(w *Window) (copies map[string]*owedCopies, flooded map[string]bool) {
	copies, flooded = map[string]*owedCopies{}, map[string]bool{}
	first, _ := w.Bounds()
	w.each(func(r WindowRecord, at uint64) {
		fault := at >= first && FaultEvent(r.Message.Subject)
		for i, to := range r.Message.To {
			for set := range w.Arrangement.Sets {
				session := SetName(w.Sessions[to], set, w.Arrangement.Sets)
				owed := copies[session]
				if owed == nil {
					owed = &owedCopies{rested: map[uint64]bool{}, omitted: map[uint64]bool{}}
					copies[session] = owed
				}
				seq := at + uint64(set)
				owed.seqs = append(owed.seqs, seq)
				if r.Rested[i] {
					owed.rested[seq] = true
				}
				if r.Omitted[i] {
					owed.omitted[seq] = true
				}
				if fault {
					flooded[session] = true
				}
			}
		}
	})
	return copies, flooded
}

func tooLarge(w *Window) map[uint64]bool {
	large := map[uint64]bool{}
	w.each(func(r WindowRecord, at uint64) {
		m := *r.Message
		if longestEscape*m.DataBytes+len(`""`) <= MostBodyBytes {
			return
		}
		msg, _, err := dayMessage(m, messageID(m.Seq, 0, w.Arrangement.Sets), 0, w.Arrangement.NoConditions, bytes.Repeat([]byte{'x'}, m.DataBytes))
		if err != nil {
			return
		}
		body, err := json.Marshal(string(msg.Data))
		if err != nil || len(body) <= MostBodyBytes {
			return
		}
		for set := range uint64(w.Arrangement.Sets) {
			large[at+set] = true
		}
	})
	return large
}

func (c *Copies) example(format string, args ...any) {
	if len(c.Examples) < 20 {
		c.Examples = append(c.Examples, fmt.Sprintf(format, args...))
	}
}

// judge is a run under judgement.
type judge struct {
	w           *Window
	l           *Loaded
	run         ReplicaRun
	first, last uint64
	terms       Terms
	owed        map[string]*owedCopies
	flooded     map[string]bool
	tooLarge    map[uint64]bool
	// stop is when a run that did not reach its end was stopped, in nanoseconds since 1970, or 0.
	stop int64
	// sent is when the loader sent each number of the log, and ready when it was ready to, in nanoseconds
	// since 1970.
	sent, ready map[uint64]int64
	// writes are the first sending of each copy and the answer that it is stored, in nanoseconds since 1970.
	writes map[copyKey][2]int64
	out    Judged
	by     []sliceCopies
	// recorded says that the replica left a record of what it read.
	recorded bool
}

type copyKey struct {
	session string
	seq     uint64
}

type sliceCopies struct {
	stored []JudgedCopy
	// owed are the window's copies, judged those of them that the slice is judged by, and due those of the
	// judged ones whose messages the log had stored when the run was stopped.
	owed, judged, due int64
	// waiting are the due copies that were not stored CopyWithin after their messages at the stop, by the
	// times from the log and from the loader.
	waiting, waitingFromSent int64
}

// Judge measures a run of the window that l loaded: each owed copy against the stored ones, of the kind that
// MostBodyBytes asks for, and the times against the arrangement's bars. A stored copy that nobody is owed is
// among the Lost of a run that was stopped too. known is when each session got its newest copy before the run.
// For a run that was stopped it takes a bar as missed only where nothing after the stop could have kept
// it, or, where the replica stopped itself for its memory, where the bar was missed by then. A copy that
// is not stored is then lost only where its time was over. A run that a signal stopped has missed a bar where
// the messages of UpToStop alone missed it.
func Judge(w *Window, l *Loaded, run ReplicaRun, stored []StoredCopy, known map[string]int64, terms Terms) (Judged, []JudgedCopy) {
	j := &judge{w: w, l: l, run: run, terms: terms, by: make([]sliceCopies, native.FanoutSlices), sent: map[uint64]int64{}, ready: map[uint64]int64{}, writes: map[copyKey][2]int64{}}
	j.first, j.last = w.Bounds()
	j.out.Messages = (w.Messages - w.LeadMessages) * int64(w.Arrangement.Sets)
	switch {
	case run.StoppedAt != 0:
		j.stop = run.Started.UnixNano() + run.StoppedAt
	case !terms.ByHand.IsZero():
		j.stop = terms.ByHand.UnixNano()
	case run.Stopped != "":
		j.stop = run.StoppedOutside.UnixNano()
	}
	j.owed, j.flooded = owedTo(w)
	j.tooLarge, j.out.EndedBefore = tooLarge(w), w.EndedBefore
	j.recorded = slices.ContainsFunc(run.Slices, func(s SliceRun) bool { return s.Read > 0 || len(s.Reads) > 0 })
	for i, first := range l.Seqs {
		for set := range uint64(w.Arrangement.Sets) {
			if i < len(l.Sent) {
				j.sent[first+set] = l.Began.UnixNano() + l.Sent[i]
			}
		}
	}
	from, isLogged := j.loggedAt(j.first)
	var took []float64
	first := map[string]CopyWrite{}
	for _, w := range run.Writes {
		if earliest, again := first[w.Session]; !again || w.At < earliest.At {
			first[w.Session] = w
		}
		at, key := run.Started.UnixNano()+w.At, copyKey{w.Session, w.LogSeq}
		times, again := j.writes[key]
		if !again {
			times[0] = at
		}
		if !w.Failed {
			times[1] = at + w.Took
		}
		j.writes[key] = times
		if isLogged && at >= from && !w.Failed {
			took = append(took, time.Duration(w.Took).Seconds())
		}
	}
	j.out.Writes = latenessOf(took, CopyWithin, 0)
	j.out.FirstCopies = len(first)
	for _, w := range first {
		if w.Refused {
			j.out.FirstRefused++
		}
	}
	took = nil
	for _, w := range run.RowWrites {
		if isLogged && run.Started.UnixNano()+w.At >= from && !w.Failed {
			took = append(took, time.Duration(w.Took).Seconds())
		}
	}
	j.out.RowWrites = latenessOf(took, CopyWithin, 0)
	j.judgePace()
	j.judgeSessions(stored, known)
	var all []JudgedCopy
	began, ended := int64(math.MaxInt64), int64(0)
	for _, s := range run.Slices {
		o, from, to := j.judgeSlice(s, false)
		j.out.Slices = append(j.out.Slices, o)
		j.out.Failures = append(j.out.Failures, j.misses(o, s, false)...)
		if to > 0 {
			began, ended = min(began, from), max(ended, to)
		}
		if w.Arrangement.Paced {
			o, _, _ = j.judgeSlice(s, true)
			j.out.SlicesFromSent = append(j.out.SlicesFromSent, o)
			j.out.FailuresFromSent = append(j.out.FailuresFromSent, j.misses(o, s, true)...)
		}
	}
	for _, by := range j.by {
		all = append(all, by.stored...)
	}
	j.out.Quiet = j.quietCopies(all)
	if ended > began {
		j.out.CopiesPerSecond = float64(j.out.Copies.Stored) / time.Duration(ended-began).Seconds()
	}
	return j.out, all
}

// loggedAt is when the log stored its number seq, where the replica recorded it.
func (j *judge) loggedAt(seq uint64) (int64, bool) {
	if j.run.TimesFrom == 0 || seq < j.run.TimesFrom || seq-j.run.TimesFrom >= uint64(len(j.run.LogTimes)) {
		return 0, false
	}
	return j.run.Started.UnixNano() + j.run.LogTimes[seq-j.run.TimesFrom], true
}

// loggedBy is when the log stored its number seq, or where the replica left no record of it, the end of a
// load that the log took whole, by when it had stored each.
func (j *judge) loggedBy(seq uint64) (int64, bool) {
	if at, ok := j.loggedAt(seq); ok {
		return at, true
	}
	return j.l.Ended.UnixNano(), j.l.Whole
}

// hadAt is when the slice had the log's number seq, where the replica recorded it.
func (j *judge) hadAt(slice int, seq uint64) int64 {
	for _, s := range j.run.Slices {
		if i := seq - j.run.TimesFrom; s.Slice == slice && j.run.TimesFrom != 0 && i < uint64(len(s.Reads)) {
			return j.run.Started.UnixNano() + s.Reads[i]
		}
	}
	return 0
}

// judgePace measures the loader against the day's pace, and the log against the loader. Of a run that
// was stopped only the messages due before the load ended count for the loader, and for the log those due
// LoggedWithin before that. One of these that was not stored by then is late, unless the clocks can have made
// it so.
func (j *judge) judgePace() {
	a := j.w.Arrangement
	if !a.Paced {
		return
	}
	stop := j.stop
	if stop != 0 {
		stop = min(stop, j.l.Ended.UnixNano())
	}
	var sentAfter, ownAfter, loggedAfter []float64
	index, before, own, held := 0, int64(0), int64(0), j.l.Held
	due, unstored, slack := int64(0), int64(0), j.terms.slack(false)
	j.w.each(func(r WindowRecord, at uint64) {
		i := index
		index++
		dueAt := j.l.Began.Add(r.Message.Time.Sub(j.w.Start)).UnixNano()
		var sent, blocked int64
		switch {
		case i < len(j.l.Sent):
			sent, blocked = j.l.Began.UnixNano()+j.l.Sent[i], j.l.Blocked[i]
		case stop != 0 && dueAt < stop:
			sent, blocked, held = stop, held, 0
		default:
			return
		}
		busy := sent - max(dueAt, before)
		own = min(sent, max(dueAt, own)+busy-min(busy, blocked))
		before = sent
		for set := range uint64(a.Sets) {
			j.ready[at+set] = own
		}
		if at < j.first {
			return
		}
		if stop == 0 || dueAt < stop {
			sentAfter = append(sentAfter, time.Duration(sent-dueAt).Seconds())
			ownAfter = append(ownAfter, time.Duration(own-dueAt).Seconds())
		}
		if stop != 0 && dueAt >= stop-LoggedWithin.Nanoseconds() {
			return
		}
		for set := range uint64(a.Sets) {
			due++
			logged, ok := j.loggedAt(at + set)
			switch {
			case stop != 0 && (ok && logged+slack.Nanoseconds() > stop || !ok && j.terms.LogRead && !j.terms.NoClocks):
				unstored++
			case ok:
				loggedAfter = append(loggedAfter, time.Duration(logged-own).Seconds())
			}
		}
	})
	j.out.Sent, j.out.SentOwn, j.out.Logged = latenessOf(sentAfter, SentWithin, 0), latenessOf(ownAfter, SentWithin, 0), latenessOf(loggedAfter, LoggedWithin, slack)
	j.out.Logged.Copies, j.out.Logged.Late = j.out.Logged.Copies+unstored, j.out.Logged.Late+unstored
	if a.Bars == NoBars {
		return
	}
	if j.out.SentOwn.Share() > LateShare {
		j.out.SentLate = fmt.Sprintf("the loader sent %d of the window's %d messages more than %s after their time by its own doing, above %.0f%%", j.out.SentOwn.Late, j.out.SentOwn.Copies, SentWithin, 100*LateShare)
	}
	of, which := j.out.Messages, "the window's %d messages"
	if stop != 0 {
		of, which = due, "the %d messages due "+LoggedWithin.String()+" before the stop"
	}
	if float64(j.out.Logged.Late) > LateShare*float64(of) {
		j.out.LoggedLate = fmt.Sprintf("the log stored %d of "+which+" more than %s after the loader was ready to send them, above %.0f%%", j.out.Logged.Late, of, LoggedWithin, 100*LateShare)
	}
}

// deadline is the last time at which the slice's copies count, or 0 where none is known.
func (j *judge) deadline(slice int) int64 {
	switch {
	case j.w.Arrangement.Bars == RateBars:
		for _, s := range j.run.Slices {
			if had := passOf(s, j.first).Had; s.Slice == slice && had >= 0 {
				return j.run.Started.UnixNano() + int64(had*float64(time.Second)) + (DayWithin - j.terms.slack(false)).Nanoseconds()
			}
		}
	case j.w.Arrangement.Paced:
		if last, ok := j.loggedBy(j.last); ok {
			_, byLog := j.loggedAt(j.last)
			return last + (LostAfter - j.terms.slack(byLog && j.terms.OneLeader)).Nanoseconds()
		}
	}
	return 0
}

func (j *judge) judgeSessions(stored []StoredCopy, known map[string]int64) {
	a := j.w.Arrangement
	want, flooded := j.owed, j.flooded
	bySession := map[string][]StoredCopy{}
	for _, c := range stored {
		bySession[c.Session] = append(bySession[c.Session], c)
	}
	marked := map[string]int64{}
	for _, s := range j.run.Slices {
		for session, times := range s.MarkedBehind {
			marked[session] = times
		}
	}
	lost := int64(0)
	for _, session := range sortedSessions(want, bySession) {
		slice := topology.FanoutSliceOf(session)
		by, deadline := &j.by[slice], j.deadline(slice)
		owed := want[session]
		if owed == nil {
			owed = &owedCopies{}
		}
		count := func(seq uint64) *Copies {
			if seq != 0 && seq < j.first {
				return &j.out.Lead
			}
			return &j.out.Copies
		}
		judged := func(seq uint64) bool {
			return seq >= j.first && (a.JudgeQuiet || !owed.rested[seq]) && (a.Bars != BurstBars || !flooded[session])
		}
		seen := map[uint64]bool{}
		newest, before := uint64(0), known[session]
		var copies []JudgedCopy
		for _, c := range bySession[session] {
			_, isOwed := slices.BinarySearch(owed.seqs, c.LogSeq)
			of, kind := count(c.LogSeq), native.SessionMailCopyKindMessage
			if j.tooLarge[c.LogSeq] {
				kind = native.SessionMailCopyKindTooLarge
			}
			switch {
			case c.Kind != kind || !isOwed:
				of.Unowed++
				of.example("%s of slice %d holds a %s of %d at %d, which the day does not owe it", session, slice, c.Kind, c.LogSeq, c.Seq)
				continue
			case seen[c.LogSeq]:
				of.Doubled++
				of.example("%s of slice %d holds a second copy of %d at %d", session, slice, c.LogSeq, c.Seq)
				continue
			case c.LogSeq < newest:
				of.OutOfOrder++
				of.example("%s of slice %d holds the copy of %d at %d, after that of %d", session, slice, c.LogSeq, c.Seq, newest)
			}
			if deadline != 0 && c.StoredAt > deadline {
				of.TooLate++
				of.example("%s of slice %d got the copy of %d at %d, %.1f s after the last time for one", session, slice, c.LogSeq, c.Seq, time.Duration(c.StoredAt-deadline).Seconds())
			}
			of.Stored++
			seen[c.LogSeq], newest = true, max(newest, c.LogSeq)
			judgedCopy := JudgedCopy{StoredCopy: c, Slice: slice, SentAt: j.sent[c.LogSeq], ReadyAt: j.ready[c.LogSeq], Lead: c.LogSeq < j.first, Flooded: flooded[session],
				Quiet: owed.rested[c.LogSeq], LeftOut: !a.JudgeQuiet && owed.rested[c.LogSeq], Omitted: !a.JudgeQuiet && owed.omitted[c.LogSeq], HadAt: j.hadAt(slice, c.LogSeq)}
			if write, ok := j.writes[copyKey{session, c.LogSeq}]; ok {
				judgedCopy.WrittenAt, judgedCopy.AnsweredAt = write[0], write[1]
				judgedCopy.Held = before == 0 || judgedCopy.WrittenAt-before > QuietAfter.Nanoseconds()
				before = judgedCopy.WrittenAt
			}
			for r, reading := range BehindReadings {
				at := c.LogTime
				if reading == WhenHad {
					at = judgedCopy.HadAt
				}
				next := judgedCopy.WrittenAt
				for i := len(copies) - 1; i >= 0 && !judgedCopy.BehindQuiet[r]; i-- {
					ahead := copies[i]
					if ahead.AnsweredAt == 0 {
						judgedCopy.unknown[r] = at < next
						break
					}
					if ahead.AnsweredAt <= at {
						break
					}
					judgedCopy.BehindQuiet[r] = ahead.HadAt <= at && (ahead.Held || ahead.BehindQuiet[r])
					next = ahead.WrittenAt
				}
			}
			copies = append(copies, judgedCopy)
		}
		inWindow := int64(0)
		for _, seq := range owed.seqs {
			of := count(seq)
			of.Owed++
			if seq >= j.first {
				inWindow++
			}
			if judged(seq) {
				by.judged++
			}
			logged, isLogged := j.loggedBy(seq)
			due := isLogged && (j.stop == 0 || logged <= j.stop)
			if judged(seq) && due {
				by.due++
			}
			if seen[seq] {
				continue
			}
			of.Missing++
			if seq >= j.first && (j.stop == 0 || deadline != 0 && j.stop > deadline) {
				lost++
			}
			of.example("%s of slice %d has no copy of %d", session, slice, seq)
			if judged(seq) && due && j.stop != 0 {
				if j.stop-logged > (CopyWithin - j.terms.slack(false)).Nanoseconds() {
					by.waiting++
				}
				if j.stop-j.ready[seq] > CopyWithin.Nanoseconds() {
					by.waitingFromSent++
				}
			}
		}
		by.owed += inWindow
		by.stored = append(by.stored, copies...)
		if inWindow == 0 {
			continue
		}
		if flooded[session] {
			j.out.FloodedSessions++
			if marked[session] > 0 {
				j.out.FloodedMarked++
			}
		} else {
			j.out.OtherSessions++
			if marked[session] > 0 {
				j.out.OthersMarked++
			}
		}
		of := SessionJudged{Session: session, Slice: slice, Flooded: flooded[session], Marked: marked[session],
			Lateness: j.lateness(copies, false, func(c JudgedCopy) bool { return c.Flooded || !c.LeftOut })}
		if of.Flooded || of.Marked > 0 || of.Share() > LateShare {
			j.out.Named = append(j.out.Named, of)
		}
	}
	for _, missed := range []struct {
		n    int64
		what string
	}{{lost, "were not stored"}, {j.out.Copies.TooLate, "were stored too late"}, {j.out.Copies.Doubled, "were stored twice"}, {j.out.Copies.OutOfOrder, "were stored out of order"}} {
		if missed.n > 0 {
			j.out.Lost = append(j.out.Lost, fmt.Sprintf("%d of %d copies %s", missed.n, j.out.Copies.Owed, missed.what))
		}
	}
	if held := j.out.Copies; held.Unowed > 0 {
		j.out.Lost = append(j.out.Lost, fmt.Sprintf("%d of %d stored copies are owed to nobody", held.Unowed, held.Stored+held.Doubled+held.Unowed))
	}
}

// judgeSlice measures the slice, and gives when it had its first message and stored its last copy, in
// nanoseconds since 1970.
func (j *judge) judgeSlice(s SliceRun, fromSent bool) (o SliceJudged, from, to int64) {
	a, by := j.w.Arrangement, j.by[s.Slice]
	o = SliceJudged{Slice: s.Slice, RealCopiesPerSecond: float64(by.owed) / a.Span.Seconds(), Waiting: by.waiting}
	if fromSent {
		o.Waiting = by.waitingFromSent
	}
	j.measureReads(&o, s, fromSent)
	outside := func(c JudgedCopy) bool { return a.Bars == BurstBars && c.Flooded }
	o.Judged = j.lateness(by.stored, fromSent, func(c JudgedCopy) bool { return !outside(c) && !c.LeftOut })
	o.LeftOut = j.lateness(by.stored, fromSent, func(c JudgedCopy) bool { return !outside(c) && c.LeftOut })
	o.Whole = j.lateness(by.stored, fromSent, func(c JudgedCopy) bool { return !outside(c) })
	o.Flooded = j.lateness(by.stored, fromSent, func(c JudgedCopy) bool { return c.Flooded })
	if !j.terms.ByHand.IsZero() {
		o.UpToStop.Copies, o.UpToStop.CopiesLate = o.Waiting, o.Waiting
		for _, c := range by.stored {
			from, slack := c.LogTime, j.terms.slack(false)
			if fromSent {
				from, slack = c.ReadyAt, 0
			}
			if c.Lead || c.LeftOut || outside(c) || j.stop-from <= (CopyWithin-slack).Nanoseconds() {
				continue
			}
			o.UpToStop.Copies++
			if c.StoredAt-from > (CopyWithin - j.copySlack(fromSent)).Nanoseconds() {
				o.UpToStop.CopiesLate++
			}
		}
	}
	timed := func(c JudgedCopy) bool { return !outside(c) && !c.LeftOut && c.HadAt != 0 && c.WrittenAt != 0 }
	for r, reading := range BehindReadings {
		apart := Apart{Reading: reading,
			BehindQuiet: j.lateness(by.stored, fromSent, func(c JudgedCopy) bool { return timed(c) && c.BehindQuiet[r] }),
			Others:      j.lateness(by.stored, fromSent, func(c JudgedCopy) bool { return timed(c) && !c.BehindQuiet[r] })}
		for _, c := range by.stored {
			from := c.LogTime
			if fromSent {
				from = c.ReadyAt
			}
			if c.Lead || !timed(c) || c.BehindQuiet[r] {
				continue
			}
			if c.unknown[r] {
				apart.Unknown++
			}
			if c.StoredAt-from <= (CopyWithin - j.copySlack(fromSent)).Nanoseconds() {
				continue
			}
			switch read, line, write := c.HadAt-from, c.WrittenAt-c.HadAt, c.StoredAt-c.WrittenAt; max(read, line, write) {
			case read:
				apart.Waits.Read++
			case line:
				apart.Waits.Line++
			default:
				apart.Waits.Write++
			}
		}
		o.Apart = append(o.Apart, apart)
	}
	var times []int64
	for _, c := range by.stored {
		if c.Lead {
			continue
		}
		times = append(times, c.StoredAt)
		if outside(c) {
			continue
		}
		if c.Omitted {
			o.Omitted++
		}
		if c.Held {
			o.Held++
			if !c.LeftOut {
				o.HeldJudged++
			}
		}
	}
	first, last := passOf(s, j.first), passOf(s, j.last)
	if first.Seconds >= 0 && last.Seconds >= 0 {
		o.PlaceSeconds = last.Seconds - first.Seconds
	}
	if first.Had < 0 || len(times) == 0 {
		return o, 0, 0
	}
	slices.Sort(times)
	minutes := map[int64]int64{}
	for _, at := range times {
		minutes[(at-times[0])/time.Minute.Nanoseconds()]++
	}
	for _, copies := range minutes {
		o.BusiestMinute = max(o.BusiestMinute, copies)
	}
	from = j.run.Started.Add(time.Duration(first.Had * float64(time.Second))).UnixNano()
	to = times[len(times)-1]
	o.CopiesPerSecond = float64(len(times)) / max(time.Duration(to-from).Seconds(), 1e-6)
	return o, from, to
}

func (j *judge) misses(o SliceJudged, s SliceRun, fromSent bool) []string {
	a, by := j.w.Arrangement, j.by[s.Slice]
	var failures []string
	miss := func(format string, args ...any) {
		failures = append(failures, fmt.Sprintf("slice %d ", o.Slice)+fmt.Sprintf(format, args...))
	}
	since := "stored"
	if fromSent {
		since = "ready to be sent"
	}
	itself, byHand := j.run.StoppedAt != 0, o.UpToStop != nil
	if j.stop == 0 || itself && o.Reads.Had > 1 || byHand && a.Bars == RateBars && o.Reads.Had > 0 {
		if o.Reads.PerSecond < a.ReadBar {
			miss("read %.1f messages a second, want at least %.0f", o.Reads.PerSecond, a.ReadBar)
		}
	}
	reads, copies := o.Reads.Messages, by.judged
	lateReads, lateCopies := o.Reads.Late, o.Judged.Late+o.Waiting
	switch {
	case byHand:
		reads, copies, lateReads, lateCopies = o.UpToStop.Messages, o.UpToStop.Copies, o.UpToStop.MessagesLate, o.UpToStop.CopiesLate
	case itself:
		reads, copies = 0, by.due
		for seq := j.first; seq <= j.last; seq++ {
			if logged, ok := j.loggedAt(seq); ok && logged <= j.stop {
				reads++
			}
		}
	}
	if a.Bars == BurstBars && float64(lateReads) > LateShare*float64(reads) {
		miss("had %d of %d messages more than %s after they were %s, or not at all, want at most %.0f%%", lateReads, reads, ReadWithin, since, 100*LateShare)
	}
	if (a.Bars == CopyBars || a.Bars == BurstBars) && float64(lateCopies) > LateShare*float64(copies) {
		miss("stored %d of %d judged copies more than %s after their messages were %s, want at most %.0f%%", lateCopies, copies, CopyWithin, since, 100*LateShare)
	}
	if j.stop == 0 && (!s.Done || s.Err != "") {
		miss("did not pass the log's end in %.0f s: %s", s.Seconds, s.Err)
	}
	return failures
}

// measureReads takes a message that the slice never had as a late read, and of a run that was stopped
// only one that was stored ReadWithin before the stop. Where the slice's reads were not timed, a signal's stop
// leaves how many messages it had read when it ended.
func (j *judge) measureReads(o *SliceJudged, s SliceRun, fromSent bool) {
	byHand, slack := !j.terms.ByHand.IsZero(), j.readSlack(fromSent)
	if byHand {
		o.UpToStop = &UpToStop{}
	}
	o.Reads.Messages = j.out.Messages
	first, last := passOf(s, j.first).Had, passOf(s, j.last).Had
	if first >= 0 && last >= 0 {
		o.Reads.Had = o.Reads.Messages
	}
	switch {
	case len(s.Reads) > 0 || byHand && j.recorded && j.w.Arrangement.Paced:
		var took []float64
		never := int64(0)
		o.Reads.Had = 0
		j.eachOfWindow(func(seq uint64) {
			i := seq - j.run.TimesFrom
			from, ok := j.loggedAt(seq)
			if fromSent {
				from = j.ready[seq]
			}
			had := i < uint64(len(s.Reads))
			waited := j.stop - from
			if had {
				o.Reads.Had++
				last = time.Duration(s.Reads[i]).Seconds()
				waited = j.run.Started.UnixNano() + s.Reads[i] - from
				took = append(took, time.Duration(waited).Seconds())
			} else if j.stop == 0 || ok && waited > (ReadWithin-slack).Nanoseconds() {
				never++
			}
			if byHand && ok && j.stop-from > (ReadWithin-slack).Nanoseconds() {
				o.UpToStop.Messages++
				if waited > (ReadWithin - slack).Nanoseconds() {
					o.UpToStop.MessagesLate++
				}
			}
		})
		l := latenessOf(took, ReadWithin, slack)
		o.Reads.Late, o.Reads.ByClock, o.Reads.Excused, o.Reads.P99, o.Reads.Most = l.Late+never, l.ByClock, l.Excused, l.P99, l.Most
	case byHand && first >= 0 && last < 0:
		j.eachOfWindow(func(seq uint64) {
			if seq < j.l.FirstSeq+uint64(s.Read) {
				o.Reads.Had++
			}
		})
		last = s.Seconds
	}
	if first >= 0 && last > first {
		o.Reads.PerSecond = float64(o.Reads.Had) / (last - first)
	}
}

func (j *judge) eachOfWindow(do func(seq uint64)) {
	j.w.each(func(_ WindowRecord, at uint64) {
		if at < j.first {
			return
		}
		for set := range uint64(j.w.Arrangement.Sets) {
			do(at + set)
		}
	})
}

func passOf(s SliceRun, seq uint64) MarkPass {
	for _, m := range s.Marks {
		if m.Seq == seq {
			return m
		}
	}
	return MarkPass{Seq: seq, Had: -1, Seconds: -1}
}

func sortedSessions(want map[string]*owedCopies, stored map[string][]StoredCopy) []string {
	var sessions []string
	for session := range want {
		sessions = append(sessions, session)
	}
	for session := range stored {
		if want[session] == nil {
			sessions = append(sessions, session)
		}
	}
	slices.Sort(sessions)
	return sessions
}

// MarkPass is when a slice had a message and when its place passed it, each in seconds from the start
// of the run and -1 where it never did, and the copies it had written for the log up to it.
type MarkPass struct {
	Seq     uint64  `json:"seq"`
	Had     float64 `json:"had"`
	Seconds float64 `json:"seconds"`
	Copies  int64   `json:"copies"`
}
