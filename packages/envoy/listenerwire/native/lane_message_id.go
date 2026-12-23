package native

import (
	"fmt"
	"strings"
)

// The Nats-Msg-Id of a message on a per-session lane: its writer's form, a dot, and the nonce the
// writer's own record holds before its first publish, 128 bits as exactly 32 lowercase hexadecimal
// digits with nothing after it, so every repeat of the publish carries the first's id. The secrets
// broker writes brokerwake on its wake lane (BrokerWakePrefix); the listener writes notice.kept and
// catch-up notice.catchup on the notice lane (NoticePrefix). ENVOY_NOTIFICATIONS stores a
// JetStream answer aimed at a lane subject with no grant able to refuse it, so a reader of a lane
// takes an id only in a form bound to that lane, and any other id there is forged. The TypeScript
// twin is packages/contracts/src/envoy-native-lane-message-id.ts, and
// packages/contracts/fixtures/envoy-native/lane-message-id.json holds both to the same answers.

// LaneMessageIDForm is a lane writer's form of message id, the part before the nonce.
type LaneMessageIDForm string

const (
	LaneMessageIDBrokerWake    LaneMessageIDForm = "brokerwake"
	LaneMessageIDNoticeKept    LaneMessageIDForm = "notice.kept"
	LaneMessageIDNoticeCatchup LaneMessageIDForm = "notice.catchup"
)

// laneMessageIDForms are the forms with the prefix of the lane each is bound to.
var laneMessageIDForms = []struct {
	form LaneMessageIDForm
	lane string
}{
	{LaneMessageIDBrokerWake, BrokerWakePrefix},
	{LaneMessageIDNoticeKept, NoticePrefix},
	{LaneMessageIDNoticeCatchup, NoticePrefix},
}

func laneMessageID(form LaneMessageIDForm, nonce string) (string, error) {
	if !isRandomID(nonce) {
		return "", fmt.Errorf("native: %q is not a lane message id's nonce, 32 lowercase hexadecimal digits", nonce)
	}
	return string(form) + "." + nonce, nil
}

// BrokerWakeMessageID is the secrets broker's wake id, brokerwake.<nonce>.
func BrokerWakeMessageID(nonce string) (string, error) {
	return laneMessageID(LaneMessageIDBrokerWake, nonce)
}

// NoticeKeptMessageID is the listener's notice id, notice.kept.<nonce>.
func NoticeKeptMessageID(nonce string) (string, error) {
	return laneMessageID(LaneMessageIDNoticeKept, nonce)
}

// NoticeCatchupMessageID is catch-up's notice id, notice.catchup.<nonce>.
func NoticeCatchupMessageID(nonce string) (string, error) {
	return laneMessageID(LaneMessageIDNoticeCatchup, nonce)
}

// ParseLaneMessageID is the form and nonce of msgID, and false for any id no lane's writer writes.
func ParseLaneMessageID(msgID string) (LaneMessageIDForm, string, bool) {
	for _, lane := range laneMessageIDForms {
		if nonce, ok := strings.CutPrefix(msgID, string(lane.form)+"."); ok {
			if !isRandomID(nonce) {
				return "", "", false
			}
			return lane.form, nonce, true
		}
	}
	return "", "", false
}

// LaneMessageIDAllowed reports whether a message stored under laneSubject may carry msgID as its
// Nats-Msg-Id: an id that parses, in a form bound to the lane laneSubject is under.
func LaneMessageIDAllowed(laneSubject, msgID string) bool {
	form, _, ok := ParseLaneMessageID(msgID)
	if !ok {
		return false
	}
	for _, lane := range laneMessageIDForms {
		if lane.form == form {
			return len(laneSubject) > len(lane.lane) && strings.HasPrefix(laneSubject, lane.lane)
		}
	}
	return false
}
