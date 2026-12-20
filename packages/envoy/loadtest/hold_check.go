package main

// The store hold's tables (README "Editors"): the store wait's parts each step's rooms served
// (dispatch_rooms.hold_ms), and the hold check's three judgments of each step with editors.

import (
	"fmt"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// holdParts are the store wait's parts a build serves in dispatch_rooms.hold_ms, in order.
var holdParts = []string{"queued", "locked", "committed", "released", "held"}

// holdMs is the step's store wait parts (dispatch_rooms.hold_ms), nil on a build that serves none.
func (s stepData) holdMs() map[string]map[string]uint64 {
	if s.sum.Rooms == nil || s.sum.Rooms.Batches == nil {
		return nil
	}
	return s.sum.Rooms.Batches.HoldMs
}

// holdPartsTable is each part of the store wait (dispatch_rooms.hold_ms) in the window, on a build
// that serves them.
func holdPartsTable(md *markdown, steps []stepData) {
	served := false
	for _, s := range steps {
		served = served || s.holdMs() != nil
	}
	if !served {
		return
	}
	md.line("\n## Store wait parts\n")
	md.line("Each browser update a room append stored, from dispatch_rooms.hold_ms in the window: queued, from its classification to the start of the append that stored it; locked, from that start (or the classification, if later) to the answer of the append's opening pipeline (a room-appends connection, the document's advisory lock, begin, the gate's read); committed, from there to the commit's answer. Released: once per releaser wait that ends in a release, for the oldest held commit position it waited for, from the last commit that position waited for to the end of the wait (the positions let go with it add none). Held: once per held commit position let go, from the offer of its first message to its release. Each cell is p50 / p95 / p99 as the upper bound of the bucket it falls in (1, 2, 5, 10, 20, 50 ... 10,000 ms, then more), with the count.\n")
	columns := append([]string{"step"}, holdParts...)
	md.header(columns...)
	for _, s := range steps {
		parts := s.holdMs()
		if parts == nil {
			md.emptyRow(s.label(), len(columns))
			continue
		}
		cells := []string{s.label()}
		for _, part := range holdParts {
			cells = append(cells, holdPartText(parts[part]))
		}
		md.row(cells...)
	}
}

// holdPartText is one part's histogram as "p50 / p95 / p99 (n)", each the upper bound of the bucket
// the quantile falls in, "> 10,000" past the last; "-" for none.
func holdPartText(buckets map[string]uint64) string {
	n := holdCount(buckets)
	if n == 0 {
		return "-"
	}
	text := func(q float64) string { return holdBoundText(holdQuantile(buckets, q)) }
	return fmt.Sprintf("%s / %s / %s (%s)", text(0.50), text(0.95), text(0.99), num(float64(n), 0))
}

// holdCount is how many durations a part's histogram counted.
func holdCount(buckets map[string]uint64) (n uint64) {
	for _, count := range buckets {
		n += count
	}
	return n
}

// holdQuantile is the upper bound, in milliseconds, of the bucket of a part's histogram the q-th
// quantile falls in, +Inf past the last bound; NaN for a histogram that counted nothing.
func holdQuantile(buckets map[string]uint64, q float64) float64 {
	type bucket struct {
		upper float64
		count uint64
	}
	var all []bucket
	var n uint64
	for label, count := range buckets {
		upper := math.Inf(1)
		if label != "inf" {
			parsed, err := strconv.ParseFloat(label, 64)
			if err != nil {
				continue
			}
			upper = parsed
		}
		all = append(all, bucket{upper, count})
		n += count
	}
	if n == 0 {
		return math.NaN()
	}
	sort.Slice(all, func(i, j int) bool { return all[i].upper < all[j].upper })
	var cum uint64
	for _, b := range all {
		cum += b.count
		if float64(cum) >= q*float64(n) {
			return b.upper
		}
	}
	return all[len(all)-1].upper
}

// holdBoundText is a bucket's upper bound as a cell reads it: "> 10,000" past the last bound.
func holdBoundText(upper float64) string {
	if math.IsInf(upper, 1) {
		return "> 10,000"
	}
	return num(upper, 0)
}

// holdMinSentShare is the share of their target rate a step's editors must send for the hold check
// to pass it: under it the editors measured a fraction of the load, so a judgment it passes is
// UNKNOWN, while one it fails on what was measured is FAIL.
const holdMinSentShare = 0.9

// holdMinPairedMarkers is how many marker edits with both a delivery and a store wait a step needs
// to pass the delivery beyond the store: under it judgment 2 passed reads UNKNOWN, while one it
// fails on what was measured is FAIL.
const holdMinPairedMarkers = 1000

// The hold check's limits, in milliseconds. Judgments 1 and 2 hold a part of the wait to
// holdPartP95Ms and holdPartP99Ms: the hold's own part, and each marker's delivery beyond its own
// store wait. Judgment 3 holds delivery to holdDeliveryP95Ms and holdDeliveryP99Ms, and the
// longest store wait to under holdStoreWaitMs, the store hold's delivery limit
// (internal/dispatch/docs documentStoreDeliveryLimit). The table's description and its column
// headers are written from them (holdLimitText).
const (
	holdPartP95Ms     = 50
	holdPartP99Ms     = 200
	holdDeliveryP95Ms = 500
	holdDeliveryP99Ms = 2000
	holdStoreWaitMs   = 10000
)

// holdLimitText is a limit of the hold check as its description and headers write it: in
// milliseconds under a second, and in whole seconds from a second on.
func holdLimitText(ms float64) string {
	if ms >= 1000 {
		return num(ms/1000, 0) + " s"
	}
	return num(ms, 0) + " ms"
}

// holdCheckTable judges each step with editors on the hold check's three judgments: 1, the hold's
// own part (commit to release, dispatch_rooms.hold_ms "released") p95 at most holdPartP95Ms and
// p99 at most holdPartP99Ms; 2, for each marker edit, its delivery delay minus its own store wait
// (editorsSummary.DeliveryOverStoreMs) within the same two limits; 3, delivery p95 at most
// holdDeliveryP95Ms and p99 at most holdDeliveryP99Ms, with the longest store wait under
// holdStoreWaitMs. Which step each judgment is read at is the check's (10x for the first two, 5x
// for the third); the table judges every step on all three. A floor - the editors' rate, judgment
// 2's paired markers, judgment 3's store wait, and judgments 2 and 3's markers never found whose
// delivery cannot be told - only keeps a judgment from passing: under it a pass reads UNKNOWN and a
// failure on what was measured reads FAIL. A marker delivered to an editor but never found fails
// judgments 2 and 3 (markerCheck). A judgment with nothing measured reads UNKNOWN.
func holdCheckTable(md *markdown, steps []stepData) {
	withEditors := false
	for _, s := range steps {
		withEditors = withEditors || s.sum.Editors != nil
	}
	if !withEditors {
		return
	}
	md.line("\n## Hold check\n")
	md.line("The hold check's judgments for each step with editors. 1: the hold's own part (Store wait parts, released) p95 at most %s and p99 at most %s, by the upper bound of each one's bucket. 2: for each marker edit, its delivery delay to another editor minus its own store wait (from its send to the commit of its row, which the durable probe reads), p95 at most %s and p99 at most %s over a step's paired markers. 3: delivery p95 at most %s and p99 at most %s, and the longest store wait under %s. A step whose editors sent under %s of their target rate, judgment 2 under %s paired markers, judgment 3 with no store wait measured, and judgments 2 and 3 with a marker the probe never found whose delivery cannot be told cannot pass: a judgment that would pass reads UNKNOWN, and one that fails on what was measured reads FAIL. A marker delivered to another editor but never found fails judgments 2 and 3: an editor read an edit the store never held. A marker neither found nor delivered measures neither judgment; the cell counts it after the verdict. A judgment with nothing measured (no parts served, no paired marker, no delivery) reads UNKNOWN.\n",
		holdLimitText(holdPartP95Ms), holdLimitText(holdPartP99Ms), holdLimitText(holdPartP95Ms), holdLimitText(holdPartP99Ms),
		holdLimitText(holdDeliveryP95Ms), holdLimitText(holdDeliveryP99Ms), holdLimitText(holdStoreWaitMs),
		num(100*holdMinSentShare, 0)+"%", num(holdMinPairedMarkers, 0))
	columns := []string{"step", "editors sent of target",
		fmt.Sprintf("1: hold's own part p95 ≤ %s, p99 ≤ %s", num(holdPartP95Ms, 0), holdLimitText(holdPartP99Ms)),
		fmt.Sprintf("2: delivery − own store wait p95 ≤ %s, p99 ≤ %s", num(holdPartP95Ms, 0), holdLimitText(holdPartP99Ms)),
		fmt.Sprintf("3: delivery p95 ≤ %s, p99 ≤ %s, longest store wait < %s",
			holdLimitText(holdDeliveryP95Ms), holdLimitText(holdDeliveryP99Ms), holdLimitText(holdStoreWaitMs))}
	md.header(columns...)
	for _, s := range steps {
		e := s.sum.Editors
		if e == nil {
			continue
		}
		share := 0.0
		if e.TargetPerS > 0 {
			share = e.SentPerS / e.TargetPerS
		}
		sent := num(100*share, 0) + "%"
		// A floor only keeps a judgment from passing (holdCheckTable): the editors' rate holds for
		// every judgment of the step, and floors names the judgment's own.
		short := share < holdMinSentShare
		verdict := func(pass bool, detail string, floors ...string) string {
			if short {
				floors = append([]string{"editors sent " + sent + " of target"}, floors...)
			}
			switch {
			case pass && len(floors) > 0:
				return "UNKNOWN (" + strings.Join(floors, "; ") + ")"
			case pass:
				return "PASS (" + detail + ")"
			case short:
				return "FAIL (" + detail + "; editors sent " + sent + ")"
			}
			return "FAIL (" + detail + ")"
		}
		own := "UNKNOWN (no parts served)"
		if parts := s.holdMs(); parts != nil {
			released := parts["released"]
			if holdCount(released) == 0 {
				own = "UNKNOWN (no message held)"
			} else {
				p95, p99 := holdQuantile(released, 0.95), holdQuantile(released, 0.99)
				own = verdict(p95 <= holdPartP95Ms && p99 <= holdPartP99Ms, "≤ "+holdBoundText(p95)+" / ≤ "+holdBoundText(p99))
			}
		}
		failed, unfound, neither := markerCheck(e)
		relative := "UNKNOWN (no paired markers)"
		if over, paired := e.DeliveryOverStoreMs, e.PairedMarkers; paired > 0 {
			floors := slices.Clone(unfound)
			if paired < holdMinPairedMarkers {
				floors = append(floors, num(float64(paired), 0)+" paired markers")
			}
			// A summary.json written before stats held a p95 has none for it: what was measured
			// can still fail the judgment, but it cannot pass.
			if over.noP95 {
				floors = append(floors, "p95 not recorded")
			}
			relative = verdict((over.noP95 || over.P95 <= holdPartP95Ms) && over.P99 <= holdPartP99Ms && failed == "", num(over.measuredP95(), 0)+" / "+num(over.P99, 0)+" ("+num(float64(paired), 0)+")"+failed, floors...)
		} else if failed != "" {
			relative = verdict(false, "no paired markers"+failed)
		}
		relative += neither
		relayPass := (e.RelayMs.noP95 || e.RelayMs.P95 <= holdDeliveryP95Ms) && e.RelayMs.P99 <= holdDeliveryP99Ms
		relay := num(e.RelayMs.measuredP95(), 0) + " / " + num(e.RelayMs.P99, 0)
		var relayFloor []string
		if e.RelayMs.noP95 {
			relayFloor = []string{"delivery p95 not recorded"}
		}
		var absolute string
		switch {
		case e.RelayMs.N == 0:
			// The delivery limits are unmeasured, but a store wait at or past holdStoreWaitMs fails
			// the judgment on its own.
			absolute = "UNKNOWN (no delivery measured)"
			if e.MarkersFound > 0 && e.DurableMs.Max >= holdStoreWaitMs {
				absolute = verdict(false, "no delivery measured, store max "+num(e.DurableMs.Max, 0))
			}
		case e.MarkersFound == 0:
			absolute = verdict(relayPass && failed == "", relay+", store not measured"+failed, append([]string{"no store wait measured"}, relayFloor...)...)
		default:
			absolute = verdict(relayPass && e.DurableMs.Max < holdStoreWaitMs && failed == "", relay+", store max "+num(e.DurableMs.Max, 0)+failed, append(slices.Clone(unfound), relayFloor...)...)
		}
		absolute += neither
		md.row(s.label(), sent, own, relative, absolute)
	}
}

// markerCheck reads, for judgments 2 and 3, the markers the probe never found by their delivery
// (editorsSummary.MarkerDeliveries). failed is "; <n> markers delivered, never stored" when an
// editor received one: an editor received an edit Postgres never stored, and both judgments fail.
// unfound floors them for markers whose delivery cannot be told, and for markers not found that
// the summary gives no delivery (one written before deliveries were recorded). neither is ", <n>
// markers neither stored nor delivered": such a marker measures no delivery beyond the store and
// floors nothing, and the cell prints its count. Each is empty when it counts nothing.
func markerCheck(e *editorsSummary) (failed string, unfound []string, neither string) {
	markers := func(n int) string {
		if n == 1 {
			return "1 marker"
		}
		return num(float64(n), 0) + " markers"
	}
	if n := e.MarkersDeliveredNotFound; n > 0 {
		failed = "; " + markers(n) + " delivered, never stored"
	}
	if n := e.MarkersDeliveryUnknownNotFound; n > 0 {
		unfound = append(unfound, markers(n)+" not found, delivery not told")
	}
	told := e.MarkersDeliveredNotFound + e.MarkersDeliveryUnknownNotFound + e.MarkersNeitherStoredNorDelivered
	if n := e.Markers - e.MarkersFound - told; n > 0 {
		unfound = append(unfound, num(float64(n), 0)+" of "+num(float64(e.Markers), 0)+" markers not found, delivery not recorded")
	}
	if n := e.MarkersNeitherStoredNorDelivered; n > 0 {
		neither = ", " + markers(n) + " neither stored nor delivered"
	}
	return failed, unfound, neither
}
