package rolelease_test

import (
	"bytes"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/rolelease"
)

// confirmedText is the stored text of a delivered message whose copy 4 a receipt confirmed, with more fields
// at its end.
func confirmedText(end string, more string) string {
	return fmt.Sprintf(`{"v":1,"result":"delivered","reason":null,"holder":{"session":"s1","process":"","state":"live","epoch":9},`+
		`"mailbox":"stream-1","ended":%s,"sequence":4,"ended_at":%d%s}`, end, endedAt.UnixMilli(), more)
}

func canonical(t *testing.T, raw []byte) []byte {
	t.Helper()
	value := jsontext.Value(bytes.Clone(raw))
	if err := value.Canonicalize(); err != nil {
		t.Fatalf("%s: %v", raw, err)
	}
	return value
}

func TestAnOutcomeKeepsTheSessionAndEpochOfTheReceiptThatConfirmedIt(t *testing.T) {
	for what, text := range map[string]string{
		"a receipt of s1 under epoch 7":                 confirmedText(`"confirmed"`, `,"confirmed_epoch":7,"confirmed_by":"s1"`),
		"a receipt of s1, and stored again after":       confirmedText(`"confirmed"`, `,"confirmed_epoch":7,"confirmed_by":"s1","renewed_after":12,"read_before":["s1"]`),
		"a message that two sessions read before":       confirmedText(`"confirmed"`, `,"confirmed_epoch":7,"confirmed_by":"s1","renewed_after":12,"read_before":["s1","ses_b-2"]`),
		"a receipt written before its epoch was kept":   confirmedText(`"confirmed"`, ``),
		"a receipt of the largest epoch that is stored": confirmedText(`"confirmed"`, `,"confirmed_epoch":9007199254740991,"confirmed_by":"s1"`),
	} {
		o, err := rolelease.DecodeOutcome([]byte(text))
		if err != nil {
			t.Errorf("%s: %v\nfrom %s", what, err, text)
			continue
		}
		written, err := rolelease.EncodeOutcome(o)
		if err != nil || !bytes.Equal(canonical(t, written), canonical(t, []byte(text))) {
			t.Errorf("%s: written again as %s (%v)\nfrom %s", what, written, err, text)
		}
	}
	for what, text := range map[string]string{
		"an epoch of 0":                              confirmedText(`"confirmed"`, `,"confirmed_epoch":0,"confirmed_by":"s1"`),
		"no epoch, written as null":                  confirmedText(`"confirmed"`, `,"confirmed_epoch":null,"confirmed_by":"s1"`),
		"an epoch as text":                           confirmedText(`"confirmed"`, `,"confirmed_epoch":"7","confirmed_by":"s1"`),
		"an epoch above 2^53":                        confirmedText(`"confirmed"`, `,"confirmed_epoch":9007199254740992,"confirmed_by":"s1"`),
		"an epoch without its session":               confirmedText(`"confirmed"`, `,"confirmed_epoch":7`),
		"a session without its epoch":                confirmedText(`"confirmed"`, `,"confirmed_by":"s1"`),
		"an empty session":                           confirmedText(`"confirmed"`, `,"confirmed_epoch":7,"confirmed_by":""`),
		"a session that is no session id":            confirmedText(`"confirmed"`, `,"confirmed_epoch":7,"confirmed_by":"s 1"`),
		"the epoch of an end by age":                 confirmedText(`"expired"`, `,"confirmed_epoch":7,"confirmed_by":"s1"`),
		"the epoch of a refusal":                     confirmedText(`"recipient_refused"`, `,"confirmed_epoch":7,"confirmed_by":"s1"`),
		"stored again after 0":                       confirmedText(`"confirmed"`, `,"confirmed_epoch":7,"confirmed_by":"s1","renewed_after":0,"read_before":["s1"]`),
		"stored again without an epoch":              confirmedText(`"confirmed"`, `,"renewed_after":7,"read_before":["s1"]`),
		"stored again after an end by age":           confirmedText(`"expired"`, `,"renewed_after":7,"read_before":["s1"]`),
		"stored again after an epoch above 2^53":     confirmedText(`"confirmed"`, `,"confirmed_epoch":7,"confirmed_by":"s1","renewed_after":9007199254740992,"read_before":["s1"]`),
		"stored again, and nobody read before":       confirmedText(`"confirmed"`, `,"confirmed_epoch":7,"confirmed_by":"s1","renewed_after":12`),
		"stored again, and an empty list":            confirmedText(`"confirmed"`, `,"confirmed_epoch":7,"confirmed_by":"s1","renewed_after":12,"read_before":[]`),
		"stored again, and a list of null":           confirmedText(`"confirmed"`, `,"confirmed_epoch":7,"confirmed_by":"s1","renewed_after":12,"read_before":null`),
		"sessions that read before, and no new copy": confirmedText(`"confirmed"`, `,"confirmed_epoch":7,"confirmed_by":"s1","read_before":["s1"]`),
		"a session that read before twice":           confirmedText(`"confirmed"`, `,"confirmed_epoch":7,"confirmed_by":"s1","renewed_after":12,"read_before":["s1","s1"]`),
		"a reader that is no session id":             confirmedText(`"confirmed"`, `,"confirmed_epoch":7,"confirmed_by":"s1","renewed_after":12,"read_before":["s 1"]`),
	} {
		if o, err := rolelease.DecodeOutcome([]byte(text)); !errors.Is(err, rolelease.ErrUnreadable) {
			t.Errorf("%s: read as %+v, %v\nfrom %s", what, o, err, text)
		}
	}
	open := strings.Replace(confirmedText(`null`, `,"confirmed_epoch":7,"confirmed_by":"s1"`), fmt.Sprintf(`"sequence":4,"ended_at":%d`, endedAt.UnixMilli()), `"sequence":null,"ended_at":null`, 1)
	if o, err := rolelease.DecodeOutcome([]byte(open)); !errors.Is(err, rolelease.ErrUnreadable) {
		t.Errorf("the epoch of a receipt of a message that has not ended: read as %+v, %v\nfrom %s", o, err, open)
	}
}
