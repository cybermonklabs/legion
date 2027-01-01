//go:build testhooks

package access_test

import (
	"regexp"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
)

var generatedResponseSequence = regexp.MustCompile(`("opened_event_id":)[0-9]+`)
var generatedRecipientEventIDs = regexp.MustCompile(`"event_ids":\[[0-9,]*\]`)
var generatedEventIDNumber = regexp.MustCompile(`[0-9]+`)
var generatedRank = regexp.MustCompile(`"rank":"[^"]*"`)

func withoutGenerated(text, session string) string {
	text = apitest.GeneratedMentionValue.ReplaceAllString(strings.ReplaceAll(text, session, "<session>"), "<generated>")
	text = generatedRank.ReplaceAllString(text, `"rank":"<rank>"`)
	text = generatedRecipientEventIDs.ReplaceAllStringFunc(text, func(ids string) string {
		return generatedEventIDNumber.ReplaceAllString(ids, `"<event id>"`)
	})
	return generatedResponseSequence.ReplaceAllString(text, `${1}"<sequence>"`)
}
