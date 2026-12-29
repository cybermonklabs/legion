package rolelease_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/rolelease"
)

func TestTheNoteOfTheAnswersNamesItsStoreAndItsRestore(t *testing.T) {
	good := rolelease.Answered{Store: "made-1"}
	restored := rolelease.Answered{Store: "made-1", RestoredAt: ago(time.Hour)}
	codec(t, rolelease.EncodeAnswered, rolelease.DecodeAnswered,
		[]rolelease.Answered{good, restored},
		map[string]rolelease.Answered{"nothing": {}, "no store": {RestoredAt: now}})
	for what, other := range map[string]rolelease.Answered{
		"another store":   {Store: "made-2"},
		"a restore":       restored,
		"another restore": {Store: "made-1", RestoredAt: ago(time.Minute)},
	} {
		if what != "a restore" && restored.Is(other) || good.Is(other) {
			t.Errorf("a note counts for %s", what)
		}
	}
	if !good.Is(good) || !restored.Is(rolelease.Answered{Store: "made-1", RestoredAt: restored.RestoredAt.Local()}) {
		t.Error("a note does not count for its own store")
	}
}
