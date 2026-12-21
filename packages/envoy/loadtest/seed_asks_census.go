package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"time"
)

var askCensusPopulations = []string{
	"issue_asks", "document_asks", "ask_replies", "ask_rewordings", "ask_answers", "ask_inbound_links",
	"thread_replies", "reader_threads_inbox", "reader_threads_unread", "reader_threads_dismissed",
	"comment_body_bytes", "ask_reply_body_bytes", "thread_body_bytes", "ask_question_bytes", "answer_text_bytes", "answer_bytes",
}

const largestReferenceCount = 20

var censusPercentiles = [...]int{10, 25, 50, 75, 90, 99}

type censusDistribution struct {
	Members  int `json:"members"`
	WithNone int `json:"with_none"`
	P10      int `json:"p10"`
	P25      int `json:"p25"`
	P50      int `json:"p50"`
	P75      int `json:"p75"`
	P90      int `json:"p90"`
	P99      int `json:"p99"`
	Max      int `json:"max"`
}

func (d censusDistribution) counts() [6]int {
	return [6]int{d.P10, d.P25, d.P50, d.P75, d.P90, d.P99}
}

type censusOpenAsks struct {
	Total    int `json:"total"`
	Human    int `json:"waiting_on_human"`
	Agent    int `json:"waiting_on_agent"`
	People   int `json:"people_waited_on"`
	Projects int `json:"projects"`
}

type censusLargestBytes struct {
	Ask     int `json:"ask"`
	Comment int `json:"comment_thread"`
	Issue   int `json:"issue_asks"`
	Inbox   int `json:"inbox"`
	Reader  int `json:"me_replies"`
}

type referenceKindCount struct {
	Kind  string `json:"kind"`
	Count int    `json:"count"`
}

type referenceCensusNode struct {
	Edges []referenceKindCount `json:"edges"`
}

func (n referenceCensusNode) total() int {
	var total int
	for _, e := range n.Edges {
		total += e.Count
	}
	return total
}

type referenceCensus struct {
	Ordinary censusDistribution    `json:"ordinary"`
	Largest  []referenceCensusNode `json:"largest"`
}

type asksCensus struct {
	Date        string                        `json:"date"`
	Populations map[string]censusDistribution `json:"populations"`
	Open        censusOpenAsks                `json:"open_asks"`
	Largest     censusLargestBytes            `json:"largest_answer_bytes"`
	References  *referenceCensus              `json:"references"`
}

// censusValue decodes the counts-only format. Every declared field is required (including
// numeric zeros), spelling is exact, and only the references field can be null, for planning
// before those measurements arrive. This is not a general-purpose JSON decoder.
func censusValue(raw json.RawMessage, dst reflect.Value, path string, allowUnmeasured bool) error {
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		if allowUnmeasured && path == "references" {
			return nil
		}
		return fmt.Errorf("%s: null is not a census value", path)
	}
	if dst.Kind() == reflect.Pointer {
		dst.Set(reflect.New(dst.Type().Elem()))
		dst = dst.Elem()
	}
	switch dst.Kind() {
	case reflect.Map, reflect.Struct:
		var keys map[string]json.RawMessage
		if err := json.Unmarshal(raw, &keys); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		read := func(key string, field reflect.Value) error {
			fieldPath := key
			if path != "" {
				fieldPath = path + "." + key
			}
			value, ok := keys[key]
			if !ok {
				return fmt.Errorf("%s: missing key", fieldPath)
			}
			delete(keys, key)
			return censusValue(value, field, fieldPath, allowUnmeasured)
		}
		if dst.Kind() == reflect.Map {
			dst.Set(reflect.MakeMapWithSize(dst.Type(), len(askCensusPopulations)))
			for _, key := range askCensusPopulations {
				value := reflect.New(dst.Type().Elem()).Elem()
				if err := read(key, value); err != nil {
					return err
				}
				dst.SetMapIndex(reflect.ValueOf(key), value)
			}
		} else {
			for i := range dst.NumField() {
				if err := read(dst.Type().Field(i).Tag.Get("json"), dst.Field(i)); err != nil {
					return err
				}
			}
		}
		if len(keys) != 0 {
			return fmt.Errorf("%s: unknown key %q", path, slices.Sorted(maps.Keys(keys))[0])
		}
	case reflect.Slice:
		var values []json.RawMessage
		if err := json.Unmarshal(raw, &values); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		dst.Set(reflect.MakeSlice(dst.Type(), len(values), len(values)))
		for i, value := range values {
			if err := censusValue(value, dst.Index(i), fmt.Sprintf("%s[%d]", path, i), allowUnmeasured); err != nil {
				return err
			}
		}
	default:
		if err := json.Unmarshal(raw, dst.Addr().Interface()); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		if dst.Kind() == reflect.Int && dst.Int() < 0 {
			return fmt.Errorf("%s: count cannot be negative", path)
		}
	}
	return nil
}

func decodeAsksCensus(body []byte, allowUnmeasured bool) (asksCensus, error) {
	var c asksCensus
	if err := censusValue(body, reflect.ValueOf(&c).Elem(), "", allowUnmeasured); err != nil {
		return c, err
	}
	if _, err := time.Parse(time.DateOnly, c.Date); err != nil {
		return c, fmt.Errorf("date: %w", err)
	}
	for _, population := range askCensusPopulations {
		if err := c.Populations[population].validate(); err != nil {
			return c, fmt.Errorf("%s: %w", population, err)
		}
	}
	if c.Open.Human+c.Open.Agent != c.Open.Total {
		return c, fmt.Errorf("open_asks: waiting_on_human plus waiting_on_agent must equal total")
	}
	b := c.Largest
	if min(b.Ask, b.Comment, b.Issue, b.Inbox, b.Reader) <= 0 {
		return c, fmt.Errorf("largest_answer_bytes: each answer must have a positive size")
	}
	if refs := c.References; refs != nil {
		if err := refs.Ordinary.validate(); err != nil {
			return c, fmt.Errorf("references.ordinary: %w", err)
		}
		if len(refs.Largest) != largestReferenceCount {
			return c, fmt.Errorf("references.largest: got %d nodes, want %d", len(refs.Largest), largestReferenceCount)
		}
		var previous int
		for i, node := range refs.Largest {
			seen := make(map[string]bool, len(node.Edges))
			for _, edge := range node.Edges {
				if edge.Kind == "" || edge.Count <= 0 || seen[edge.Kind] {
					return c, fmt.Errorf("references.largest[%d]: invalid or repeated kind %q", i, edge.Kind)
				}
				seen[edge.Kind] = true
			}
			total := node.total()
			if total <= 0 || (i == 0 && total < refs.Ordinary.Max) || (i > 0 && total > previous) {
				return c, fmt.Errorf("references.largest[%d]: count %d is inconsistent with falling totals and ordinary max %d", i, total, refs.Ordinary.Max)
			}
			previous = total
		}
	}
	return c, nil
}

func rankAt(pct, n int) int { return (pct*n + 99) / 100 }

// censusDistributionOf summarizes a population in ascending rank order.
func censusDistributionOf(sorted []int) censusDistribution {
	n := len(sorted)
	if n == 0 {
		return censusDistribution{}
	}
	at := func(pct int) int { return sorted[rankAt(pct, n)-1] }
	without := 0
	for without < n && sorted[without] == 0 {
		without++
	}
	return censusDistribution{Members: n, WithNone: without, P10: at(10), P25: at(25), P50: at(50),
		P75: at(75), P90: at(90), P99: at(99), Max: sorted[n-1]}
}

func (d censusDistribution) validate() error {
	if d.Members == 0 || d.WithNone > d.Members {
		return fmt.Errorf("invalid members/with_none")
	}
	previous := 0
	for i, count := range d.counts() {
		q := censusPercentiles[i]
		if count < previous || count > d.Max || (count == 0) != (rankAt(q, d.Members) <= d.WithNone) {
			return fmt.Errorf("p%d=%d is inconsistent with the ordered counts or with_none", q, count)
		}
		previous = count
	}
	if (d.Max == 0) != (d.WithNone == d.Members) {
		return fmt.Errorf("max is inconsistent with with_none")
	}
	return nil
}

// censusRanks anchors the quantiles on nearest ranks and interpolates by integer division.
// Anchor rank zero's end separately so rounding the interpolation never invents extra zeros.
func censusRanks(d censusDistribution, n int) ([]int, error) {
	if n == 0 {
		return nil, nil
	}
	type point struct{ rank, count int }
	var points [len(censusPercentiles) + 3]point
	var used int
	add := func(rank, count int) error {
		if used > 0 && points[used-1].rank == rank {
			if points[used-1].count != count {
				return fmt.Errorf("rank %d of %d needs both %d and %d", rank, n, points[used-1].count, count)
			}
			return nil
		}
		points[used] = point{rank, count}
		used++
		return nil
	}
	zeros := (n*d.WithNone + d.Members/2) / d.Members
	// A rounded share can be at most half a rank from a zero quantile after scaling.
	// Pin its side of the boundary first, to keep the exact observed quantiles.
	for i, count := range d.counts() {
		rank := rankAt(censusPercentiles[i], n)
		if count == 0 {
			zeros = max(zeros, rank)
		} else {
			zeros = min(zeros, rank-1)
		}
	}
	if d.Max > 0 {
		zeros = min(zeros, n-1)
	}
	if zeros > 0 {
		_ = add(zeros, 0)
	}
	start := zeros + 1
	if start <= n {
		first := 1
		if start == n {
			first = d.Max
		}
		for i, count := range d.counts() {
			if rankAt(censusPercentiles[i], n) == start {
				first = count
				break
			}
		}
		_ = add(start, first)
	}
	for i, count := range d.counts() {
		rank := rankAt(censusPercentiles[i], n)
		if count == 0 && rank <= zeros {
			continue
		}
		if err := add(rank, count); err != nil {
			return nil, err
		}
	}
	if err := add(n, d.Max); err != nil {
		return nil, err
	}
	out := make([]int, n)
	for i := range used - 1 {
		l, r := points[i], points[i+1]
		if l.rank > r.rank {
			return nil, fmt.Errorf("rank %d is past rank %d", l.rank, r.rank)
		}
		for i := range r.rank - l.rank {
			out[l.rank+i-1] = l.count + i*(r.count-l.count)/(r.rank-l.rank)
		}
	}
	out[n-1] = d.Max
	return out, nil
}
