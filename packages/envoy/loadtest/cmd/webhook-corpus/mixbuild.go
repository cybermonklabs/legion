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

// actionless are the events GitHub and Slack send with no action, whose series carry none.
var actionless = map[string][]string{
	"github": {"push", "create", "delete", "fork", "gollum", "ping", "public", "status"},
	"slack":  {"url_verification"},
}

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

// buildMix makes a mix file from a traffic read: the answer of
//
//	sum by (route, event, action, hook, le) (increase(<the webhook body-size histogram>_bucket[<span>]))
//
// over the listener's webhook delivery series. Pairs without an upstream schema are excluded
// with their share of the original read. Retained pair shares and route histograms are normalized
// from retained counts alone. Deliveries above a route's largest finite bound are counted at
// that bound. A series of an event with an action must carry the action label.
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
	buckets := map[routeLE]float64{}
	inf := map[string]float64{}
	hooks := map[string]bool{}
	var problems []string
	evaluated := 0.0
	for _, sample := range answer.Data.Result {
		labels := sample.Metric
		route, event, le := labels["route"], labels["event"], labels["le"]
		action, hasAction := labels["action"]
		switch {
		case route == "" || event == "" || le == "":
			problems = append(problems, fmt.Sprintf("series %s: no route, event or le label", seriesText(labels)))
			continue
		case !slices.Contains(routes, route):
			problems = append(problems, fmt.Sprintf("series %s: the generator makes deliveries of %v alone", seriesText(labels), routes))
			continue
		case !hasAction && !slices.Contains(actionless[route], event):
			problems = append(problems, fmt.Sprintf(`series %s: no "action" label, which every series of an event with an action must carry for the mix's shares by action`, seriesText(labels)))
			continue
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
		hooks[route+" "+labels["hook"]] = true
		key := pairKey{route, event, action}
		drop := route == "github" && !hasUpstreamSchema(event, action)
		if le == "+Inf" {
			if drop {
				excluded[key] += v
			} else {
				counts[key] += v
				inf[route] += v
			}
			continue
		}
		bound, err := strconv.ParseFloat(le, 64)
		if err != nil || bound <= 0 {
			problems = append(problems, fmt.Sprintf("series %s: the bound %q is no size", seriesText(labels), le))
			continue
		}
		if !drop {
			buckets[routeLE{route, bound}] += v
		}
	}
	if len(problems) > 0 {
		slices.Sort(problems)
		return nil, &refusal{slices.Compact(problems)}
	}
	total := 0.0
	for _, n := range inf {
		total += n
	}
	originalTotal := total
	for _, n := range excluded {
		originalTotal += n
	}
	if total == 0 {
		return nil, errors.New("the read counts no retained delivery with an upstream schema")
	}

	mix := &mixFile{
		Reading: reading,
		About: []string{
			fmt.Sprintf("Built by webhook-corpus mix from the traffic read %s (sha256 %s), evaluated at %s: %d series, %.0f deliveries of %d pairs under %d hooks, summed over the hooks.",
				filepath.Base(readName), sha256Hex(read), time.Unix(int64(evaluated), 0).UTC().Format(time.RFC3339), len(answer.Data.Result), originalTotal, len(counts)+len(excluded), len(hooks)),
			"A retained pair's share is its count over all retained pairs. A bucket's share uses only retained deliveries on its route; deliveries above its largest finite bound are counted at that bound. Each excluded pair's share is of the original read.",
		},
	}
	for key, n := range excluded {
		mix.Excluded = append(mix.Excluded, excludedPair{
			Route: key.Route, Event: key.Event, Action: key.Action, Share: n / originalTotal,
			Reason: "no schema at octokit/webhooks " + octokitCommit,
		})
	}
	slices.SortFunc(mix.Excluded, func(a, b excludedPair) int {
		return comparePairs(pairKey{a.Route, a.Event, a.Action}, pairKey{b.Route, b.Event, b.Action})
	})
	for _, route := range routes {
		if inf[route] == 0 {
			continue
		}
		var bounds []float64
		for k := range buckets {
			if k.route == route {
				bounds = append(bounds, k.le)
			}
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
		if len(r.BodyBytes) == 0 {
			return nil, fmt.Errorf("route %s: the read holds no finite bucket", route)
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
