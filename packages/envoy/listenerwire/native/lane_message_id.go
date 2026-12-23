package native

import (
	"fmt"
	"strings"
)

// ENVOY_NOTIFICATIONS stores a JetStream answer aimed at a lane subject with no grant able to
// refuse it, so a reader of a lane takes an id only in a form bound to that lane. The writer's own
// record holds the nonce before its first publish, so every repeat carries the first's id. The
// TypeScript twin is packages/contracts/src/envoy-native-lane-message-id.ts, and
// packages/contracts/fixtures/envoy-native/lane-message-id.json holds both to the same answers.

// LaneMessageIDForm is a lane writer's form of message id, the part before the nonce.
type LaneMessageIDForm string

const (
	LaneMessageIDBrokerWake    LaneMessageIDForm = "brokerwake"
	LaneMessageIDNoticeKept    LaneMessageIDForm = "notice.kept"
	LaneMessageIDNoticeCatchup LaneMessageIDForm = "notice.catchup"
)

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

func BrokerWakeMessageID(nonce string) (string, error) {
	return laneMessageID(LaneMessageIDBrokerWake, nonce)
}

func NoticeKeptMessageID(nonce string) (string, error) {
	return laneMessageID(LaneMessageIDNoticeKept, nonce)
}

func NoticeCatchupMessageID(nonce string) (string, error) {
	return laneMessageID(LaneMessageIDNoticeCatchup, nonce)
}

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
