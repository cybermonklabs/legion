// Package gibtime counts a bucket's storage over a window as GiB-time, as Google prorates it: each
// generation of each object counts from its write, or the window's start, to its overwrite, its
// deletion or the window's end (https://cloud.google.com/storage/pricing#data-storage).
//
// It reads three things: the objects the bucket held at the window's start (a listing), the
// writes of the window (the upload jobs' write records: each generation written, with its time
// and customTime; a later record of the same generation moves its customTime), and the objects
// it held at the window's end (a listing). A generation that the end listing lacks and that no
// later generation replaced was deleted inside the window, at a time no listing gives. Where a
// lifecycle rule on its prefix (daysSinceCustomTime) explains it, it counts as a range: its low end
// runs to the time the rule made it eligible, its high end to the window's end, since Google
// charges until the deletion (https://cloud.google.com/storage/docs/lifecycle, "Cost
// considerations"). Where no rule explains it, its low end is its write.
//
// The replay (tools/bazelci/cmd/bazel-replay) hands it its simulated writes in place of the
// write records, with no listing at the start and every written object at the end; the cost
// reading after the cut-over hands it the upload jobs' records and the bucket's two listings.
package gibtime

import (
	"cmp"
	"slices"
	"strings"
	"time"
)

// Object is one generation of an object, as a listing or a write record gives it.
type Object struct {
	Name        string    `json:"name"`
	Generation  int64     `json:"generation"`
	Size        int64     `json:"size"`
	TimeCreated time.Time `json:"time_created"`
	CustomTime  time.Time `json:"custom_time"`
}

// Rule is a lifecycle rule: delete the objects under Prefix this many days after their customTime.
// Prefix is matched against the start of the whole object name; an object with no customTime
// matches no rule.
type Rule struct {
	Prefix              string `json:"prefix"`
	DaysSinceCustomTime int    `json:"days_since_custom_time"`
}

// Reading is a window's storage in GiB-hours, at the low and the high end of the ranges.
type Reading struct {
	LowGiBHours, HighGiBHours float64
	// Ranged counts the generations a lifecycle rule deleted inside the window; Unexplained,
	// those deleted inside it that no rule explains.
	Ranged, Unexplained int
	// Objects counts the generations that the window holds.
	Objects int
}

const gib = float64(1 << 30)

// Compute reads the window [start, end).
func Compute(start, end time.Time, startListing, writes, endListing []Object, rules []Rule) Reading {
	type id struct {
		name string
		gen  int64
	}
	gens := map[id]Object{}
	for _, list := range [][]Object{startListing, writes} {
		for _, o := range list {
			k := id{o.Name, o.Generation}
			if old, ok := gens[k]; ok {
				// A later record of a generation moves its customTime.
				if o.CustomTime.After(old.CustomTime) {
					old.CustomTime = o.CustomTime
				}
				gens[k] = old
				continue
			}
			gens[k] = o
		}
	}
	atEnd := map[id]bool{}
	for _, o := range endListing {
		atEnd[id{o.Name, o.Generation}] = true
	}
	byName := map[string][]Object{}
	for _, o := range gens {
		byName[o.Name] = append(byName[o.Name], o)
	}
	var r Reading
	for _, list := range byName {
		slices.SortFunc(list, func(a, b Object) int {
			return cmp.Or(a.TimeCreated.Compare(b.TimeCreated), cmp.Compare(a.Generation, b.Generation))
		})
		for i, o := range list {
			from := o.TimeCreated
			if from.Before(start) {
				from = start
			}
			if !from.Before(end) {
				continue
			}
			low, high := end, end
			switch {
			case i+1 < len(list) && list[i+1].TimeCreated.Before(end):
				// Overwritten by the next generation.
				low, high = list[i+1].TimeCreated, list[i+1].TimeCreated
			case atEnd[id{o.Name, o.Generation}]:
			default:
				if eligible, ok := eligibleAt(o, rules); ok {
					low = clamp(eligible, from, end)
					r.Ranged++
				} else {
					low = from
					r.Unexplained++
				}
			}
			if !low.After(start) && !high.After(start) {
				continue
			}
			r.Objects++
			size := float64(o.Size) / gib
			r.LowGiBHours += size * max(low.Sub(from), 0).Hours()
			r.HighGiBHours += size * max(high.Sub(from), 0).Hours()
		}
	}
	return r
}

// eligibleAt is when the first rule whose prefix holds o makes it eligible for deletion.
func eligibleAt(o Object, rules []Rule) (time.Time, bool) {
	if o.CustomTime.IsZero() {
		return time.Time{}, false
	}
	for _, rule := range rules {
		if strings.HasPrefix(o.Name, rule.Prefix) {
			return o.CustomTime.Add(time.Duration(rule.DaysSinceCustomTime) * 24 * time.Hour), true
		}
	}
	return time.Time{}, false
}

// clamp is t held within [lo, hi].
func clamp(t, lo, hi time.Time) time.Time {
	switch {
	case t.Before(lo):
		return lo
	case t.After(hi):
		return hi
	}
	return t
}
