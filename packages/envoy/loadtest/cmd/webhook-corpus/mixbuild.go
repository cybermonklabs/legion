package main

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// promAnswer is the Prometheus HTTP API's answer to an instant query.
type promAnswer struct {
	Status string `json:"status"`
	Data   struct {
		ResultType string `json:"resultType"`
		Result     []struct {
			Metric map[string]string `json:"metric"`
			Value  []json.RawMessage `json:"value"`
		} `json:"result"`
	} `json:"data"`
}

// seriesText writes a series' labels as Prometheus writes them, sorted.
func seriesText(labels map[string]string) string {
	var parts []string
	for _, name := range slices.Sorted(maps.Keys(labels)) {
		parts = append(parts, fmt.Sprintf("%s=%q", name, labels[name]))
	}
	return "{" + strings.Join(parts, ", ") + "}"
}

// buildMix makes a mix file from a traffic read: one instant query's answer, a vector, of
//
//	sum by (route, event, action, hook) (increase(envoy_webhook_deliveries_total[<span>]))
//	or
//	sum by (route, le) (increase(envoy_webhook_body_bytes_bucket[<span>]))
//
// A sample with an le label is a route's body-size bucket; any other is a delivery count. Hooks
// are summed, and event and action keep the listener's metric labels, including action none.
// GitHub pairs the listener counted as other or with no upstream schema, and Slack kinds with
// no generator body, are excluded with their share of the original read; retained shares are
// normalized over retained deliveries. A route's histogram holds all its deliveries, excluded
// pairs' included, since its buckets carry no event or action. Deliveries above a route's largest
// finite bound are counted at that bound.
func buildMix(read []byte, readName, reading string) (*mixFile, error) {
	var answer promAnswer
	if err := json.Unmarshal(read, &answer); err != nil {
		return nil, fmt.Errorf("the read is not the Prometheus HTTP API's answer: %w", err)
	}
	if answer.Status != "success" || answer.Data.ResultType != "vector" {
		return nil, fmt.Errorf("the read's status is %q and its result type %q, not success and vector", answer.Status, answer.Data.ResultType)
	}
	type routeLE struct {
		route string
		le    float64
	}
	counts := map[pairKey]float64{}
	excluded := map[pairKey]float64{}
	reasons := map[pairKey]string{}
	deliveries := map[string]float64{}
	buckets := map[routeLE]float64{}
	inf := map[string]float64{}
	hooks := map[string]bool{}
	var problems []string
	evaluated := 0.0
	// Count totals in input order so fractional sums are reproducible.
	total, originalTotal := 0.0, 0.0
	for _, sample := range answer.Data.Result {
		labels := sample.Metric
		route, event := labels["route"], labels["event"]
		le, isBucket := labels["le"]
		action, hasAction := labels["action"]
		if route == "" {
			problems = append(problems, fmt.Sprintf(`series %s: no "route" label`, seriesText(labels)))
			continue
		}
		if !slices.Contains(routes, route) {
			problems = append(problems, fmt.Sprintf("series %s: the generator makes deliveries of %v alone", seriesText(labels), routes))
			continue
		}
		if isBucket {
			if len(labels) != 2 {
				problems = append(problems, fmt.Sprintf("series %s: a body-size bucket must carry exactly route and le labels", seriesText(labels)))
				continue
			}
		} else {
			if event == "" {
				problems = append(problems, fmt.Sprintf(`series %s: no "event" label`, seriesText(labels)))
				continue
			}
			if _, ok := labels["hook"]; !ok {
				problems = append(problems, fmt.Sprintf(`series %s: no "hook" label`, seriesText(labels)))
				continue
			}
			if !hasAction {
				problems = append(problems, fmt.Sprintf(`series %s: no "action" label, which every delivery series must carry for the mix's shares by action`, seriesText(labels)))
				continue
			}
		}
		if len(sample.Value) != 2 {
			problems = append(problems, fmt.Sprintf("series %s: its value is no [time, value] pair", seriesText(labels)))
			continue
		}
		var at float64
		var text string
		if json.Unmarshal(sample.Value[0], &at) != nil || json.Unmarshal(sample.Value[1], &text) != nil {
			problems = append(problems, fmt.Sprintf("series %s: its value is no [time, value] pair", seriesText(labels)))
			continue
		}
		v, err := strconv.ParseFloat(text, 64)
		if err != nil || v < 0 || math.IsNaN(v) || math.IsInf(v, 0) {
			problems = append(problems, fmt.Sprintf("series %s: the value %q is no count", seriesText(labels), text))
			continue
		}
		evaluated = max(evaluated, at)
		if isBucket {
			bound, err := strconv.ParseFloat(le, 64)
			if err != nil || bound <= 0 || math.IsNaN(bound) {
				problems = append(problems, fmt.Sprintf("series %s: the bound %q is no size", seriesText(labels), le))
				continue
			}
			if math.IsInf(bound, 1) {
				inf[route] += v
			} else {
				buckets[routeLE{route, bound}] += v
			}
			continue
		}
		// The listener serves a zero-valued cell for each action of an event that had a delivery,
		// Slack's other included, though it counts each Slack delivery with the action none.
		if v == 0 {
			continue
		}
		key := pairKey{route, event, action}
		if err := checkLabels(key, false); err != nil {
			problems = append(problems, fmt.Sprintf("series %s: %v", seriesText(labels), err))
			continue
		}
		reason := ""
		switch {
		case route == "github" && action == "other":
			reason = "outside the listener's action list"
		case route == "github" && !hasUpstreamSchema(event, action):
			reason = "no schema at octokit/webhooks " + octokitCommit
		case route == "slack" && slackBodies[event] == "":
			reason = "no generator body of Slack kind " + event
		}
		if reason != "" {
			excluded[key] += v
			reasons[key] = reason
		} else {
			counts[key] += v
			total += v
		}
		originalTotal += v
		deliveries[route] += v
		hooks[route+" "+labels["hook"]] = true
	}
	if len(problems) > 0 {
		slices.Sort(problems)
		return nil, &refusal{slices.Compact(problems)}
	}
	if total == 0 {
		return nil, errors.New("the read counts no retained delivery")
	}

	mix := &mixFile{
		Reading: reading,
		About: []string{
			fmt.Sprintf("Built by webhook-corpus mix from the traffic read %s (sha256 %s), evaluated at %s: %d series, %s deliveries of %d pairs under %d hooks, summed over the hooks.",
				filepath.Base(readName), sha256Hex(read), time.Unix(int64(evaluated), 0).UTC().Format(time.RFC3339), len(answer.Data.Result), strconv.FormatFloat(originalTotal, 'f', -1, 64), len(counts)+len(excluded), len(hooks)),
			"A retained pair's share is its count over all retained pairs. Each excluded pair's share is of the original read. Each route's histogram includes all its deliveries, including excluded pairs: route-only buckets cannot separate them. Deliveries above its largest finite bound are counted at that bound.",
		},
	}
	for key, n := range excluded {
		mix.Excluded = append(mix.Excluded, excludedPair{
			Route: key.Route, Event: key.Event, Action: key.Action, Share: n / originalTotal,
			Reason: reasons[key],
		})
	}
	slices.SortFunc(mix.Excluded, func(a, b excludedPair) int {
		return comparePairs(pairKey{a.Route, a.Event, a.Action}, pairKey{b.Route, b.Event, b.Action})
	})
	for _, route := range routes {
		if deliveries[route] == 0 {
			continue
		}
		var bounds []float64
		for k := range buckets {
			if k.route == route {
				bounds = append(bounds, k.le)
			}
		}
		if len(bounds) == 0 {
			return nil, fmt.Errorf("route %s: the read holds no finite bucket", route)
		}
		if inf[route] == 0 {
			return nil, fmt.Errorf("route %s: the read holds no positive +Inf bucket count", route)
		}
		slices.Sort(bounds)
		r := mixRoute{Route: route}
		prev := 0.0
		for _, le := range bounds {
			n := buckets[routeLE{route, le}]
			if n < prev || n > inf[route] {
				return nil, fmt.Errorf("route %s: the bucket le=%v counts %v, below the bucket before it or above +Inf", route, le, n)
			}
			r.BodyBytes = append(r.BodyBytes, bucket{LE: le, Share: n / inf[route]})
			prev = n
		}
		r.BodyBytes[len(r.BodyBytes)-1].Share = 1
		mix.Routes = append(mix.Routes, r)
	}
	for key, n := range counts {
		mix.Pairs = append(mix.Pairs, mixPair{Route: key.Route, Event: key.Event, Action: key.Action, Share: n / total})
	}
	slices.SortFunc(mix.Pairs, func(a, b mixPair) int {
		return cmp.Or(cmp.Compare(b.Share, a.Share), comparePairs(pairKey{a.Route, a.Event, a.Action}, pairKey{b.Route, b.Event, b.Action}))
	})
	if err := mix.check(); err != nil {
		return nil, err
	}
	return mix, nil
}

// encodeMix is a mix file's text.
func encodeMix(mix *mixFile) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(mix); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
