// Package sessionmailruns plays the fault runs that both client libraries share for a session's own mail
// (packages/contracts/fixtures/envoy-native/session-mail-runs.json) on one library, and judges each run from
// outside: what the host is called with, what goes out, and what is left in the stores.
package sessionmailruns

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

type seconds float64

func (s seconds) d() time.Duration { return time.Duration(float64(s) * float64(time.Second)) }

// Tries says what a library does with the pages of the older tries of one read. It takes all of its reads alike.
type Tries int

const (
	// NewestTryAlone drops the page of an older try.
	NewestTryAlone Tries = iota
	// FirstPageEndsTheRead takes the first page of any try, and drops those of the others.
	FirstPageEndsTheRead
	// EachPageCounts takes each page by what it brings, and none takes back what another one has brought.
	EachPageCounts
)

// Form is what the list leaves to a library, and what the adapter says of its own.
type Form struct {
	Tries Tries
	// HearsLate takes the answer to a call also after its 5 seconds, until the next try goes.
	HearsLate bool
	// WaitsForThePage stays with its mailbox until a page names another one, also where a live copy has named it.
	WaitsForThePage bool
	// ReturnsByAPage goes back to a mailbox that it has left only once a page names it, also where a heartbeat or an answer has.
	ReturnsByAPage bool
	// DropsForASignIn drops a page that comes while a sign-in is owed for more than the names of replaced sessions, and reads
	// once more after it.
	DropsForASignIn bool
}

// Runs is the shared file. Form is the library's own, and stands in no file.
type Runs struct {
	Form  Form `json:"-"`
	World struct {
		AnswerAfter     seconds             `json:"answer_after"`
		ServeAfter      seconds             `json:"serve_after"`
		LiveAfter       seconds             `json:"live_after"`
		Late            seconds             `json:"late"`
		LiveLate        seconds             `json:"live_late"`
		TwiceAfter      seconds             `json:"twice_after"`
		SaveAfter       seconds             `json:"save_after"`
		SaveWaits       seconds             `json:"save_waits"`
		Unavailable     seconds             `json:"unavailable"`
		ReconnectAfter  seconds             `json:"reconnect_after"`
		RestartAfter    seconds             `json:"restart_after"`
		ListReadAfter   seconds             `json:"list_read_after"`
		LaterWait       seconds             `json:"later_wait"`
		HostTakes       seconds             `json:"host_takes"`
		FirstNumber     uint64              `json:"first_number"`
		FirstLog        uint64              `json:"first_log"`
		BeatFaultsUntil seconds             `json:"beat_faults_until"`
		PageLimit       int                 `json:"page_limit"`
		ListSize        int                 `json:"list_size"`
		Rights          map[string][]string `json:"rights"`
		NamesNoProject  []string            `json:"names_no_project"`
		Topics          map[string]Topic    `json:"topics"`
	} `json:"world"`
	Kinds    map[string]string `json:"kinds"`
	Scripts  []Script          `json:"scripts"`
	Faults   []Fault           `json:"faults"`
	QuietFor seconds           `json:"quiet_for"`
}

// Topic is a topic that a script names by a short word, and what the service says of it.
type Topic struct {
	Topic     string   `json:"topic"`
	Project   string   `json:"project"`
	Refused   string   `json:"refused"`
	Instead   string   `json:"instead"`
	Later     bool     `json:"later"`
	LeavesOut []string `json:"leaves_out"`
	Size      int      `json:"size"`
	Own       bool     `json:"own"`
}

// Script is what happens from outside, in order. New says that the session starts for the first time.
type Script struct {
	Name      string `json:"name"`
	New       bool   `json:"new"`
	PageLimit int    `json:"page_limit"`
	// PageLooksAt is how many copies a page looks at at most, the hidden ones among them. 0 is all.
	PageLooksAt int     `json:"page_looks_at"`
	KeptFor     seconds `json:"kept_for"`
	Steps       []Step  `json:"steps"`
}

// Step is one act from outside, At seconds after the script began.
type Step struct {
	At         seconds  `json:"at"`
	Do         string   `json:"do"`
	Kinds      []string `json:"kinds"`
	Projects   []string `json:"projects"`
	Topic      string   `json:"topic"`
	Topics     []string `json:"topics"`
	Count      int      `json:"count"`
	Every      seconds  `json:"every"`
	For        seconds  `json:"for"`
	Within     seconds  `json:"within"`
	HostTakes  seconds  `json:"host_takes"`
	Rights     string   `json:"rights"`
	Works      bool     `json:"works"`
	Store      string   `json:"store"`
	To         string   `json:"to"`
	Identity   string   `json:"identity"`
	Name       string   `json:"name"`
	Message    string   `json:"message"`
	Follow     []string `json:"follow"`
	Unfollow   []string `json:"unfollow"`
	Copies     int      `json:"copies"`
	Mark       bool     `json:"mark"`
	OldList    bool     `json:"old_list"`
	NoList     bool     `json:"no_list"`
	NotKnown   bool     `json:"not_known"`
	Bad        string   `json:"bad"`
	FollowedBy []string `json:"followed_before"`
	ListSeq    uint64   `json:"list_seq"`
	Others     bool     `json:"others"`
	Says       *Said    `json:"says"`
}

// Said is what a library has to answer when the host asks how the mail stands. OpenFor is how long the oldest call is
// open, and MovedAgo how long ago the answered place moved.
type Said struct {
	Number       uint64            `json:"number"`
	Answered     uint64            `json:"answered"`
	Reach        uint64            `json:"reach"`
	MovedAgo     seconds           `json:"moved_ago"`
	HandledAbove uint64            `json:"handled_above"`
	OpenFor      seconds           `json:"open_for"`
	CameLive     uint64            `json:"came_live"`
	CameByPage   uint64            `json:"came_by_page"`
	DroppedLive  uint64            `json:"dropped_live"`
	Reads        map[string]uint64 `json:"reads"`
}

// Fault is one thing that goes wrong at one call, one save or one live copy.
type Fault struct {
	Name string   `json:"name"`
	On   []string `json:"on"`
}

// At is a fault at a call of a script.
type At struct {
	Call  string
	Fault Fault
}

func (a At) String() string { return a.Call + ", " + a.Fault.Name }

// Run is one script with one fault, or as it stands.
type Run struct {
	Script Script
	Faults []At
	// asItStands is what happens in the script without the fault, where the runs were made from that.
	asItStands []string
}

func (r Run) String() string {
	if len(r.Faults) == 0 {
		return r.Script.Name + "/as it stands"
	}
	at := make([]string, len(r.Faults))
	for i, f := range r.Faults {
		at[i] = f.String()
	}
	return r.Script.Name + "/" + strings.Join(at, " + ")
}

const (
	callHeartbeat = "heartbeat"
	callGive      = "give"
	callSave      = "save"
	callWhole     = "whole"
	callLive      = "live"

	kindPlain       = "plain"
	kindSlow        = "slow"
	kindKnown       = "known"
	kindOffOnce     = "off_once"
	kindOffLate     = "off_late"
	kindNever       = "never"
	kindNeverLate   = "never_late"
	kindNeverReady  = "never_ready"
	kindNewer       = "newer"
	kindNewerLast   = "newer_by_the_largest_number"
	kindNewerPast   = "newer_past_the_largest_number"
	kindNewerHuge   = "newer_by_a_huge_number"
	kindNewerPart   = "newer_by_a_fraction"
	kindBroken      = "broken"
	kindWrongField  = "wrong_field"
	kindLaterField  = "later_field"
	kindUnknown     = "unknown_kind"
	kindTooLarge    = "too_large"
	kindOwnOrder    = "own_order"
	kindForeign     = "foreign_order"
	kindElsewhere   = "order_of_another_project"
	kindMisshapen   = "malformed_order"
	kindLaterOrder  = "order_of_a_later_kind"
	kindModeOther   = "mode_not_taken"
	kindModeNumber  = "mode_is_a_number"
	kindModeTaken   = "mode_taken"
	kindGap         = "gap"
	kindOtherOwner  = "other_mailbox"
	unknownCopyKind = "a_later_kind"
)

var (
	calls5     = []string{callHeartbeat, native.SessionCallVerbList, native.SessionCallVerbMail, native.SessionCallVerbReceipt, native.SessionCallVerbRefuse}
	faultCalls = map[string][]string{
		"request_lost": calls5, "request_late": calls5, "request_twice": calls5,
		"answer_lost": calls5, "answer_late": calls5, "answer_unreadable": calls5, "answer_unavailable": calls5,
		"answer_malformed": calls5, "answer_slow": calls5, "answer_unavailable_short": calls5, "mail_part_unreadable": {callHeartbeat},
		"page_says_more": {native.SessionCallVerbMail}, "page_says_more_of_another": {native.SessionCallVerbMail}, "page_without_own": {native.SessionCallVerbMail}, "page_below_reach": {native.SessionCallVerbMail}, "page_of_other_mailbox": {native.SessionCallVerbMail},
		"other_mailbox_unasked": {native.SessionCallVerbMail}, "other_mailbox_of_its_own": {native.SessionCallVerbMail, native.SessionCallVerbReceipt, native.SessionCallVerbRefuse},
		"host_stops": {callGive}, "host_ends": {callGive}, "two_answers": calls5, "two_answers_other_first": calls5,
		"connection_breaks": calls5, "crash_before_answer": calls5, "crash_after_answer": calls5,
		"live_lost": {callLive}, "live_late": {callLive}, "live_twice": {callLive},
		"save_waits": {callSave, callWhole}, "save_fails": {callSave}, "save_fails_long": {callSave},
		"crash_before_save": {callSave, callWhole, callGive}, "crash_after_save": {callSave, callWhole, callGive},
		"host_waits": {callGive}, "host_not_now": {callGive}, "host_never": {callGive}, "host_not_given": {callGive},
	}
	stepNames = []string{
		"start", "store", "live", "rights", "break", "moment", "restore", "crash", "stop", "end", "follow", "unfollow",
		"other_program", "host_has", "lose", "find", "lag", "copy_again", "mail_known_again", "later", "other_receipt", "taken_off", "wait_before", "away", "unknown", "mail_no_list", "changes_find_no_list", "list_says_ended", "removals_stay", "mail_waits", "heartbeat_waits", "mail_says_more", "mail_names_none", "answers_late", "servers_differ", "moved_in", "place_stays", "list_waits", "ask", "long_wait", "page_waits", "page_stays", "live_waits", "slow", "slow_saves", "note_gap", "host_forgets",
	}
)

// Read reads the shared file, and refuses a name in it that means nothing.
func Read(raw []byte) (Runs, error) {
	var runs Runs
	if err := json.Unmarshal(raw, &runs); err != nil {
		return runs, err
	}
	for _, f := range runs.Faults {
		if i := slices.IndexFunc(f.On, func(kind string) bool { return !slices.Contains(faultCalls[f.Name], kind) }); i >= 0 || len(f.On) == 0 {
			return runs, fmt.Errorf("the fault %q on %q is none that a run can bring about", f.Name, f.On)
		}
	}
	for _, s := range runs.Scripts {
		for _, step := range s.Steps {
			if err := runs.checkStep(step); err != nil {
				return runs, fmt.Errorf("script %q: %w", s.Name, err)
			}
		}
	}
	return runs, nil
}

func (r *Runs) checkStep(s Step) error {
	if !slices.Contains(stepNames, s.Do) {
		return fmt.Errorf("no step is called %q", s.Do)
	}
	if _, ok := r.World.Rights[s.Rights]; s.Rights != "" && !ok {
		return fmt.Errorf("no rights are called %q", s.Rights)
	}
	for _, kind := range s.Kinds {
		if _, ok := r.Kinds[kind]; !ok {
			return fmt.Errorf("no message is of the kind %q", kind)
		}
	}
	for _, topic := range slices.Concat(s.Topics, s.Follow, s.Unfollow, s.FollowedBy, []string{s.Topic}) {
		if _, ok := r.World.Topics[topic]; topic != "" && !ok {
			return fmt.Errorf("no topic is called %q", topic)
		}
	}
	return nil
}

func (r *Runs) how(topic string) Topic {
	for _, t := range r.World.Topics {
		if t.Topic == topic {
			return t
		}
	}
	return Topic{Topic: topic}
}

func (r *Runs) topics(words []string) []string {
	out := make([]string, len(words))
	for i, word := range words {
		out[i] = r.World.Topics[word].Topic
	}
	return out
}

func (r *Runs) shortTopic(topic string) string {
	for _, word := range slices.Sorted(maps.Keys(r.World.Topics)) {
		if r.World.Topics[word].Topic == topic {
			return word
		}
	}
	return topic
}

func kindOf(call string) string { return call[:strings.LastIndex(call, " ")] }

func (r *Runs) faultsAt(a *at) []Fault {
	var out []Fault
	for _, f := range r.Faults {
		if slices.Contains(f.On, kindOf(a.call)) && a.can(f.Name) {
			out = append(out, f)
		}
	}
	return out
}

// Single is each script once for each fault at each call, save, item of the host and live copy that it brings about, where the
// fault changes something. A heartbeat gets one until BeatFaultsUntil. Base plays a script without a fault.
func (r *Runs) Single(base func(Script) Outcome) []Run {
	var out []Run
	for _, s := range r.Scripts {
		plain := base(s)
		for _, call := range plain.calls {
			if kindOf(call.call) == callHeartbeat && call.at > r.World.BeatFaultsUntil.d() {
				continue
			}
			for _, f := range r.faultsAt(call) {
				out = append(out, Run{Script: s, Faults: []At{{call.call, f}}, asItStands: plain.Log})
			}
		}
	}
	return out
}
