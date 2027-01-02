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

func TestAnOutcomeKeepsTheEpochOfTheReceiptThatConfirmedIt(t *testing.T) {
	for what, text := range map[string]string{
		"a receipt of epoch 7":                          confirmedText(`"confirmed"`, `,"confirmed_epoch":7`),
		"a receipt of epoch 7, and stored again after":  confirmedText(`"confirmed"`, `,"confirmed_epoch":7,"renewed_after":12`),
		"a receipt written before its epoch was kept":   confirmedText(`"confirmed"`, ``),
		"a receipt of the largest epoch that is stored": confirmedText(`"confirmed"`, `,"confirmed_epoch":9007199254740991`),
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
		"an epoch of 0":                          confirmedText(`"confirmed"`, `,"confirmed_epoch":0`),
		"no epoch, written as null":              confirmedText(`"confirmed"`, `,"confirmed_epoch":null`),
		"an epoch as text":                       confirmedText(`"confirmed"`, `,"confirmed_epoch":"7"`),
		"an epoch above 2^53":                    confirmedText(`"confirmed"`, `,"confirmed_epoch":9007199254740992`),
		"the epoch of an end by age":             confirmedText(`"expired"`, `,"confirmed_epoch":7`),
		"the epoch of a refusal":                 confirmedText(`"recipient_refused"`, `,"confirmed_epoch":7`),
		"stored again after 0":                   confirmedText(`"confirmed"`, `,"confirmed_epoch":7,"renewed_after":0`),
		"stored again without an epoch":          confirmedText(`"confirmed"`, `,"renewed_after":7`),
		"stored again after an end by age":       confirmedText(`"expired"`, `,"renewed_after":7`),
		"stored again after an epoch above 2^53": confirmedText(`"confirmed"`, `,"confirmed_epoch":7,"renewed_after":9007199254740992`),
	} {
		if o, err := rolelease.DecodeOutcome([]byte(text)); !errors.Is(err, rolelease.ErrUnreadable) {
			t.Errorf("%s: read as %+v, %v\nfrom %s", what, o, err, text)
		}
	}
	open := strings.Replace(confirmedText(`null`, `,"confirmed_epoch":7`), fmt.Sprintf(`"sequence":4,"ended_at":%d`, endedAt.UnixMilli()), `"sequence":null,"ended_at":null`, 1)
	if o, err := rolelease.DecodeOutcome([]byte(open)); !errors.Is(err, rolelease.ErrUnreadable) {
		t.Errorf("the epoch of a receipt of a message that has not ended: read as %+v, %v\nfrom %s", o, err, open)
	}
}
