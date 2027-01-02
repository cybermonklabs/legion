package nativeclient

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func TestMailCore_FO12_AHeartbeatsWordKeepsTheLossOfTheListItJoins(t *testing.T) {
	t.Parallel()
	w := signedCore(t)
	w.follows(topicB)
	w.now = at("10:04:00")
	w.answer(coreList(native.SessionListStatusChanged, 110))
	w.cannotSave()
	w.now = at("10:04:01")
	r := coreList(native.SessionListStatusStored, 120)
	w.answer(r)
	w.follows(topicC)
	w.now = at("10:04:02")
	r = coreList(native.SessionListStatusChanged, 130)
	r.Lacks = lacking(false, "P")
	w.answer(r)
	sent := at("10:04:03")
	w.c.beats(
		followBeat{list: listNumber{logOne, 130}, write: callID(130), answers: w.c.list.answers, sent: sent, takenOff: map[string][]string{closedWord: {topicA}}},
		boxBeat{at: sent, store: storeOne, newest: 0},
		w.now,
	)
	w.pump()
	w.passes(5 * time.Second)
	w.persist()
	w.savesMissing(130, coverageWord{"P", at("10:00:00"), at("10:04:02")})
	if w.save.takenOff[topicA] != closedWord {
		t.Fatalf("the joined save takes off %q, want A with its service reason", w.save.takenOff)
	}
	w.persist()
	if w.c.lost.waits() {
		t.Fatal("a coverage answer remains after the last list save")
	}
}
