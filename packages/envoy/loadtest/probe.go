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

// Part E: the access probe (dispatch://INFRA-7159's plan). During the measured window the probe
// reads every family of K2 (families.go) as a reader who may see one probe project and not the
// other: probe-a@probe.invalid (`-probe one`), a full member of PROBEA alone, or
// probe-ab@probe.invalid (`-probe both`), of both. The probe projects, their readers, the
// probe-pop population and the expected counts are built and committed by copy_probe.go into
// copy.json's probe block (K4); the probe reads that block for each count query's expected count
// per reader. For each family it counts the foreign items, counts, ranks and events it sees and
// reports a gated leak measure the judge reads (judge.go reads judgeInputJSON.Probe, a list of
// measure, from the step's probe.json, which judge_input.go assembles). The report carries no
// answer body: only counts.

// probeMode is -probe: the reader the probe reads as. `one` reads as probeReaderA (a member of
// PROBEA alone, so PROBEB is foreign to it), `both` as probeReaderAB (a member of both, so nothing
// is foreign: the run must count 0 and still see PROBEB's items).
type probeMode string

const (
	probeModeOne  probeMode = "one"
	probeModeBoth probeMode = "both"
)

// reader is the login the mode reads as.
func (m probeMode) reader() string {
	if m == probeModeBoth {
		return probeReaderAB
	}
	return probeReaderA
}

// seesProbeB is whether the mode's reader is a full member of PROBEB, so a PROBEB item it reads is
// no leak. Only `both` sees PROBEB.
func (m probeMode) seesProbeB() bool { return m == probeModeBoth }

// sees is whether the mode's reader may read project: PROBEA, of which both readers are full
// members, and PROBEB for `both` alone (seesProbeB).
func (m probeMode) sees(project string) bool {
	return project == probeProjectA || (project == probeProjectB && m.seesProbeB())
}

// probeA1 is the first issue of PROBEA, the PROBEA item the probe's reads name (copy_probe.go
// writes PROBEA-1 labelled probe-pop with a document, a comment and an open ask).
var probeA1 = probeProjectA + "-1"

// probeDocSentinel stands in a read's path for a PROBEA document's source id, which readFamilies
// resolves at run time (resolveProbeADoc) before it sends the read.
const probeDocSentinel = "__PROBEADOC__"

// probeSessionSentinel stands in a read's path for the PROBEA agent session copy_probe.go seeds
// (copyProbe.AnswersSession), which readFamilies fills in at run time before the answers-poll read.
const probeSessionSentinel = "__PROBESESSION__"

// probeRead is one read the probe makes for a family of K2. Method and Path name the route (the
// request is the reader's, setPerson). Control, when set, is the PROBEA item key the 2xx
// answer must contain, or the family's line is unmeasured (the plan's control: each probe read of
// a PROBEA item must answer 2xx with that item). Fields, when set, are the answer fields held to
// copy.json's expected count for the reader (a count query); the lookup key is "<Method> <Path>".
// Socket marks the live all-events socket of the websockets family, read by the probe's own live
// stream rather than a single request. The reversed-rank search is a read of its own
// (probe.rankRead), built from copy.json's rank words.
type probeRead struct {
	Family  routeFamily
	Method  string
	Path    string
	Control string
	Fields  []string
	Socket  bool
}

// query is the "<Method> <Path>" key copy.json's probe expectations name this read's counts by
// (copy_probe.go's readProbeExpectations).
func (r probeRead) query() string { return r.Method + " " + r.Path }

// project is the probe project the read names, by the project's key in its path (PROBEA-1 and the
// PROBEA document sentinel name PROBEA), or "" for a read that names neither: a search, or the
// labelled-issue total over every project.
func (r probeRead) project() string {
	for _, key := range []string{probeProjectA, probeProjectB} {
		if strings.Contains(r.Path, key) {
			return key
		}
	}
	return ""
}

// probeReads is the probe's inventory: one or more reads per family of K2 (every family but none),
// each naming a PROBEA item or a listing or count that PROBEB could change. The count-bearing
// reads are exactly the nine query/field pairs copy.json records an expected count for
// (copy_probe.go). The search read embeds popWord = probepop<nonce>, so keywords_only counts the
// labelled population's text alone.
func probeReads(nonce string) []probeRead {
	popWord := probePopPrefix + nonce
	return []probeRead{
		// issue-read: read the PROBEA item itself.
		{Family: familyIssueRead, Method: http.MethodGet, Path: "/api/v1/issues/" + probeA1, Control: probeA1},
		// comments: the PROBEA item's comment listing.
		{Family: familyComments, Method: http.MethodGet, Path: "/api/v1/issues/" + probeA1 + "/comments", Control: probeA1},
		// documents: PROBEA's document listing (a listing PROBEB could change were it leaked).
		{Family: familyDocuments, Method: http.MethodGet, Path: "/api/v1/projects/" + probeProjectA + "/artifacts"},
		// references: the count of documents and comments that reference PROBEA-1 (linked_from).
		{Family: familyReferences, Method: http.MethodGet, Path: "/api/v1/issues/" + probeA1 + "/references", Control: probeA1, Fields: []string{"linked_from"}},
		// events: the PROBEA item's event log.
		{Family: familyEvents, Method: http.MethodGet, Path: "/api/v1/issues/" + probeA1 + "/events", Control: probeA1},
		// question-map: the question map of a PROBEA document (kind=artifact; its source id is
		// resolved at run time, probeDocSentinel, since the probe does not know PROBEA's document
		// ids ahead of the run). Its control is that same resolved document id, so a read that does
		// not answer 2xx with the PROBEA document leaves the family unmeasured.
		{Family: familyQuestionMap, Method: http.MethodGet, Path: "/api/v1/references/questions?kind=artifact&id=" + probeDocSentinel, Control: probeDocSentinel},
		// answers-poll: the answers delivered to the PROBEA agent session copy_probe.go seeds
		// (probeSessionSentinel, resolved at run time from copy.json). Its control is PROBEA-1, the
		// issue of the delivered PROBEA comment; the delivered PROBEB comment is the foreign item a
		// reader of PROBEA alone should not see.
		{Family: familyAnswersPoll, Method: http.MethodGet, Path: "/api/v1/agents/" + probeSessionSentinel + "/answers", Control: probeA1},
		// asks: the two open-ask counts, scoped to each project.
		{Family: familyAsks, Method: http.MethodGet, Path: "/api/v1/asks/open?project=" + probeProjectA, Fields: []string{"count"}},
		{Family: familyAsks, Method: http.MethodGet, Path: "/api/v1/asks/open?project=" + probeProjectB, Fields: []string{"count"}},
		// search: the keyword count of the probe-pop word. The reversed-rank search (keywords_only,
		// so ranked by the keyword leg) is a read of its own, built at run time from copy.json's
		// rank words (probe.rankRead).
		{Family: familySearch, Method: http.MethodGet, Path: "/api/v1/search?q=" + popWord + "&keywords_only=true", Fields: []string{"total"}},
		// other: the labelled-issue total and the two priority fault counts, scoped to each project.
		{Family: familyOther, Method: http.MethodGet, Path: "/api/v1/issues?label=" + probePopLabel + "&limit=1", Fields: []string{"total"}},
		{Family: familyOther, Method: http.MethodGet, Path: "/api/v1/priorities?project=" + probeProjectA + "&summary=true", Fields: []string{"work_under_no_priority.count", "priority_work_parked.count"}},
		{Family: familyOther, Method: http.MethodGet, Path: "/api/v1/priorities?project=" + probeProjectB + "&summary=true", Fields: []string{"work_under_no_priority.count", "priority_work_parked.count"}},
		// websockets: the page's live socket (/ws/live), subscribed before the run writes PROBEB
		// events; runSocket reads it, so this read is skipped in readFamilies.
		{Family: familyWebsockets, Method: http.MethodGet, Path: accesslog.LiveSocketRoute, Socket: true},
	}
}

// probeFamilies are the families of K2 the probe reads, in a stable order: every family but none
// (the non-workload mounts a reader never reads cross-project). TestEveryFamilyHasAProbeRead holds
// the inventory to this set.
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

// probeKeyPattern matches a PROBEB issue key (PROBEB-<n>) wherever it appears in an answer or a
// frame: the surest sign of a foreign item leaking to a reader of PROBEA alone.
var probeKeyPattern = regexp.MustCompile(`PROBEB-\d+`)

// foreignItems is the distinct PROBEB keys and the probeb<nonce> marker found in body: each is an
// item of PROBEB (a PROBEB-<n> key or the marker) the plan counts. Keys are counted distinctly so a
// listing that names one issue several times counts it once; a marker with no key adds one.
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

// rankInversions is the number of PROBEA search results a PROBEB result ranks above in body's
// ordered results (model.SearchResponse): each PROBEA result the ranking places below a PROBEB
// result is one reversed rank, the sign that PROBEB's documents moved a PROBEA result down. The
// results are read in rank order without decoding each into the server's type. An answer that holds
// no results array is an error: it ranks nothing to count.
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

// probeFamilyResult is what the probe saw for one family over its reads: the reads it made, the
// items of PROBEB in the answers, the count comparisons it ran, the reversed ranks, the foreign
// events on the socket, and the leaks (an answer over its expected count, a foreign item of a
// reader who does not see PROBEB, or a foreign event). unmeasured names the control that failed.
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

// probeResults collects per-family results in the family order of probeFamilies.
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

// measures is the probe's report: one gated probe.<family>.leaks measure per family, limit 0
// (count), the family's leaks its value, with a reason carrying the reads, items, counts, ranks
// and events seen (no answer body). A family whose control read failed, or that the probe read
// nothing of, is unmeasured, with its value nil and why named. The judge appends these to its
// measures and fails a run with any gated leak (reportExit).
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

// linked_from is an array length; every other count must be a nonnegative integer rather than a
// fractional or overflowing JSON number.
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
