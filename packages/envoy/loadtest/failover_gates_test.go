package main

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestTheGateMatchTellsALostWriteFromOneThatItCannotTell(t *testing.T) {
	t.Parallel()
	at := func(second int) time.Time { return time.Date(2026, 12, 29, 7, 0, second, 0, time.UTC) }
	const held, open = "held", "open"
	put := func(sent, answered int, value string) gateWrite {
		return gateWrite{sent: at(sent), answered: at(answered), gates: value, open: gateNoOpen, durable: true}
	}
	loose := func(w gateWrite) gateWrite { w.durable = false; return w }
	fresh := func(w gateWrite) gateWrite { w.fresh = true; return w }
	maybe := func(sent int, value string) gateWrite { return gateWrite{sent: at(sent), gates: value, maybe: true} }
	left := func(gates string) gateValue { return gateValue{gates: gates, open: gateOpenLeft} }
	for name, c := range map[string]struct {
		writes  []gateWrite
		changes int
		final   string
		want    gateVerdict
	}{
		"an alternating pair that is there":                 {[]gateWrite{put(1, 2, open), put(3, 4, held)}, 2, held, gatesWhole},
		"an alternating pair that is lost":                  {[]gateWrite{put(1, 2, open), put(3, 4, held)}, 0, held, gatesLost},
		"a lost pair under a later write that is there":     {[]gateWrite{put(1, 2, open), put(3, 4, held), put(5, 6, open)}, 1, open, gatesLost},
		"a last write that is lost":                         {[]gateWrite{put(1, 2, open), loose(put(3, 4, held))}, 1, open, gatesLost},
		"a value that no write left":                        {[]gateWrite{put(1, 2, open)}, 1, held, gatesLost},
		"overlapping writes in the other order":             {[]gateWrite{put(1, 4, open), put(2, 5, held)}, 1, open, gatesWhole},
		"overlapping writes, and one that may be lost":      {[]gateWrite{put(1, 4, open), loose(put(2, 5, held))}, 1, open, gatesUnclear},
		"a later write with no answer that is there":        {[]gateWrite{put(1, 2, open), maybe(3, held)}, 2, held, gatesWhole},
		"a later write with no answer that is not there":    {[]gateWrite{put(1, 2, open), maybe(3, held)}, 1, open, gatesWhole},
		"a write that another with no answer may stand for": {[]gateWrite{loose(put(1, 2, open)), maybe(1, open)}, 1, open, gatesUnclear},
		"a write that one on the new server may stand for":  {[]gateWrite{loose(put(1, 2, open)), fresh(put(3, 4, open))}, 1, open, gatesUnclear},
		"a write on each server, and both are there":        {[]gateWrite{loose(put(1, 2, open)), fresh(put(3, 4, held))}, 2, held, gatesWhole},
		"a write on the new server that is not there":       {[]gateWrite{put(1, 2, open), fresh(put(3, 4, held))}, 1, open, gatesLost},
		"a write that repeats a lost one with no answer":    {[]gateWrite{maybe(1, open), put(2, 3, open)}, 0, held, gatesLost},
		"a write that changes nothing":                      {[]gateWrite{put(1, 2, held)}, 0, held, gatesWhole},
		"a write that changes nothing and may be lost":      {[]gateWrite{loose(put(1, 2, held))}, 0, held, gatesWhole},
		"a write that may change nothing or may be lost":    {[]gateWrite{put(1, 4, open), loose(put(2, 5, open))}, 1, open, gatesWhole},
		"two last writes that are lost together":            {[]gateWrite{put(1, 2, open), loose(put(3, 4, held)), loose(put(5, 6, open))}, 1, open, gatesLost},
		"more changes than writes":                          {[]gateWrite{put(1, 2, open)}, 3, open, gatesExtra},
	} {
		if got := judgeGates(left(held), c.writes, c.changes, left(c.final)); got != c.want {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
	var many []gateWrite
	for i := range 400 {
		many = append(many, put(2*i, 2*i+1, []string{open, held}[i%2]))
	}
	if got := judgeGates(left(held), many, len(many), left(held)); got != gatesWhole {
		t.Errorf("400 writes one after another: %v, want %v", got, gatesWhole)
	}
	if got := judgeGates(left(held), many, len(many)-2, left(held)); got != gatesLost {
		t.Errorf("400 writes one after another, two of them lost: %v, want %v", got, gatesLost)
	}
	var overlapping []gateWrite
	for i := range 40 {
		overlapping = append(overlapping, gateWrite{sent: at(1), answered: at(2), gates: []string{open, held}[i%2], open: gateNoOpen})
	}
	if got := judgeGates(left(held), overlapping, 20, left(held)); got != gatesUnclear {
		t.Errorf("40 writes at once: %v, want %v", got, gatesUnclear)
	}

	published := gateValue{gates: held, open: "true true"}
	daemon, person := put(1, 2, held), put(1, 2, held)
	person.open = "true"
	for name, c := range map[string]struct {
		write   gateWrite
		changes int
		final   gateValue
		want    gateVerdict
	}{
		"a daemon's write that clears the issue's open":        {daemon, 1, left(held), gatesWhole},
		"a daemon's write that clears nothing":                 {daemon, 0, published, gatesLost},
		"a person's write that leaves the issue's open":        {person, 0, published, gatesWhole},
		"a write with no answer that cleared the issue's open": {maybe(1, held), 1, left(held), gatesWhole},
		"a write with no answer that left the issue's open":    {maybe(1, held), 0, published, gatesWhole},
	} {
		if got := judgeGates(published, []gateWrite{c.write}, c.changes, c.final); got != c.want {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
}

func TestAGateChangeThatNoWriteExplainsIsCounted(t *testing.T) {
	t.Parallel()
	const issue = "LGA-1"
	_, route, _ := strings.Cut(failoverGatesRoute, " ")
	gates := func(holds bool) string {
		return fmt.Sprintf(`[{"step":"build","artifact_id":"a-1","holds":%t}]`, holds)
	}
	put := func(seq int64, status int, holds bool) journalWrite {
		return journalWrite{Seq: seq, Sent: *failoverSecond(1), Answered: *failoverSecond(2), Method: http.MethodPut, Route: route, Status: status,
			Named: map[string]string{"path.key": issue, "issue": issue, "gates": gates(holds)}}
	}
	var many []journalWrite
	for i := range 40 {
		many = append(many, put(int64(i+1), 0, i%2 == 0))
	}
	for name, c := range map[string]struct {
		writes                  []journalWrite
		changes                 int
		final                   bool
		unexplained, unjudgable int
	}{
		"a write with no answer that made it":              {[]journalWrite{put(1, 0, true)}, 1, true, 0, 0},
		"a write with no answer that made none":            {[]journalWrite{put(1, 0, true)}, 0, false, 0, 0},
		"one change more than the writes with no answer":   {[]journalWrite{put(1, 0, true)}, 2, true, 1, 0},
		"a value that no write with no answer has":         {[]journalWrite{put(1, 0, true)}, 1, false, 1, 0},
		"too many writes with no answer to tell":           {many, 20, false, 1, 0},
		"one change more than an acknowledged write makes": {[]journalWrite{put(1, http.StatusOK, true)}, 2, true, 0, 1},
	} {
		record := func(changes int, holds bool) map[string]gateRecord {
			sorted, _ := sortedGates(gates(holds))
			return map[string]gateRecord{issue: {changes: changes, gates: sorted}}
		}
		j := &journalJudge{base: failoverBase{gates: record(3, false)}, gates: record(3+c.changes, c.final), log: &failoverLog{},
			writes: map[string][]journalWrite{failoverGatesRoute: slices.Clone(c.writes)}, facts: map[int64]writeFacts{}, outcomes: map[int64]writeOutcome{}}
		if got := j.judge().Total; got.Unexplained != c.unexplained || got.NotJudged != c.unjudgable {
			t.Errorf("%s: the match counts %+v, want %d unexplained and %d not judged", name, got, c.unexplained, c.unjudgable)
		}
	}
}
