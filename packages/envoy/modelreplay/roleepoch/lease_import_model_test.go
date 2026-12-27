package roleepoch_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/modelreplay"
)

type importFrame struct {
	Message  int64  `json:"message"`
	Key      int64  `json:"key"`
	Lane     string `json:"lane"`
	Holder   int64  `json:"holder"`
	Names    int64  `json:"names"`
	Verified bool   `json:"verified"`
	Age      int64  `json:"age"`
	Present  bool   `json:"present"`
}

type importTurn struct {
	Kind string `json:"kind"`
	ID   int64  `json:"id"`
	Of   int64  `json:"of"`
	Seq  int64  `json:"seq"`
}

type importStamp struct {
	State string `json:"state"`
	Rev   int64  `json:"rev"`
}

type importCopy struct {
	Publication int64 `json:"publication"`
	Activation  int64 `json:"activation"`
	Generation  int64 `json:"generation"`
	Message     int64 `json:"message"`
	Anchor      int64 `json:"anchor"`
	Stored      int64 `json:"stored"`
	At          int64 `json:"at"`
	History     int64 `json:"history"`
	Seq         int64 `json:"seq"`
	After       int64 `json:"after"`
}

type importRecord struct {
	Message  int64  `json:"message"`
	Anchor   int64  `json:"anchor"`
	Seq      int64  `json:"seq"`
	Staged   int64  `json:"staged"`
	Debt     bool   `json:"debt"`
	Decision string `json:"decision"`
	Owed     bool   `json:"owed"`
}

type importGroup struct {
	Of     []int64 `json:"of"`
	Staged int64   `json:"staged"`
}

type importStore struct {
	Lease          string                 `json:"lease"`
	Pending        int64                  `json:"pending"`
	Recovery       int64                  `json:"recovery"`
	Completed      int64                  `json:"completed"`
	Complete       int64                  `json:"complete"`
	CompleteStream int64                  `json:"completeStream"`
	Decided        bool                   `json:"decided"`
	Records        map[int64]importRecord `json:"records"`
	Groups         map[int64]importGroup  `json:"groups"`
	Retired        []int64                `json:"retired"`
	Indexed        []int64                `json:"indexed"`
	Handled        int64                  `json:"handled"`
	Expired        int64                  `json:"expired"`
	Descriptor     []int64                `json:"descriptor"`
	PendingCopy    int64                  `json:"pendingCopy"`
	Claimed        []int64                `json:"claimed"`
	Watermark      int64                  `json:"watermark"`
}

type importNotice struct {
	Kind string  `json:"kind"`
	Of   []int64 `json:"of"`
	Seq  int64   `json:"seq"`
}

type importPlan struct {
	Publication int64 `json:"publication"`
	Target      int64 `json:"target"`
}

type importJob struct {
	Kind        string               `json:"kind"`
	ID          int64                `json:"id"`
	Prior       bool                 `json:"prior"`
	Expired     bool                 `json:"expired"`
	Fence       int64                `json:"fence"`
	Log         bool                 `json:"log"`
	Lanes       bool                 `json:"lanes"`
	Seen        []int64              `json:"seen"`
	Eligible    []int64              `json:"eligible"`
	PinTaken    int64                `json:"pinTaken"`
	PinRev      int64                `json:"pinRev"`
	Ready       []int64              `json:"ready"`
	MailRead    int64                `json:"mailRead"`
	Plans       map[int64]importPlan `json:"plans"`
	Planned     bool                 `json:"planned"`
	Predecessor int64                `json:"predecessor"`
}

type importMark struct {
	ID    int64 `json:"id"`
	Fence int64 `json:"fence"`
}

type importWriter struct {
	Read int64 `json:"read"`
	Turn int64 `json:"turn"`
}

type importEvent struct {
	Kind    string  `json:"kind"`
	Path    string  `json:"path"`
	Message int64   `json:"message"`
	Of      []int64 `json:"of"`
	Told    []int64 `json:"told"`
	Granted bool    `json:"granted"`
}

type importState struct {
	Frames      map[int64]importFrame  `json:"frames"`
	Ends        map[int64]int64        `json:"ends"`
	Notices     map[int64]importNotice `json:"notices"`
	Log         []importTurn           `json:"log"`
	Tail        int64                  `json:"tail"`
	History     int64                  `json:"history"`
	Vouched     bool                   `json:"vouched"`
	Full        bool                   `json:"full"`
	Live        bool                   `json:"live"`
	Stopped     []int64                `json:"stopped"`
	Stamp       importStamp            `json:"stamp"`
	Lossy       bool                   `json:"lossy"`
	Generation  int64                  `json:"generation"`
	PeerWork    bool                   `json:"peerWork"`
	LeaseStream int64                  `json:"leaseStream"`
	MailStream  int64                  `json:"mailStream"`
	Bucket      importStore            `json:"bucket"`
	Snapshot    importStore            `json:"snapshot"`
	Held        bool                   `json:"held"`
	Copies      map[int64]importCopy   `json:"copies"`
	Mail        int64                  `json:"mail"`
	TakenIDs    []int64                `json:"takenIds"`
	Passed      []int64                `json:"passed"`
	Deletes     []int64                `json:"deletes"`
	Job         importJob              `json:"job"`
	Other       importJob              `json:"other"`
	Next        int64                  `json:"next"`
	Mark        importMark             `json:"mark"`
	Writer      importWriter           `json:"writer"`
	Losses      int64                  `json:"losses"`
	Events      []importEvent          `json:"events"`
	Granted     bool                   `json:"granted"`
	Forfeited   []int64                `json:"forfeited"`
	Carries     map[int64][]int64      `json:"carries"`
}

type importTraceState struct {
	decodedState
	Imports importState
}

func decodeImportTrace(t testing.TB, trace modelreplay.Trace) []importTraceState {
	t.Helper()
	states := make([]importTraceState, len(trace.States))
	for k, state := range trace.States {
		vars := map[string]any{}
		for name, value := range state.Vars {
			p, err := plain(value)
			if err != nil {
				t.Fatal(err)
			}
			vars[name] = p
		}
		value, found := vars["imports"]
		if !found {
			t.Fatalf("%s state %d has no import state", trace.Name, k)
		}
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		decoder := json.NewDecoder(bytes.NewReader(data))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&states[k].Imports); err != nil {
			t.Fatal(err)
		}
		delete(vars, "imports")
		data, err = json.Marshal(vars)
		if err != nil {
			t.Fatal(err)
		}
		decoder = json.NewDecoder(bytes.NewReader(data))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&states[k].modelState); err != nil {
			t.Fatal(err)
		}
		states[k].index = state.Index
	}
	return states
}

func (s importState) withdrawn(seq int64) bool {
	for _, f := range s.Frames {
		if f.Present && f.Lane == "withdrawal" && f.Verified && f.Names == seq {
			return true
		}
	}
	return false
}

func (s importState) original(seq int64) bool {
	_, ended := s.Ends[seq]
	return s.Frames[seq].Present && s.Frames[seq].Lane != "withdrawal" && !ended && !s.withdrawn(seq)
}

func (s importState) commits(activation int64) bool {
	return activation > 0 && s.Bucket.Lease == "active" && s.Bucket.Pending == activation
}

func (s importState) marked(activation int64) bool {
	return slices.ContainsFunc(s.Log, func(turn importTurn) bool { return turn.Kind == "commit" && turn.ID == activation })
}

func (s importState) effective(id int64) bool {
	r, held := s.Bucket.Records[id]
	return held && (r.Decision != "" || !r.Debt && (r.Staged == 0 || s.commits(r.Staged)))
}

func (s importState) namedCopy(publication int64) (importCopy, bool) {
	record, held := s.Bucket.Records[publication]
	if !held {
		return importCopy{}, false
	}
	for _, copy := range s.Copies {
		if copy.Publication == publication && copy.Seq == record.Seq {
			return copy, true
		}
	}
	return importCopy{}, false
}

func (s importState) unsettled(copy importCopy) bool {
	return s.Bucket.PendingCopy == copy.Seq || copy.Seq > s.Bucket.Handled && copy.Seq > s.Bucket.Expired && !slices.Contains(s.Bucket.Descriptor, copy.Seq)
}

func (s importState) explained(id int64) bool {
	copy, found := s.namedCopy(id)
	if !found || copy.After <= s.Bucket.Watermark {
		return true
	}
	for _, c := range s.Copies {
		if c.Seq == copy.After {
			return true
		}
	}
	return false
}

func (s importState) publications(message int64) []int64 {
	ids := map[int64]bool{}
	for id, r := range s.Bucket.Records {
		ids[id] = ids[id] || r.Message == message
	}
	for _, c := range s.Copies {
		ids[c.Publication] = ids[c.Publication] || c.Message == message
	}
	maps.DeleteFunc(ids, func(_ int64, held bool) bool { return !held })
	return slices.Sorted(maps.Keys(ids))
}

func (s importState) happened(message int64, kinds ...string) bool {
	return slices.ContainsFunc(s.Events, func(e importEvent) bool { return e.Message == message && slices.Contains(kinds, e.Kind) })
}

func (s importState) canHaveLost() bool {
	return s.Lossy
}

func (s importState) answeredFor(message int64) bool {
	for _, id := range s.publications(message) {
		copy, stored := s.namedCopy(id)
		retained := false
		for _, c := range s.Copies {
			retained = retained || c.Publication == id && (s.canHaveLost() || c.Anchor == 0)
		}
		r, recorded := s.Bucket.Records[id]
		switch {
		case s.Job.Kind == "recovery" && retained,
			recorded && (r.Debt || r.Owed),
			recorded && stored && s.unsettled(copy) && s.Bucket.Lease == "active" && s.effective(id) && r.Decision == "" && s.explained(id):
			return true
		}
	}
	return false
}

func (s importState) reaches(seq int64) bool {
	f := s.Frames[seq]
	if slices.ContainsFunc(s.Events, func(e importEvent) bool {
		return e.Message == f.Message && (e.Kind == "data" || (e.Kind == "notice" || e.Kind == "aged") && slices.Contains(e.Of, seq))
	}) {
		return true
	}
	if f.Present || !s.happened(f.Message, "notice") {
		return false
	}
	return slices.ContainsFunc(s.publications(f.Message), func(id int64) bool {
		r, held := s.Bucket.Records[id]
		return held && r.Decision == "lost" && !r.Owed
	})
}

func (s importState) taken(seq int64) bool {
	if !s.original(seq) {
		return false
	}
	if s.Job.Kind == "recovery" && s.canHaveLost() && (s.Job.Prior || !s.commits(s.Job.ID) && s.Bucket.Completed != s.Generation) {
		return true
	}
	stuck := s.Frames[seq].Lane == "kept" && len(s.Log) > 0 && s.Log[len(s.Log)-1].Kind == "commit"
	return s.Bucket.Lease != "active" && !slices.Contains(s.Stopped, seq) && !stuck
}

func importMessageLost(s importState) string {
	for _, seq := range slices.Sorted(maps.Keys(s.Frames)) {
		f := s.Frames[seq]
		if f.Lane == "withdrawal" || s.withdrawn(seq) || slices.Contains(s.Forfeited, seq) {
			continue
		}
		if !s.reaches(seq) && !s.answeredFor(f.Message) && !s.taken(seq) {
			return fmt.Sprintf("message %d at %d reached neither its holder nor its end, and no store or path answers for it", f.Message, seq)
		}
	}
	for _, id := range slices.Sorted(maps.Keys(s.Copies)) {
		if c := s.Copies[id]; c.Anchor == 0 && !s.answeredFor(c.Message) && !s.happened(c.Message, "data", "notice") {
			return fmt.Sprintf("message %d of publication %d, which no import made, is stored and nobody answers for it", c.Message, id)
		}
	}
	return ""
}

func importAfterItsEnd(s importState) string {
	for i, e := range s.Events {
		if e.Kind != "data" && e.Kind != "notice" {
			continue
		}
		if !slices.ContainsFunc(e.Of, func(seq int64) bool { return !slices.Contains(e.Told, seq) }) {
			return fmt.Sprintf("event %d is %s on the %s path for message %d, whose sender was told the end of %v", i, e.Kind, e.Path, e.Message, e.Of)
		}
	}
	return ""
}

func importUnderTwoPublications(s importState) string {
	if s.Bucket.Lease != "active" {
		return ""
	}
	for _, seq := range slices.Sorted(maps.Keys(s.Frames)) {
		live := slices.DeleteFunc(s.publications(s.Frames[seq].Message), func(id int64) bool {
			copy, stored := s.namedCopy(id)
			return !(stored && s.unsettled(copy)) && !s.effective(id)
		})
		if len(live) > 1 {
			return fmt.Sprintf("message %d stands under the publications %v", s.Frames[seq].Message, live)
		}
	}
	return ""
}

func importLeaseWithoutProof(s importState) string {
	for i, e := range s.Events {
		if e.Kind == "lease" && e.Path != "move" && !e.Granted && len(e.Of) == 0 {
			return fmt.Sprintf("event %d gives a lease to a role that had none, and no imported original is gone", i)
		}
	}
	return ""
}

func importRoleImportedAfterTwoLosses(s importState) bool {
	return s.Losses == 2 && s.Bucket.Lease == "active" && s.Bucket.Pending == 0 && s.Job.Kind == "" && len(s.Log) > 0
}
