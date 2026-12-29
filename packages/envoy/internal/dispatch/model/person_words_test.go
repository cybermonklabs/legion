package model

import (
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
)

func TestPersonWordsEventHoldsTheTypesOfPersonWordsEventTypesSQL(t *testing.T) {
	t.Parallel()
	var listed []string
	for _, quoted := range strings.Split(strings.TrimSuffix(strings.TrimPrefix(PersonWordsEventTypesSQL, "("), ")"), ", ") {
		listed = append(listed, strings.Trim(quoted, "'"))
	}
	for _, eventType := range listed {
		if !slices.Contains(contracts.DispatchEventTypes, eventType) {
			t.Errorf("PersonWordsEventTypesSQL lists %q, which is no Dispatch event type", eventType)
		}
	}
	for _, eventType := range contracts.DispatchEventTypes {
		want := slices.Contains(listed, eventType)
		if got := PersonWordsEvent("user", eventType); got != want {
			t.Errorf("PersonWordsEvent(%q, %q) = %t, want %t, as PersonWordsEventTypesSQL %s lists it", "user", eventType, got, want, PersonWordsEventTypesSQL)
		}
		if PersonWordsEvent("session", eventType) {
			t.Errorf("PersonWordsEvent(%q, %q) = true, want false: a session's event is no person's", "session", eventType)
		}
	}
}
