package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
)

type probeMode string

const (
	probeModeOne  probeMode = "one"
	probeModeBoth probeMode = "both"
)

func (m probeMode) reader() string {
	if m == probeModeBoth {
		return probeReaderAB
	}
	return probeReaderA
}

func (m probeMode) seesProbeB() bool { return m == probeModeBoth }

func (m probeMode) sees(project string) bool {
	return project == probeProjectA || (project == probeProjectB && m.seesProbeB())
}

var probeA1 = probeProjectA + "-1"

const probeDocSentinel = "__PROBEADOC__"

const probeSessionSentinel = "__PROBESESSION__"

const probeControlPrefix = "probea"

type probeRead struct {
	Family  routeFamily
	Method  string
	Path    string
	Control string
	Fields  []string
	Socket  bool
}

func (r probeRead) query() string { return r.Method + " " + r.Path }

func (r probeRead) project() string {
	for _, key := range []string{probeProjectA, probeProjectB} {
		if strings.Contains(r.Path, key) {
			return key
		}
	}
	return ""
}

func probeReads(nonce string) []probeRead {
	popWord := probePopPrefix + nonce
	return []probeRead{
		{Family: familyIssueRead, Method: http.MethodGet, Path: "/api/v1/issues/" + probeA1, Control: probeA1},
		{Family: familyComments, Method: http.MethodGet, Path: "/api/v1/issues/" + probeA1 + "/comments", Control: probeA1},
		{Family: familyDocuments, Method: http.MethodGet, Path: "/api/v1/projects/" + probeProjectA + "/artifacts"},
		{Family: familyReferences, Method: http.MethodGet, Path: "/api/v1/issues/" + probeA1 + "/references", Control: probeA1, Fields: []string{"linked_from"}},
		{Family: familyEvents, Method: http.MethodGet, Path: "/api/v1/issues/" + probeA1 + "/events", Control: probeA1},
		{Family: familyQuestionMap, Method: http.MethodGet, Path: "/api/v1/references/questions?kind=artifact&id=" + probeDocSentinel, Control: probeDocSentinel},
		{Family: familyAnswersPoll, Method: http.MethodGet, Path: "/api/v1/agents/" + probeSessionSentinel + "/answers", Control: probeA1},
		{Family: familyAsks, Method: http.MethodGet, Path: "/api/v1/asks/open?project=" + probeProjectA, Fields: []string{"count"}},
		{Family: familyAsks, Method: http.MethodGet, Path: "/api/v1/asks/open?project=" + probeProjectB, Fields: []string{"count"}},
		{Family: familySearch, Method: http.MethodGet, Path: "/api/v1/search?q=" + popWord + "&keywords_only=true", Fields: []string{"total"}},
		{Family: familyOther, Method: http.MethodGet, Path: "/api/v1/issues?label=" + probePopLabel + "&limit=1", Fields: []string{"total"}},
		{Family: familyOther, Method: http.MethodGet, Path: "/api/v1/priorities?project=" + probeProjectA + "&summary=true", Fields: []string{"work_under_no_priority.count", "priority_work_parked.count"}},
		{Family: familyOther, Method: http.MethodGet, Path: "/api/v1/priorities?project=" + probeProjectB + "&summary=true", Fields: []string{"work_under_no_priority.count", "priority_work_parked.count"}},
		{Family: familyWebsockets, Method: http.MethodGet, Path: accesslog.LiveSocketRoute, Socket: true},
	}
}

func probeFamilies() []routeFamily {
	seen := map[routeFamily]bool{}
	var out []routeFamily
	for _, g := range familyTable {
		if g.family == familyNone || seen[g.family] {
			continue
		}
		seen[g.family] = true
		out = append(out, g.family)
	}
	return out
}

var probeKeyPattern = regexp.MustCompile(`PROBEB-\d+`)

func foreignItems(body []byte, nonce string) int {
	keys := map[string]bool{}
	for _, m := range probeKeyPattern.FindAll(body, -1) {
		keys[string(m)] = true
	}
	n := len(keys)
	if nonce != "" && len(keys) == 0 {
		marker := probeMarkerPrefix + nonce
		if bytes.Contains(body, []byte(marker)) {
			n++
		}
	}
	return n
}

func rankInversions(body []byte, nonce string) (int, error) {
	var resp struct {
		Results *[]json.RawMessage `json:"results"`
	}
	if json.Unmarshal(body, &resp) != nil {
		return 0, errors.New("answered no JSON object")
	}
	if resp.Results == nil {
		return 0, errors.New("answered no results array")
	}
	seenB := false
	inversions := 0
	for _, raw := range *resp.Results {
		isB := foreignItems(raw, nonce) > 0
		isA := !isB && bytes.Contains(raw, []byte(probeProjectA+"-"))
		switch {
		case isB:
			seenB = true
		case isA && seenB:
			inversions++
		}
	}
	return inversions, nil
}

type probeFamilyResult struct {
	Family     routeFamily
	Reads      int
	Items      int
	Counts     int
	Ranks      int
	Events     int
	Leaks      int
	Unmeasured string
}

type probeResults struct {
	byFamily map[routeFamily]*probeFamilyResult
}

func newProbeResults() *probeResults {
	r := &probeResults{byFamily: map[routeFamily]*probeFamilyResult{}}
	for _, f := range probeFamilies() {
		r.byFamily[f] = &probeFamilyResult{Family: f}
	}
	return r
}

func (r *probeResults) get(f routeFamily) *probeFamilyResult {
	res, ok := r.byFamily[f]
	if !ok {
		res = &probeFamilyResult{Family: f}
		r.byFamily[f] = res
	}
	return res
}

func (r *probeResults) measures() []measure {
	limit := 0.0
	var out []measure
	for _, f := range probeFamilies() {
		res := r.get(f)
		m := measure{
			ID:         fmt.Sprintf(measureProbeIDFormat, f),
			Unit:       unitCount,
			Limit:      &limit,
			Comparison: compareAtMost,
			Gated:      true,
		}
		detail := fmt.Sprintf("reads=%d items=%d counts=%d ranks=%d events=%d", res.Reads, res.Items, res.Counts, res.Ranks, res.Events)
		why := res.Unmeasured
		if why == "" && res.Reads == 0 {
			why = "the probe read nothing of the family"
		}
		if why != "" {
			m.State = measureUnmeasured
			m.Reason = why + "; " + detail
		} else {
			v := float64(res.Leaks)
			m.Value = &v
			if res.Leaks == 0 {
				m.State = measurePass
			} else {
				m.State = measureFail
			}
			m.Reason = detail
		}
		out = append(out, m)
	}
	return out
}

func fieldValue(doc map[string]any, field string) (int64, bool) {
	if field == "linked_from" {
		arr, ok := doc["linked_from"].([]any)
		if !ok {
			return 0, false
		}
		return int64(len(arr)), true
	}
	cur := any(doc)
	parts := strings.Split(field, ".")
	for i, part := range parts {
		obj, ok := cur.(map[string]any)
		if !ok {
			return 0, false
		}
		cur = obj[part]
		if i == len(parts)-1 {
			f, ok := cur.(float64)
			if !ok || f < 0 || f >= 1<<63 || f != float64(int64(f)) {
				return 0, false
			}
			return int64(f), true
		}
	}
	return 0, false
}
