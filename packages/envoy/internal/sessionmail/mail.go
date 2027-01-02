// Package sessionmail is the operator's client of the session-mail read service.
package sessionmail

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

// GiveRequest selects a stretch of handled copies from the last 72 hours.
type GiveRequest struct {
	RequestID string `json:"request_id"`
	Session   string `json:"session"`
	Since     uint64 `json:"since"`
	Mailbox   string `json:"mailbox,omitempty"`
}

// Number preserves the wire's exact whole numbers.
type Number uint64

func (n *Number) UnmarshalJSON(raw []byte) error {
	var value uint64
	if string(raw) == "null" || json.Unmarshal(raw, &value) != nil || value > native.JSONSequenceMax {
		return errors.New("invalid number")
	}
	*n = Number(value)
	return nil
}

// Nullable distinguishes a missing fact from a known absence.
type Nullable[T any] struct {
	Present bool
	Value   *T
}

func (n *Nullable[T]) UnmarshalJSON(raw []byte) error {
	n.Present = true
	return json.Unmarshal(raw, &n.Value)
}

// List preserves an omitted list as unknown and rejects a null in its place.
type List[T any] []T

func (l *List[T]) UnmarshalJSON(raw []byte) error {
	if string(raw) == "null" {
		return errors.New("invalid list")
	}
	var entries []T
	if err := json.Unmarshal(raw, &entries); err != nil {
		return err
	}
	*l = entries
	return nil
}

// Word admits a reason code, never arbitrary text.
type Word string

// SessionID admits a single session subject token.
type SessionID string

// StoreID binds numbers to a store without giving the id a meaning.
type StoreID string

// MessageID is fan-out's content-independent copy identifier.
type MessageID string

// NoticeID is the random identifier of a refusal notice.
type NoticeID string

var wordPattern = regexp.MustCompile(`^[a-z0-9_-]{1,64}$`)
var storePattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,97}$`)
var messagePattern = regexp.MustCompile(`^[a-f0-9]{64}$`)
var noticePattern = regexp.MustCompile(`^[a-f0-9]{32}$`)

func safeString(raw []byte, valid func(string) bool) (string, error) {
	var value string
	if json.Unmarshal(raw, &value) != nil || !valid(value) {
		return "", errors.New("invalid identifier or word")
	}
	return value, nil
}

func (w *Word) UnmarshalJSON(raw []byte) error {
	value, err := safeString(raw, wordPattern.MatchString)
	*w = Word(value)
	return err
}
func (s *SessionID) UnmarshalJSON(raw []byte) error {
	value, err := safeString(raw, native.ValidNativeSessionID)
	*s = SessionID(value)
	return err
}
func (s *StoreID) UnmarshalJSON(raw []byte) error {
	value, err := safeString(raw, storePattern.MatchString)
	*s = StoreID(value)
	return err
}
func (m *MessageID) UnmarshalJSON(raw []byte) error {
	value, err := safeString(raw, messagePattern.MatchString)
	*m = MessageID(value)
	return err
}
func (n *NoticeID) UnmarshalJSON(raw []byte) error {
	value, err := safeString(raw, noticePattern.MatchString)
	*n = NoticeID(value)
	return err
}

// Report contains only the metadata the service could read.
type Report struct {
	Status            Word           `json:"status"`
	Session           SessionID      `json:"session"`
	At                *Number        `json:"at"`
	MailboxID         StoreID        `json:"mailbox_id"`
	LogID             StoreID        `json:"log_id"`
	Unread            []Word         `json:"unread"`
	Reasons           []Reason       `json:"reasons"`
	ReasonsLeftOut    *Number        `json:"reasons_left_out"`
	Mailboxes         []Mailbox      `json:"mailboxes"`
	MailboxesLeftOut  *Number        `json:"mailboxes_left_out"`
	AtHost            []Copy         `json:"at_host"`
	AtHostLeftOut     *Number        `json:"at_host_left_out"`
	RefusedAbovePlace []Refused      `json:"refused_above_place"`
	RefusedLeftOut    *Number        `json:"refused_left_out"`
	Gaps              []Gap          `json:"gaps"`
	GapsLeftOut       *Number        `json:"gaps_left_out"`
	GivenAgain        List[Progress] `json:"given_again"`
	Late              *Number        `json:"late"`
	Fanout            List[Fanout]   `json:"fanout"`
}

// Reason preserves an unknown code and its declared metadata.
type Reason struct {
	Code       Word      `json:"code"`
	Since      *Number   `json:"since"`
	By         SessionID `json:"by"`
	Session    SessionID `json:"session"`
	Change     *Number   `json:"change"`
	Seq        *Number   `json:"seq"`
	LogSeq     *Number   `json:"log_seq"`
	LagMS      *Number   `json:"lag_ms"`
	LogBehind  *Number   `json:"log_behind"`
	Why        Word      `json:"why"`
	DirectMail *bool     `json:"direct_mail"`
}

// Place binds mailbox and log positions to their store identities.
type Place struct {
	Seq    *Number `json:"seq"`
	LogSeq *Number `json:"log_seq"`
	LogID  StoreID `json:"log_id"`
}

// Copy identifies unfinished mail without its content or origin.
type Copy struct {
	Session   SessionID `json:"session"`
	Seq       *Number   `json:"seq"`
	LogSeq    *Number   `json:"log_seq"`
	LogID     StoreID   `json:"log_id"`
	MessageID MessageID `json:"message_id"`
	FirstAt   *Number   `json:"first_at"`
}

// Mailbox is one session's unfinished copies and rights exclusions.
type Mailbox struct {
	Session        SessionID        `json:"session"`
	Place          *Place           `json:"place"`
	Newest         *Number          `json:"newest"`
	Waiting        *Number          `json:"waiting"`
	WaitingIsLeast *bool            `json:"waiting_is_least"`
	LogMayHoldMore *bool            `json:"log_may_hold_more"`
	Oldest         Nullable[Copy]   `json:"oldest"`
	WithheldNewest Nullable[Number] `json:"withheld_newest"`
	PassedUnseen   Nullable[Number] `json:"passed_unseen"`
}

// Refused identifies a refusal above the handled place.
type Refused struct {
	Seq    *Number  `json:"seq"`
	Notice NoticeID `json:"notice"`
}

// Gap identifies a gap no host has confirmed.
type Gap struct {
	Kind      Word      `json:"kind"`
	Reason    Word      `json:"reason"`
	Session   SessionID `json:"session"`
	MailboxID StoreID   `json:"mailbox_id"`
	LastLost  *Number   `json:"last_lost"`
	Since     *Number   `json:"since"`
	Noted     *bool     `json:"noted"`
	To        SessionID `json:"to"`
}

// Progress is the still-open stretch and its next mailbox number.
type Progress struct {
	Session SessionID `json:"session"`
	Since   *Number   `json:"since"`
	GivenAt *Number   `json:"given_at"`
	Next    *Number   `json:"next"`
	To      *Number   `json:"to"`
}

// Fanout reports the place and lag of the session's slice.
type Fanout struct {
	Slice     *Number     `json:"slice"`
	Sessions  []SessionID `json:"sessions"`
	Passed    *Number     `json:"passed"`
	LogLast   *Number     `json:"log_last"`
	WrittenAt *Number     `json:"written_at"`
	LagMS     *Number     `json:"lag_ms"`
}

// Given is a marked stretch or a reason that none was marked.
type Given struct {
	Status   Word      `json:"status"`
	GivenAt  *Number   `json:"given_at"`
	From     *Number   `json:"from"`
	To       *Number   `json:"to"`
	EndsOpen *bool     `json:"ends_open"`
	By       SessionID `json:"by"`
}

// Outcome is what a give-again request came to. After a mark it holds the session's report, or
// ReportErr where that report failed: the mark stands either way.
type Outcome struct {
	Mark      Given
	Report    Report
	ReportErr error
}

// ExitCode is the command's exit code for the outcome.
func (o Outcome) ExitCode() int {
	switch o.Mark.Status {
	case "marked":
		return ExitCode(o.ReportErr)
	case "nothing":
		return 0
	default:
		return 1
	}
}

// PlaceSet is what became of a request to repair a session's place. Place is there after set and right.
type PlaceSet struct {
	Status Word   `json:"status"`
	Place  *Place `json:"place"`
}

// ExitCode is the command's exit code for the answer.
func (s PlaceSet) ExitCode() int {
	if s.Status == "set" || s.Status == "right" {
		return 0
	}
	return 1
}

// FailureKind is how a request ended without a result.
type FailureKind int

// A request of the first two kinds never reached the read service.
const (
	NotSent FailureKind = iota
	Denied
	NoAnswer
	Cut
	Invalid
	Later
	Refusal
)

// Failure excludes untrusted transport and decoding text from output.
type Failure struct {
	Kind         FailureKind
	Code         Word
	RetryAfterMS *Number
}

func (f *Failure) Error() string {
	switch f.Kind {
	case NotSent:
		return "the request was not sent"
	case Denied:
		return "the hub refused the operator's request or reply subscription"
	case NoAnswer:
		return "the read service does not answer"
	case Cut:
		return "the read service's answer was cut off"
	case Later:
		return "the read service's answer is from a later version: " + string(f.Code)
	case Refusal:
		message := "the read service refused the request: " + string(f.Code)
		if f.RetryAfterMS != nil {
			message += fmt.Sprintf("; retry_after_ms: %d", *f.RetryAfterMS)
		}
		return message
	default:
		return "the read service's answer is incomplete or invalid"
	}
}

// MayHaveTakenEffect reports whether the read service can have carried out the try that ended in err.
// Only a repeat of a give-again with the same request id is safe then. It says nothing of an earlier try with that id.
func MayHaveTakenEffect(err error) bool {
	var failure *Failure
	if !errors.As(err, &failure) {
		return false
	}
	switch failure.Kind {
	case NotSent, Denied:
		return false
	case Refusal:
		return failure.Code == "unavailable"
	default:
		return true
	}
}

// ExitCode preserves the distinct operator failures.
func ExitCode(err error) int {
	if err == nil {
		return 0
	}
	var failure *Failure
	if errors.As(err, &failure) {
		switch failure.Kind {
		case NoAnswer:
			return 3
		case Cut, Invalid:
			return 4
		case Later:
			return 5
		}
	}
	return 1
}
