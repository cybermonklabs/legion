package followers

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// Version is the V of every question and answer of this form.
const Version = 1

// Question is the JSON text that Dispatch publishes on natsgrant.FanoutAsk, with a reply subject of its
// own: who follows Topic, a subject without a wildcard, as a message is stored on. A member that this
// build does not know is refused, so that nobody takes a wider answer for the one asked for.
type Question struct {
	V         int       `json:"v"`
	Requester Requester `json:"requester"`
	Topic     string    `json:"topic"`
}

// Requester is for whom the question is asked, by one of the Sees words. The grant lets only Dispatch
// ask, so fan-out takes the asker's word for it.
type Requester struct {
	Sees     string   `json:"sees"`
	Projects []string `json:"projects,omitempty"`
}

// What a Requester sees.
const (
	// SeesAll is every project: the asker judges for its own callers what they may see.
	SeesAll = "all"
	// SeesPublic is each project that is not private, and the private ones among Projects.
	SeesPublic = "public"
	// SeesListed is Projects alone, a restricted member's rights.
	SeesListed = "listed"
)

// Answer is the JSON text of one slice's answer, for its own sessions as they stand at message LogSeq of
// the log LogID. An asker gets one from each slice that has an owner: its result is whole only where
// Missing names no slice and no answer is Incomplete.
//
// Followers are the sessions whose list in force follows the topic, in no order. A session that the
// requester may not see is no follower, and the answer does not tell that there is one: it is no less
// whole for it.
//
// Incomplete says why followers can be missing without a word of their own, by the Incomplete words. It
// names no session and no count.
//
// With a Refusal the answer holds nothing else.
type Answer struct {
	V          int      `json:"v"`
	Slice      int      `json:"slice"`
	LogID      string   `json:"log_id"`
	LogSeq     uint64   `json:"log_seq"`
	Followers  []string `json:"followers"`
	Incomplete []string `json:"incomplete,omitempty"`
	Refusal    *Refusal `json:"refusal,omitempty"`
}

// Why an answer is Incomplete. The IncompletePrivateList words are the reasons for which the list of
// private projects does not count, where only that list could show who is a follower.
const (
	// IncompleteListUnresolved is a session whose list the slice cannot read, or has yet to find.
	IncompleteListUnresolved        = "list_unresolved"
	IncompletePrivateListUnreadable = "private_list_unreadable"
	IncompletePrivateListUnsynced   = "private_list_unsynced"
	IncompletePrivateListStale      = "private_list_stale"
)

// Refusal is why a question, or one slice's part of it, has no answer. Reason is for a log line and holds
// no value of the question.
type Refusal struct {
	Code   string `json:"code"`
	Reason string `json:"reason"`
}

// The codes of a Refusal.
const (
	// RefusedBadRequest is a question that this build does not read.
	RefusedBadRequest = "bad_request"
	// RefusedAnswerTooLarge is one slice's answer above the server's limit for a message. Missing names
	// the slice.
	RefusedAnswerTooLarge = "answer_too_large"
)

type refused struct {
	V       int      `json:"v"`
	Refusal *Refusal `json:"refusal"`
}

// Missing is the slices from which answers holds no answer, a refusal being none.
func Missing(answers []Answer) []int {
	var missing []int
	for slice := range native.FanoutSlices {
		if !slices.ContainsFunc(answers, func(a Answer) bool { return a.Refusal == nil && a.Slice == slice }) {
			missing = append(missing, slice)
		}
	}
	return missing
}

func readQuestion(data []byte) (Question, *Refusal) {
	bad := func(reason string) (Question, *Refusal) {
		return Question{}, &Refusal{Code: RefusedBadRequest, Reason: reason}
	}
	var q Question
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&q); err != nil {
		return bad("the text is no question that this build reads")
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return bad("text follows the question")
	}
	switch {
	case q.V != Version:
		return bad(fmt.Sprintf("v is %d, and this build reads %d", q.V, Version))
	case !slices.Contains([]string{SeesAll, SeesPublic, SeesListed}, q.Requester.Sees):
		return bad("requester.sees is none of all, public and listed")
	case !bus.ConcreteSubject(q.Topic):
		return bad("topic is no subject that a message is stored on")
	}
	return q, nil
}
