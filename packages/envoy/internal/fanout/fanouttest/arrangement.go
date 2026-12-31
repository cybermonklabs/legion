package fanouttest

import (
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
)

// Arrangement is one load of the pace measurement: a window of the staged day, how often it is laid
// over itself, whether it keeps the day's pace, and what it is judged by.
type Arrangement struct {
	Name string        `json:"name"`
	From time.Duration `json:"from"`
	Span time.Duration `json:"span"`
	// Lead is the time before the window that is loaded with it, and not judged.
	Lead time.Duration `json:"lead"`
	// Sets is how many times each session and each message stands in the load, side by side.
	Sets int `json:"sets"`
	// Faults keeps the messages of the fault of 23 December (FaultEvent).
	Faults bool `json:"faults"`
	// Paced writes each message at its own time of the window, and not as fast as the log takes it.
	Paced bool `json:"paced"`
	// Alone keeps only the session with the most copies in the window, and its messages.
	Alone bool `json:"alone"`
	// ReadBar is the least messages a second a slice reads; 0 where it is not judged.
	ReadBar float64 `json:"read_bar"`
	// Bars says which of the measurement's other bars the arrangement is judged by.
	Bars Bars `json:"bars"`
	// NoConditions sends each Nats-Expected-Last-Subject-Sequence with an empty value, which the server
	// reads as no condition. With one, it refuses a message that comes before the one ahead of it on its
	// subject is stored, and a loader that waits for no answer sends such messages.
	NoConditions bool `json:"no_conditions"`
	// JudgeQuiet holds the copies to quiet sessions to CopyWithin too. A run sets it, and none here does.
	JudgeQuiet bool `json:"judge_quiet"`
	// Short says that Cut made the load, which then judges nothing.
	Short bool `json:"short,omitempty"`
}

// Cut is the first span of a's window and as much of the time before it, for a play that shows that a run
// starts and leaves a record that can be read.
func (a Arrangement) Cut(span time.Duration) Arrangement {
	a.Span, a.Lead, a.Short = min(a.Span, span), min(a.Lead, span), true
	return a
}

// Bars are the rules an arrangement is judged by beyond every copy stored once and in order.
type Bars string

// The bars of the arrangements.
const (
	// NoBars reports and judges nothing: the smoke, and one session alone.
	NoBars Bars = ""
	// CopyBars hold to CopyWithin each slice's copies that are not left out (QuietAfter).
	CopyBars Bars = "copies"
	// BurstBars hold each slice's reads to ReadWithin, and to CopyWithin those of its copies that are not
	// left out and go to sessions that get none of the fault's events.
	BurstBars Bars = "burst"
	// RateBars hold each slice to CopiesTimes its real copies a second: its last copy comes within
	// DayWithin of its first message.
	RateBars Bars = "rate"
)

const lead = 2 * time.Minute

// Smoke is the arrangement that shows only that every slice passes the day's first minute.
const Smoke = "smoke"

// Arrangements are the loads of the measurement. Their windows, sets and names, and SetName, are fixed
// before the first trial, so that no run chooses its slices.
var Arrangements = []Arrangement{
	{Name: Smoke, Span: time.Minute, Sets: 1, Faults: true},
	{Name: "busiest-15m", From: 3*time.Hour + 30*time.Minute, Span: 15 * time.Minute, Lead: lead, Sets: 10, Paced: true, ReadBar: SustainedMessagesASecond, Bars: CopyBars, NoConditions: true},
	{Name: "busiest-2m", From: 6*time.Hour + 12*time.Minute, Span: 2 * time.Minute, Lead: lead, Sets: 16, Paced: true, ReadBar: BusiestMessagesASecond, Bars: CopyBars, NoConditions: true},
	{Name: "burst", From: 23*time.Hour + 19*time.Minute + 15*time.Second, Span: 2 * time.Minute, Lead: lead, Sets: 10, Faults: true, Paced: true, Bars: BurstBars, NoConditions: true},
	{Name: "burst-2306", From: 23*time.Hour + 6*time.Minute, Span: 2 * time.Minute, Lead: lead, Sets: 10, Faults: true, Paced: true, Bars: BurstBars, NoConditions: true},
	{Name: "one-session", From: 23*time.Hour + 6*time.Minute, Span: 2 * time.Minute, Lead: lead, Sets: 1, Faults: true, Paced: true, Alone: true, NoConditions: true},
	{Name: "one-session-fast", From: 23*time.Hour + 6*time.Minute, Span: 2 * time.Minute, Sets: 1, Faults: true, Alone: true, NoConditions: true},
	{Name: "day", Span: 24 * time.Hour, Sets: 1, Faults: true, ReadBar: SustainedMessagesASecond, Bars: RateBars},
}

// ArrangementOf is the arrangement called name.
func ArrangementOf(name string) (Arrangement, error) {
	var names []string
	for _, a := range Arrangements {
		if a.Name == name {
			return a, nil
		}
		names = append(names, a.Name)
	}
	return Arrangement{}, fmt.Errorf("no arrangement is called %q: want one of %s", name, strings.Join(names, ", "))
}

// FaultEvent reports whether a message is of the kind that a fault sent in floods on 23 December: a
// check of a Dispatch issue that changed its state.
func FaultEvent(subject string) bool {
	return strings.HasPrefix(subject, "notifications.dispatch.") && strings.HasSuffix(subject, ".check.state_changed")
}

// SetName is the name of session in a set of a load of sets sets.
func SetName(session string, set, sets int) string {
	if sets == 1 {
		return session
	}
	return session + "-" + strconv.Itoa(set)
}

var issueKey = regexp.MustCompile(`^([A-Z][A-Z0-9]*)-([0-9]+)$`)

// setSubject is subject, or a session's topic, in one set of a load: the token that tells whose mail it
// is takes the set's number, so a set's topics match only its own messages. A Dispatch project takes it
// inside its key, since the listener makes each issue's topic in both of its forms from that key. A
// subagent's address takes it inside the name of its parent, whose mail it is.
func setSubject(subject string, set, sets int, session func(string) bool) (string, error) {
	if sets == 1 {
		return subject, nil
	}
	tokens := strings.Split(subject, ".")
	family := 0
	if tokens[0] == "notifications" {
		family = 1
	}
	if len(tokens) < family+2 {
		return "", fmt.Errorf("%s has no token that takes a set's number", subject)
	}
	at := family + 1
	switch tokens[family] {
	case "slack":
		at = family + 2
	case "dispatch":
		at = family + 2
		if at < len(tokens) {
			key := func(project string) string { return project + "S" + strconv.Itoa(set) }
			if m := issueKey.FindStringSubmatch(tokens[at]); m != nil {
				tokens[at] = key(m[1]) + "-" + m[2]
				return strings.Join(tokens, "."), nil
			}
			if at+1 < len(tokens) {
				if m := issueKey.FindStringSubmatch(tokens[at+1]); m != nil && m[1] == tokens[at] {
					tokens[at], tokens[at+1] = key(m[1]), key(m[1])+"-"+m[2]
					return strings.Join(tokens, "."), nil
				}
			}
			if tokens[at] != "*" && tokens[at] != ">" {
				tokens[at] = key(tokens[at])
				return strings.Join(tokens, "."), nil
			}
		}
	case "envoy":
		if i := slices.IndexFunc(tokens, session); i >= 0 {
			at = i
		} else {
			at = min(family+3, len(tokens)-1)
		}
	}
	if at >= len(tokens) || tokens[at] == "*" || tokens[at] == ">" {
		return "", fmt.Errorf("%s has no literal token that takes a set's number", subject)
	}
	if parent, ok := contracts.TaskSubagentOwner(tokens[at]); ok {
		encoded := base64.RawURLEncoding.EncodeToString([]byte(parent))
		child := strings.TrimPrefix(tokens[at], contracts.TaskSubagentPrefix+encoded)
		tokens[at] = contracts.TaskSubagentPrefix + base64.RawURLEncoding.EncodeToString([]byte(SetName(parent, set, sets))) + child
		return strings.Join(tokens, "."), nil
	}
	tokens[at] = SetName(tokens[at], set, sets)
	return strings.Join(tokens, "."), nil
}

// WindowRecord is one record of a window: a list, or a message with, for each session of its To,
// whether the session got no mail on the day in the QuietAfter before it. A message that the
// arrangement leaves out is no mail, and Omitted says where the session rested only for that.
type WindowRecord struct {
	ReplayRecord
	Rested, Omitted []bool
}

// Window is what an arrangement loads of a staged day.
type Window struct {
	Arrangement Arrangement
	// Start is where the load starts, the arrangement's lead before From.
	Start, From, To time.Time
	// Sessions are the day's sessions, which a message's To indexes.
	Sessions []string
	// Standing are the lists in force at Start, one for each session.
	Standing []ReplayList
	Records  []WindowRecord
	// Newest is each session's newest message before Start by its stored time in the day, in
	// nanoseconds since 1970; 0 where the day has none. As in DayCopies, direct mail after an own end does not count.
	Newest []int64
	// LeadMessages is how many of the messages come before From.
	LeadMessages, Messages, Lists int64
	EndedBefore                   EndedBefore
}

// EndedBefore is the direct mail that the day owes a session after its own end and a load owes nobody: the own
// end came before the load's first entry, and there is no list between the own end and the message. So where the
// message stands in the load's log, nothing has told the replica of the session. Messages counts one set, and
// Copies all of them.
type EndedBefore struct {
	Messages int64             `json:"messages"`
	Copies   int64             `json:"copies"`
	Mail     []EndedBeforeMail `json:"mail,omitempty"`
}

// EndedBeforeMail is one such message, by its number in the day's log and those of its sets in the load's.
type EndedBeforeMail struct {
	Message  uint64 `json:"message"`
	Session  string `json:"session"`
	LogFirst uint64 `json:"log_first"`
	LogLast  uint64 `json:"log_last"`
}

var errPastWindow = errors.New("past the window")

// ReadWindow reads the arrangement's window of the staged day. It takes a session out of a message's To only
// where EndedBefore says so.
func ReadWindow(replay io.Reader, a Arrangement) (*Window, error) {
	w := &Window{Arrangement: a}
	standing, ends, endedBefore := map[string]*ReplayList{}, ownEnds{}, map[uint64]string{}
	var newest, newestOfAll []int64
	header, _, err := ReadReplay(replay, func(r ReplayRecord) error {
		switch {
		case r.Header != nil:
			w.Sessions = r.Header.Sessions
			newest, newestOfAll = make([]int64, len(w.Sessions)), make([]int64, len(w.Sessions))
			w.From = r.Header.From.Add(a.From)
			w.Start = w.From.Add(-a.Lead)
			w.To = w.From.Add(a.Span)
			if w.To.After(r.Header.To) {
				return fmt.Errorf("the staged day ends at %s, before the window of %s does", r.Header.To, a.Name)
			}
		case r.List != nil:
			if !r.List.Time.Before(w.To) {
				return nil
			}
			ends.take(*r.List)
			if r.List.Time.Before(w.Start) {
				standing[r.List.Session] = r.List
				return nil
			}
			w.Records = append(w.Records, WindowRecord{ReplayRecord: r})
		default:
			if !r.Message.Time.Before(w.To) {
				return errPastWindow
			}
			if !a.Faults && FaultEvent(r.Message.Subject) {
				for _, session := range r.Message.To {
					newestOfAll[session] = r.Message.Time.UnixNano()
				}
				return nil
			}
			loaded := !r.Message.Time.Before(w.Start)
			if place, end := ends.addresseeIn(r.Message, w.Sessions); place >= 0 && end.Before(w.Start) {
				if loaded {
					endedBefore[r.Message.Seq] = w.Sessions[r.Message.To[place]]
				}
				r.Message.To = slices.Delete(r.Message.To, place, place+1)
			}
			if loaded && w.Newest == nil {
				w.Newest = slices.Clone(newest)
			}
			at := r.Message.Time.UnixNano()
			quietSince := func(newest int64) bool { return newest == 0 || at-newest > QuietAfter.Nanoseconds() }
			rested, omitted := make([]bool, len(r.Message.To)), make([]bool, len(r.Message.To))
			for i, session := range r.Message.To {
				rested[i] = quietSince(newest[session])
				omitted[i] = rested[i] && !quietSince(newestOfAll[session])
				newest[session], newestOfAll[session] = at, at
			}
			if loaded {
				w.Records = append(w.Records, WindowRecord{ReplayRecord: r, Rested: rested, Omitted: omitted})
			}
		}
		return nil
	})
	if err != nil && !errors.Is(err, errPastWindow) {
		return nil, err
	}
	for _, session := range header.Sessions {
		if list := standing[session]; list != nil && list.Kind == ListKind {
			w.Standing = append(w.Standing, *list)
		}
	}
	if a.Alone {
		w.keepBusiest()
	}
	for _, r := range w.Records {
		if r.Message == nil {
			w.Lists++
			continue
		}
		w.Messages++
		if r.Message.Time.Before(w.From) {
			w.LeadMessages++
		}
	}
	if w.Messages == w.LeadMessages {
		return nil, fmt.Errorf("the staged day has no message in the window of %s", a.Name)
	}
	w.each(func(r WindowRecord, at uint64) {
		if session, ok := endedBefore[r.Message.Seq]; ok {
			w.EndedBefore.Messages++
			w.EndedBefore.Copies += int64(a.Sets)
			w.EndedBefore.Mail = append(w.EndedBefore.Mail, EndedBeforeMail{Message: r.Message.Seq, Session: session, LogFirst: at, LogLast: at + uint64(a.Sets) - 1})
		}
	})
	return w, nil
}

func (w *Window) keepBusiest() {
	copies := make([]int, len(w.Sessions))
	for _, r := range w.Records {
		if r.Message != nil {
			for _, session := range r.Message.To {
				copies[session]++
			}
		}
	}
	busiest := int32(slices.Index(copies, slices.Max(copies)))
	name := w.Sessions[busiest]
	w.Standing = slices.DeleteFunc(w.Standing, func(l ReplayList) bool { return l.Session != name })
	kept := w.Records[:0]
	for _, r := range w.Records {
		if r.List != nil {
			if r.List.Session == name {
				kept = append(kept, r)
			}
			continue
		}
		if i := slices.Index(r.Message.To, busiest); i >= 0 {
			r.Message.To, r.Rested, r.Omitted = []int32{busiest}, []bool{r.Rested[i]}, []bool{r.Omitted[i]}
			kept = append(kept, r)
		}
	}
	w.Records = kept
}

// Numbers is how many numbers of the log the lists in force at the start take, and how many all that
// the window loads takes.
func (w *Window) Numbers() (standing, all uint64) {
	sets := uint64(w.Arrangement.Sets)
	standing = sets * uint64(len(w.Standing))
	return standing, standing + sets*uint64(len(w.Records))
}

// each calls do with each message of the load and the log number of its first set, which the other
// sets' follow.
func (w *Window) each(do func(r WindowRecord, at uint64)) {
	sets := uint64(w.Arrangement.Sets)
	at := sets*uint64(len(w.Standing)) + 1
	for _, r := range w.Records {
		if r.Message != nil {
			do(r, at)
		}
		at += sets
	}
}

// Bounds are the log numbers of the first and the last message that the window is judged by.
func (w *Window) Bounds() (first, last uint64) {
	messages := int64(0)
	w.each(func(_ WindowRecord, at uint64) {
		if messages == w.LeadMessages {
			first = at
		}
		messages++
		last = at + uint64(w.Arrangement.Sets) - 1
	})
	return first, last
}

// Known is when each session of the load got its newest copy, for a load that starts at start: as long
// before start as on the day.
func (w *Window) Known(start time.Time) map[string]int64 {
	known := map[string]int64{}
	for i, newest := range w.Newest {
		if newest == 0 {
			continue
		}
		at := start.UnixNano() - (w.Start.UnixNano() - newest)
		for set := range w.Arrangement.Sets {
			known[SetName(w.Sessions[i], set, w.Arrangement.Sets)] = at
		}
	}
	return known
}
