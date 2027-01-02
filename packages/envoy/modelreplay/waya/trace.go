// Package waya replays the traces of the way-A model, module wayA of tests/models/way-a/way_a.qnt and the modules that
// join two of its cases, against real code.
//
// The tests of this package give the steps of fan-out to real code on a cluster of three servers: to the loop of a
// slice, to its start after a recovery with the pass over old mail, and to the writer of copies. A gate holds each write
// until the model has its step, so the writes reach the stores in the model's order. After each such step the store
// must hold what the model holds: a copy or a gap with its message, the copy before it and its condition, a row with its
// copy, its message and its list, and the two numbers of the slice's place. The live tests of internal/catchup/calls
// carry out the steps of the read service.
//
// A trace with a step that no arm takes is refused before its first step. The tests named here cover such steps of
// fan-out; they are in internal/fanout/slice where no other package is named.
//   - mboxRestore: TestARecoveryDrawsBothValuesAndMakesLostCopiesAgain in recovery_live_test.go.
//   - logCut: TestALogThatLosesItsEndStopsTheRunningSliceAndEachNewOwner and
//     TestTheNextLookFindsEachNumberThatAnotherMessageTook in log_loss_live_test.go.
//   - logRestore is carried out only as the step recover of module wayARecovery.
//   - bucketLoss: TestALostBucketEndsARunningOwnerWithoutARowOrAGap in loss_live_test.go and
//     TestAFirstRowAfterALostBucketKeepsTheUnreadCopiesInTheChain in lost_bucket_live_test.go.
//   - take, dropTaken, loseIndex and rowLandsNoNumber are states inside a server that a test cannot bring about at a
//     step. Of the same kind are fill (TestFullStoreEndsTheCopyAndHoldsItsSession in hold_live_test.go of
//     internal/fanout/copywrite), damage (TestASessionGoesOnBehindANewestCopyThatNobodyCanRead in
//     damaged_copy_live_test.go) and leaderLag (TestARefusalOfALaggingLeaderIsRepeatedOnTheOwnNumber in
//     slice_live_test.go).
//   - resend: TestALateCopyIsRefusedAfterItsSecondWrite in unanswered_live_test.go of internal/fanout/copywrite.
//   - close, loseP, readList and barrier concern private projects. A slice is given who may see a message.
//   - writeKeys and storeRest belong to an owner that writes its keys in one batch, which fan-out does not do.
//   - reconnectAt and readIds are carried out only for a process that then takes the slice, and tick only as 72 hours in
//     which no slice runs: the servers and a running slice have clocks of their own.
//   - expire, expireCopy, loseStart, unreadable, readable, repair, room, catchUp and takeBackup, a rowBack to an
//     earlier row, and numberedGap and unheardCopy of module wayAStays are not carried out either, and this comment
//     names no test for them.
//
// The replay does not compare times, the body and the message id of a copy, what a slice keeps in memory, what it reads
// (followTail shows only in the place that comes after it), or the look at the log that a place records. A row or a
// place that changes no number of the model lands at once. The slice writes the two numbers of its place together and
// the model one after the other, so each step compares its own number, and a place below it may land first. Before a
// copy, a gap or a row lands, the slice has the time for its next looks at the log, and no place that it sends may pass
// what is not stored yet. The model of a recovery has no step for a row or a place, and its copies keep the identity
// under which the log stored the message, which the real ones do not say: there the test waits for the row and the
// place, and compares the log numbers of the copies.
//
// The design promises that a session owed a gap for its row and a gap for mail that ended is told of both before its
// next mail, and no order between the two. The model fixes one only because it writes one entry per step, so the replay
// takes the two gaps of one takeover in either order.
//
// A list entry holds the slice's place until the session's row names it, so a running slice names a list as soon as it
// reads it, also while an earlier message of the session is not copied yet. The model has no such row of a session that
// is not marked, so the replay takes a later list of the session there, and the model's search shows nothing of it.
// TestANewOwnerCopiesMailBelowTheListThatTheRowNames in early_list_live_test.go shows a takeover from such a row, and
// TestARefusedRowTakesTheLaterCopyAndKeepsItsOwnList in late_copy_live_test.go a refused one.
//
// An owner that sees another claim on its slice ends by its own rule and sends nothing more, so the last row of a former
// owner waits at the gate from before the takeover.
package waya

import (
	"errors"
	"fmt"
	"io"
	"math/big"
	"reflect"

	"github.com/sjawhar/envoy/modelreplay"
)

// TraceOf is one run of a model with the state S: the state it starts from and its steps in order.
type TraceOf[S any] struct {
	Name  string
	Start S
	Steps []StepOf[S]
}

// StepOf is one action of a model with the states before and after it.
type StepOf[S any] struct {
	Index         int
	Action        string
	Picks         modelreplay.Record
	Before, After S
}

// Trace is one run of module wayA.
type Trace = TraceOf[State]

// Step is one action of module wayA.
type Step = StepOf[State]

// State holds every variable of module wayA.
type State struct {
	Env      Env                `model:"env"`
	Log      Log                `model:"log"`
	Mailbox  Mailbox            `model:"mbox"`
	Bucket   Bucket             `model:"bkt"`
	Backup   Backup             `model:"backup"`
	Replicas map[string]Replica `model:"nodes"`
	Reader   Reader             `model:"rd"`
	InFlight Set[Write]         `model:"wire"`
	Sessions map[string]Session `model:"ses"`
	Private  Private            `model:"priv"`
	Ghost    Ghost              `model:"ghost"`
}

// Set is a set of the model, in the order in which the trace lists it.
type Set[T any] []T

func (Set[T]) isSet() {}

// Env is the model's clock, its counters and the steps that the profile still allows.
type Env struct {
	Profile    string         `model:"profile"`
	Budget     map[string]int `model:"budget"`
	Now        int            `model:"now"`
	Writes     int            `model:"wid"`
	Messages   int            `model:"uid"`
	Unreadable Set[int]       `model:"bad"`
	StoredAt   map[int]int    `model:"stored"`
}

// Entry is an entry of the log: a message, or a session's list of topics and rights.
type Entry struct {
	UID        int         `model:"uid"`
	Kind       string      `model:"kind"`
	Topic      string      `model:"topic"`
	Session    string      `model:"sess"`
	Topics     Set[string] `model:"topics"`
	Generation int         `model:"gen"`
	Sees       Set[string] `model:"sees"`
	FirstSeq   int         `model:"fw"`
	RestsOn    int         `model:"ro"`
	Rewritten  bool        `model:"fwr"`
}

// Log is the notification log under its present identity.
type Log struct {
	ID       int           `model:"id"`
	First    int           `model:"first"`
	Last     int           `model:"last"`
	Entries  map[int]Entry `model:"ents"`
	Restored int           `model:"high"`
}

// Copy is a stored copy of a message in the mailbox stream, or a gap entry when GapTo is above 0.
type Copy struct {
	Seq        int    `model:"at"`
	Session    string `model:"sess"`
	Generation int    `model:"gen"`
	LogID      int    `model:"logId"`
	LogSeq     int    `model:"seq"`
	UID        int    `model:"uid"`
	Previous   int    `model:"prev"`
	StoredAt   int    `model:"st"`
	GapLog     int    `model:"gapLog"`
	GapFrom    int    `model:"gapFrom"`
	GapTo      int    `model:"gapTo"`
	Topic      string `model:"topic"`
	Alone      bool   `model:"alone"`
}

// LostIndex names a session whose copies up to Through lie in a block whose index cannot be loaded.
type LostIndex struct {
	Session string
	Through int
}

// Mailbox is the mailbox stream under its present identity.
type Mailbox struct {
	ID        int            `model:"id"`
	First     int            `model:"first"`
	Last      int            `model:"last"`
	Copies    Set[Copy]      `model:"copies"`
	Damaged   Set[int]       `model:"damaged"`
	LostIndex Set[LostIndex] `model:"noIndex"`
	Full      bool           `model:"full"`
	Leader    int            `model:"lead"`
}

// Row is a session's row in fan-out's bucket.
type Row struct {
	Number  int `model:"num"`
	LogID   int `model:"mlog"`
	LogSeq  int `model:"mseq"`
	ListSeq int `model:"e"`
}

// PlaceRecord is the newest log entry that a copy at or below the mailbox place names.
type PlaceRecord struct {
	LogID    int `model:"logId"`
	LogSeq   int `model:"seq"`
	StoredAt int `model:"t"`
}

// Bucket is fan-out's bucket: its owner, its rows and the slice's places.
type Bucket struct {
	Revision     int            `model:"rev"`
	Owner        string         `model:"owner"`
	Rows         map[string]Row `model:"keys"`
	RowRevisions map[string]int `model:"krev"`
	MailboxPlace int            `model:"m"`
	PlaceLog     int            `model:"plog"`
	PlaceSeq     int            `model:"pseq"`
	NothingLeft  int            `model:"pw"`
	Sign         bool           `model:"sign"`
	PlaceRecord  PlaceRecord    `model:"hi"`
	ID           int            `model:"bid"`
	RowsLost     Set[string]    `model:"gone"`
	Began        LogPosition    `model:"began"`
}

// Backup is the backup of the mailbox stream and the bucket, taken together.
type Backup struct {
	Taken        bool           `model:"taken"`
	Mailbox      Mailbox        `model:"mbox"`
	Rows         map[string]Row `model:"keys"`
	MailboxPlace int            `model:"m"`
	PlaceLog     int            `model:"plog"`
	PlaceSeq     int            `model:"pseq"`
	NothingLeft  int            `model:"pw"`
	PlaceRecord  PlaceRecord    `model:"hi"`
}

// Item is one copy, or one gap entry, of a write.
type Item struct {
	LogID   int    `model:"logId"`
	LogSeq  int    `model:"seq"`
	UID     int    `model:"uid"`
	GapLog  int    `model:"gapLog"`
	GapFrom int    `model:"gapFrom"`
	GapTo   int    `model:"gapTo"`
	Topic   string `model:"topic"`
}

// Write is a write to the mailbox stream on its way there.
type Write struct {
	ID         int    `model:"wid"`
	Replica    string `model:"rep"`
	Connection int    `model:"conn"`
	Session    string `model:"sess"`
	Generation int    `model:"gen"`
	Items      []Item `model:"items"`
	Condition  int    `model:"cond"`
	Previous   int    `model:"prev"`
	SentAt     int    `model:"sentAt"`
	Stage      string `model:"stage"`
}

// Pending is a replica's write for one session that is not settled yet.
type Pending struct {
	State           string `model:"st"`
	WriteID         int    `model:"wid"`
	Items           []Item `model:"items"`
	Condition       int    `model:"cond"`
	Previous        int    `model:"prev"`
	Generation      int    `model:"gen"`
	ConnectionEnd   int    `model:"cend"`
	Named           int    `model:"named"`
	Since           int    `model:"since"`
	HighestWhenSent int    `model:"mfl"`
}

// Replica is one replica of fan-out and what it holds in memory.
type Replica struct {
	Role            string             `model:"role"`
	Paused          bool               `model:"paused"`
	Connection      int                `model:"conn"`
	End             int                `model:"end"`
	Late            int                `model:"late"`
	Up              bool               `model:"up"`
	HasReadIDs      bool               `model:"idRead"`
	OwnerRevision   int                `model:"rev"`
	KnownLog        int                `model:"knownLog"`
	KnownMailbox    int                `model:"knownMbox"`
	HasPrivateList  bool               `model:"lk"`
	Private         bool               `model:"lpriv"`
	PrivateReadAt   int                `model:"lat"`
	Next            map[string]int     `model:"sc"`
	Lists           map[string]Entry   `model:"lst"`
	Rows            map[string]Row     `model:"key"`
	RowRevisions    map[string]int     `model:"krev"`
	Pending         map[string]Pending `model:"pend"`
	Dirty           Set[string]        `model:"dirty"`
	MailboxSeen     int                `model:"mseen"`
	FollowerPlace   int                `model:"fpos"`
	FollowerUntil   int                `model:"funtil"`
	StoredRowNumber map[string]int     `model:"rowNum"`
	OwedGapTo       map[string]int     `model:"gto"`
	Uncompared      Set[string]        `model:"cmp"`
	OwedRowGap      Set[string]        `model:"owe"`
	TakeoverEntries map[string]int     `model:"readE"`
	TakeoverPlace   int                `model:"readPlace"`
	TakeoverBegan   LogPosition        `model:"readBegan"`
}

// Answer is a copy that the read service has judged for a session and not sent yet.
type Answer struct {
	Session    string `model:"sess"`
	UID        int    `model:"uid"`
	Connection int    `model:"conn"`
	Generation int    `model:"sgen"`
}

// Text is a message on its way to a session's connection.
type Text struct {
	Session    string `model:"sess"`
	UID        int    `model:"uid"`
	Generation int    `model:"sgen"`
	SentAt     int    `model:"sentAt"`
	Source     string `model:"src"`
	Stage      string `model:"stage"`
}

// Reader is the read service: its connection, what it holds in memory, and each session's record.
type Reader struct {
	On              bool           `model:"on"`
	Paused          bool           `model:"paused"`
	Connection      int            `model:"conn"`
	End             int            `model:"end"`
	Late            int            `model:"late"`
	Up              bool           `model:"up"`
	HasPrivateList  bool           `model:"lk"`
	Private         bool           `model:"lpriv"`
	PrivateReadAt   int            `model:"lat"`
	Answers         Set[Answer]    `model:"answers"`
	Texts           Set[Text]      `model:"texts"`
	OpenGap         map[string]int `model:"hbGap"`
	HeartbeatAnswer map[string]int `model:"hbAns"`
	BucketID        map[string]int `model:"bidRec"`
	OpenTimeGap     map[string]int `model:"tgap"`
}

// Session is what a session's token sees, and the mailbox number up to which its program has read.
type Session struct {
	Generation int         `model:"gen"`
	Sees       Set[string] `model:"sees"`
	ReadPlace  int         `model:"place"`
}

// Private says when the project closed, and whether it counts as private.
type Private struct {
	ClosedAt int  `model:"closedAt"`
	Counted  bool `model:"counted"`
}

// SessionMailbox names a session under one identity of the mailbox stream.
type SessionMailbox struct {
	Session string
	Mailbox int
}

// SessionMessage names a message for a session.
type SessionMessage struct {
	Session string
	UID     int
}

// Repeat is a second copy of a message for a session under one identity of the mailbox stream.
type Repeat struct {
	Session string
	Mailbox int
	UID     int
}

// ReplicaSession names a session at a replica.
type ReplicaSession struct {
	Replica string
	Session string
}

// LogGap is a gap told to a session: a number of the log, or a time, under one identity of the log.
type LogGap struct {
	Session string
	LogID   int
	At      int
}

// LogPosition is a number of the log under one identity.
type LogPosition struct {
	LogID int
	Seq   int
}

// SessionLog names a session under one identity of the log.
type SessionLog struct {
	Session string
	LogID   int
}

// NotedGap is a gap that the read service noted for a session: its last number, or -1 for a gap with a time.
type NotedGap struct {
	Session string
	Through int
}

// SessionCopy is a number of the mailbox stream for a session.
type SessionCopy struct {
	Session string
	Seq     int
}

// Ghost is what only the model's properties read: no program holds it.
type Ghost struct {
	Due              map[int]Set[string]      `model:"due"`
	Topic            map[int]string           `model:"topic"`
	FirstSeen        map[SessionMailbox][]int `model:"firstSeen"`
	Repeats          Set[Repeat]              `model:"repeats"`
	Leaks            Set[SessionMessage]      `model:"leaks"`
	LateStores       Set[SessionMessage]      `model:"lateStores"`
	Refused          map[ReplicaSession]int   `model:"refused"`
	Alerts           int                      `model:"alerts"`
	TakeoverAt       int                      `model:"takeoverAt"`
	Gaps             Set[LogGap]              `model:"gaps"`
	Cut              Set[int]                 `model:"cut"`
	LookFrom         int                      `model:"lookFrom"`
	CutLogs          Set[int]                 `model:"cutLogs"`
	SignLog          int                      `model:"signLog"`
	EndedUnread      Set[LogPosition]         `model:"unread"`
	Young            Set[SessionLog]          `model:"young"`
	NothingLeft      int                      `model:"pwt"`
	LostLists        Set[string]              `model:"lost"`
	Unanswered       Set[string]              `model:"unanswered"`
	Told             Set[LogGap]              `model:"told"`
	Asked            Set[string]              `model:"asked"`
	TimeTold         Set[LogGap]              `model:"timeTold"`
	Noted            Set[NotedGap]            `model:"noted"`
	PageMissed       Set[string]              `model:"pageMiss"`
	LostUnread       Set[LogPosition]         `model:"lostUnread"`
	RowsHeld         map[string]Set[Row]      `model:"rowsHeld"`
	RowFellBackAfter int                      `model:"rowBackAt"`
	LostUntold       Set[SessionCopy]         `model:"silent"`
	TakenRows        Set[ReplicaSession]      `model:"taken"`
	RunningGaps      Set[ReplicaSession]      `model:"runGaps"`
}

// Read decodes one trace that Quint wrote.
func Read(r io.Reader) (Trace, error) {
	raw, err := modelreplay.ReadITF(r)
	if err != nil {
		return Trace{}, err
	}
	return Decode(raw)
}

// Decode decodes a trace of module wayA.
func Decode(raw modelreplay.Trace) (Trace, error) { return DecodeAs[State](raw) }

// DecodeAs gives each variable of each state its Go type, and refuses a state whose variables or fields are not those of S.
func DecodeAs[S any](raw modelreplay.Trace) (TraceOf[S], error) {
	if len(raw.States) == 0 {
		return TraceOf[S]{}, errors.New("the trace has no states")
	}
	trace := TraceOf[S]{Name: raw.Name, Steps: make([]StepOf[S], 0, len(raw.States)-1)}
	before := &trace.Start
	for i, state := range raw.States {
		var after S
		if err := decode(state.Vars, reflect.ValueOf(&after).Elem()); err != nil {
			return TraceOf[S]{}, fmt.Errorf("state %d (%s): %w", state.Index, state.Action, err)
		}
		if i == 0 {
			trace.Start = after
			continue
		}
		trace.Steps = append(trace.Steps, StepOf[S]{
			Index: state.Index, Action: state.Action, Picks: state.NondetPicks, Before: *before, After: after,
		})
		before = &trace.Steps[i-1].After
	}
	return trace, nil
}

// Pick reads what the model chose for name in this step.
func Pick[T any](step Step, name string) (T, error) {
	var picked T
	variant, ok := step.Picks[name].(modelreplay.Variant)
	if !ok || variant.Tag != "Some" {
		return picked, fmt.Errorf("step %d (%s) picks no %s", step.Index, step.Action, name)
	}
	if err := decode(variant.Value, reflect.ValueOf(&picked).Elem()); err != nil {
		return picked, fmt.Errorf("step %d (%s), pick %s: %w", step.Index, step.Action, name, err)
	}
	return picked, nil
}

func decode(value modelreplay.Value, into reflect.Value) error {
	switch into.Kind() {
	case reflect.Int:
		number, ok := value.(*big.Int)
		if !ok {
			return mismatch(value, "an integer")
		}
		if !number.IsInt64() {
			return fmt.Errorf("integer %s is out of range", number)
		}
		into.SetInt(number.Int64())
		return nil
	case reflect.String:
		text, ok := value.(string)
		if !ok {
			return mismatch(value, "a string")
		}
		into.SetString(text)
		return nil
	case reflect.Bool:
		truth, ok := value.(bool)
		if !ok {
			return mismatch(value, "a truth value")
		}
		into.SetBool(truth)
		return nil
	case reflect.Slice:
		return decodeElements(value, into)
	case reflect.Map:
		return decodeMap(value, into)
	case reflect.Struct:
		if into.Type().Field(0).Tag == "" {
			return decodeTuple(value, into)
		}
		return decodeRecord(value, into)
	default:
		return fmt.Errorf("no decoding into %s", into.Type())
	}
}

func decodeElements(value modelreplay.Value, into reflect.Value) error {
	var elements []modelreplay.Value
	if _, isSet := into.Interface().(interface{ isSet() }); isSet {
		set, ok := value.(modelreplay.Set)
		if !ok {
			return mismatch(value, "a set")
		}
		elements = set
	} else {
		list, ok := value.(modelreplay.List)
		if !ok {
			return mismatch(value, "a list")
		}
		elements = list
	}
	into.Set(reflect.MakeSlice(into.Type(), len(elements), len(elements)))
	for i, element := range elements {
		if err := decode(element, into.Index(i)); err != nil {
			return fmt.Errorf("element %d: %w", i, err)
		}
	}
	return nil
}

func decodeMap(value modelreplay.Value, into reflect.Value) error {
	entries, ok := value.(modelreplay.Map)
	if !ok {
		return mismatch(value, "a map")
	}
	into.Set(reflect.MakeMapWithSize(into.Type(), len(entries)))
	for i, entry := range entries {
		key := reflect.New(into.Type().Key()).Elem()
		if err := decode(entry.Key, key); err != nil {
			return fmt.Errorf("key %d: %w", i, err)
		}
		if into.MapIndex(key).IsValid() {
			return fmt.Errorf("key %v is there twice", key)
		}
		item := reflect.New(into.Type().Elem()).Elem()
		if err := decode(entry.Value, item); err != nil {
			return fmt.Errorf("key %v: %w", key, err)
		}
		into.SetMapIndex(key, item)
	}
	return nil
}

func decodeTuple(value modelreplay.Value, into reflect.Value) error {
	tuple, ok := value.(modelreplay.Tuple)
	if !ok || len(tuple) != into.NumField() {
		return mismatch(value, fmt.Sprintf("a tuple of %d", into.NumField()))
	}
	for i, element := range tuple {
		if err := decode(element, into.Field(i)); err != nil {
			return fmt.Errorf("%s: %w", into.Type().Field(i).Name, err)
		}
	}
	return nil
}

func decodeRecord(value modelreplay.Value, into reflect.Value) error {
	record, ok := value.(modelreplay.Record)
	if !ok {
		return mismatch(value, "a record")
	}
	known := make(map[string]bool, into.NumField())
	for i := range into.NumField() {
		name := into.Type().Field(i).Tag.Get("model")
		known[name] = true
		field, ok := record[name]
		if !ok {
			return fmt.Errorf("%s is missing", name)
		}
		if err := decode(field, into.Field(i)); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	}
	for name := range record {
		if !known[name] {
			return fmt.Errorf("%s is unknown", name)
		}
	}
	return nil
}

func mismatch(value modelreplay.Value, want string) error {
	return fmt.Errorf("%T is not %s", value, want)
}
