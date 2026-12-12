package main

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
)

// A mix file: the share of deliveries by route, event and action, each route's body-size
// histogram, and the reading it was built from (README.md, "The mix file").
type mixFile struct {
	Provisional bool           `json:"provisional"`
	Reading     string         `json:"reading"`
	About       []string       `json:"about,omitempty"`
	Excluded    []excludedPair `json:"excluded_pairs,omitempty"`
	Routes      []mixRoute     `json:"routes"`
	Pairs       []mixPair      `json:"pairs"`
}

type mixRoute struct {
	Route     string   `json:"route"`
	BodyBytes []bucket `json:"body_bytes"`
}

// A bucket is a Prometheus histogram's: the share of the route's deliveries whose body is at
// most LE bytes. Between two bounds the sizes spread evenly, as histogram_quantile reads them.
type bucket struct {
	LE    float64 `json:"le"`
	Share float64 `json:"share"`
}

type mixPair struct {
	Route  string         `json:"route"`
	Event  string         `json:"event"`
	Action string         `json:"action"`
	Share  float64        `json:"share"`
	Basis  map[string]int `json:"basis,omitempty"`
}

// An excludedPair's share is of the original read, before retained pairs are normalized.
type excludedPair struct {
	Route  string  `json:"route"`
	Event  string  `json:"event"`
	Action string  `json:"action"`
	Share  float64 `json:"share"`
	Reason string  `json:"reason"`
}

type pairKey struct{ Route, Event, Action string }

func (k pairKey) String() string {
	return k.Route + "/" + k.Event + "/" + k.Action
}

func comparePairs(a, b pairKey) int {
	return cmp.Or(cmp.Compare(a.Route, b.Route), cmp.Compare(a.Event, b.Event), cmp.Compare(a.Action, b.Action))
}

// routes is what the generator makes a delivery of.
var routes = []string{"github", "slack"}

func parseMix(b []byte) (*mixFile, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	var mix mixFile
	if err := dec.Decode(&mix); err != nil {
		return nil, fmt.Errorf("the mix file: %w", err)
	}
	if err := mix.check(); err != nil {
		return nil, fmt.Errorf("the mix file: %w", err)
	}
	return &mix, nil
}

// check holds a mix to its form: a reading named, each route's histogram rising to 1, each
// pair once on a route of the mix with the listener's labels (checkLabels), each exclusion with
// them too, and the shares adding up to 1.
func (m *mixFile) check() error {
	if m.Reading == "" {
		return errors.New("it names no reading")
	}
	seen := map[string]bool{}
	for _, r := range m.Routes {
		if !slices.Contains(routes, r.Route) {
			return fmt.Errorf("route %q: the generator makes deliveries of %v alone", r.Route, routes)
		}
		if seen[r.Route] {
			return fmt.Errorf("route %q twice", r.Route)
		}
		seen[r.Route] = true
		if len(r.BodyBytes) == 0 {
			return fmt.Errorf("route %s: no body_bytes", r.Route)
		}
		prev := bucket{}
		for _, b := range r.BodyBytes {
			if b.LE <= prev.LE || b.Share < prev.Share || b.Share > 1 {
				return fmt.Errorf("route %s: the bucket %+v after %+v: bounds must rise and shares must not fall", r.Route, b, prev)
			}
			prev = b
		}
		if math.Abs(prev.Share-1) > 1e-9 {
			return fmt.Errorf("route %s: its last bucket's share is %v, not 1", r.Route, prev.Share)
		}
	}
	pairs := map[pairKey]bool{}
	total := 0.0
	for _, p := range m.Pairs {
		key := pairKey{p.Route, p.Event, p.Action}
		if err := checkLabels(key, true); err != nil {
			return err
		}
		if !seen[p.Route] {
			return fmt.Errorf("%s: the mix gives its route no histogram", key)
		}
		if pairs[key] || p.Event == "" || p.Share < 0 {
			return fmt.Errorf("%s: a pair twice, with no event, or with a share below 0", key)
		}
		pairs[key] = true
		total += p.Share
	}
	for _, p := range m.Excluded {
		if err := checkLabels(pairKey{p.Route, p.Event, p.Action}, false); err != nil {
			return fmt.Errorf("excluded %w", err)
		}
	}
	if math.Abs(total-1) > 1e-6 {
		return fmt.Errorf("the pairs' shares add up to %v, not 1", total)
	}
	return nil
}

// checkLabels holds a pair to the event and action labels the listener counts it under: the
// action none for an event with no action, and on Slack the kind message or mention with the
// action none. A retained Slack pair names a kind the generator has a body of (slackBodies); an
// excluded one may name a kind it has no body of.
func checkLabels(key pairKey, retained bool) error {
	switch {
	case key.Action == "":
		return fmt.Errorf("%s: an empty action is no listener label: an event with no action has the action none", key)
	case key.Route == "slack" && key.Action != "none":
		return fmt.Errorf("%s: the listener counts every Slack delivery with the action none", key)
	case key.Route == "slack" && retained && slackBodies[key.Event] == "":
		return fmt.Errorf("%s: a Slack event is the listener's kind, message or mention", key)
	}
	return nil
}

// targetQuantile is the histogram quantile of body index (zero-based) among count bodies.
// Each body targets the midpoint of its equal slice of the quantiles, (index+0.5)/count. For
// 2–99 bodies, the nearest-rank p50 and p99 positions target those quantiles instead; their
// midpoints can otherwise miss a sparse route's tail. A single body keeps its midpoint: it
// cannot represent two distinct quantiles.
func targetQuantile(index, count int) float64 {
	if count >= 2 && count < 100 {
		switch index {
		case (count - 1) / 2:
			return 0.5
		case count - 1:
			return 0.99
		}
	}
	return (float64(index) + 0.5) / float64(count)
}

// quantile is the body size at q of the route's histogram, as histogram_quantile reads it.
func (r mixRoute) quantile(q float64) float64 {
	prev := bucket{}
	for _, b := range r.BodyBytes {
		if b.Share >= q && b.Share > prev.Share {
			return prev.LE + (b.LE-prev.LE)*(q-prev.Share)/(b.Share-prev.Share)
		}
		prev = b
	}
	return prev.LE
}

// allocate splits n deliveries among the pairs by their shares, each its share's whole part and
// the rest to the largest remainders, the earlier pair first among equal ones, so each pair's
// count is its share of n within one delivery.
func (m *mixFile) allocate(n int) []int {
	counts := make([]int, len(m.Pairs))
	remainders := make([]int, len(m.Pairs))
	left := n
	for i, p := range m.Pairs {
		counts[i] = int(math.Floor(p.Share * float64(n)))
		left -= counts[i]
		remainders[i] = i
	}
	slices.SortStableFunc(remainders, func(a, b int) int {
		ra := m.Pairs[a].Share*float64(n) - float64(counts[a])
		rb := m.Pairs[b].Share*float64(n) - float64(counts[b])
		return cmp.Compare(rb, ra)
	})
	for i := 0; left > 0 && i < len(remainders); i++ {
		counts[remainders[i]]++
		left--
	}
	return counts
}
