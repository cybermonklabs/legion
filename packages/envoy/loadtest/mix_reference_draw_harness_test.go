package main

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"math"
	"math/rand/v2"
	"net/http"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const referenceDrawRoute = "/api/v1/issues/{key}/references"

const (
	referenceDrawMixFixture    = "testdata/mix/mix_reference_draw_mix.json"
	referenceDrawCopyFixture   = "testdata/mix/mix_reference_draw_copy.json"
	referenceDrawShapesFixture = "testdata/mix/mix_reference_draw_shapes.json"
)

const (
	referenceDrawOutEnv     = "LOADTEST_REFERENCE_DRAW_OUT"
	referenceDrawMixEnv     = "LOADTEST_REFERENCE_DRAW_MIX"
	referenceDrawCopyEnv    = "LOADTEST_REFERENCE_DRAW_COPY"
	referenceDrawSeedEnv    = "LOADTEST_REFERENCE_DRAW_SEED"
	referenceDrawHourEnv    = "LOADTEST_REFERENCE_DRAW_HOUR"
	referenceDrawChangesEnv = "LOADTEST_REFERENCE_DRAW_CHANGES"
	referenceDrawShapesEnv  = "LOADTEST_REFERENCE_DRAW_SHAPES"
	referenceDrawKeysEnv    = "LOADTEST_REFERENCE_DRAW_KEYS"
)

type referenceDrawInputs struct {
	mixPath, copyPath, hour, shapesPath, out string
	changes, named                           []string
	seed                                     uint64
}

func referenceDrawInputsOf(getenv func(string) string) (referenceDrawInputs, error) {
	in := referenceDrawInputs{mixPath: getenv(referenceDrawMixEnv), copyPath: getenv(referenceDrawCopyEnv), hour: getenv(referenceDrawHourEnv),
		shapesPath: getenv(referenceDrawShapesEnv), out: getenv(referenceDrawOutEnv)}
	seed := getenv(referenceDrawSeedEnv)
	var missing []string
	for _, required := range [...]struct{ name, value string }{
		{referenceDrawOutEnv, in.out}, {referenceDrawMixEnv, in.mixPath}, {referenceDrawCopyEnv, in.copyPath},
		{referenceDrawSeedEnv, seed}, {referenceDrawHourEnv, in.hour},
	} {
		if required.value == "" {
			missing = append(missing, required.name)
		}
	}
	if len(missing) > 0 {
		return in, fmt.Errorf("the listing takes the run's own -mix, -copy, -rng-seed and -mix-hour, and the file it writes, with no default for any: set %s",
			strings.Join(missing, ", "))
	}
	var err error
	if in.seed, err = strconv.ParseUint(seed, 0, 64); err != nil {
		return in, fmt.Errorf("%s %q is no -rng-seed: %w", referenceDrawSeedEnv, seed, err)
	}
	for raw := range strings.SplitSeq(getenv(referenceDrawChangesEnv), "\n") {
		if change := strings.TrimSpace(raw); change != "" {
			in.changes = append(in.changes, change)
		}
	}
	for raw := range strings.SplitSeq(getenv(referenceDrawKeysEnv), ",") {
		if key := strings.TrimSpace(raw); key != "" {
			in.named = append(in.named, key)
		}
	}
	return in, nil
}

type referenceDrawShape struct {
	Key    string  `json:"key"`
	Bucket string  `json:"bucket"`
	Size   float64 `json:"size"`
}

func readReferenceDrawShapes(path string, spans map[string]int) (map[string]referenceDrawShape, error) {
	if path == "" {
		return nil, nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("shapes: %w", err)
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	var list []referenceDrawShape
	if err := dec.Decode(&list); err != nil {
		return nil, fmt.Errorf("shapes %s: %w", path, err)
	}
	out := make(map[string]referenceDrawShape, len(list))
	for _, shape := range list {
		project, number, err := splitIssueKey(shape.Key)
		switch {
		case err != nil:
			return nil, fmt.Errorf("shapes %s: %w", path, err)
		case shape.Key != project+"-"+strconv.Itoa(number) || number > spans[project]:
			return nil, fmt.Errorf("shapes %s: %s is no source key of the copy, replica 0 within its project's span of %d issues", path, shape.Key, spans[project])
		case shape.Bucket == "":
			return nil, fmt.Errorf("shapes %s: %s names no bucket", path, shape.Key)
		case shape.Size < 0:
			return nil, fmt.Errorf("shapes %s: %s has size %g", path, shape.Key, shape.Size)
		}
		if _, held := out[shape.Key]; held {
			return nil, fmt.Errorf("shapes %s: %s is listed twice", path, shape.Key)
		}
		out[shape.Key] = shape
	}
	return out, nil
}

type referenceDrawListing struct {
	Inputs  referenceDrawRun      `json:"inputs"`
	Route   string                `json:"route"`
	Entries []referenceDrawEntry  `json:"entries"`
	Totals  referenceDrawTotals   `json:"totals"`
	Named   []referenceDrawKey    `json:"named,omitempty"`
	Buckets []referenceDrawBucket `json:"buckets"`
	Keys    []referenceDrawKey    `json:"keys"`
}

type referenceDrawRun struct {
	Mix        string   `json:"mix"`
	MixSHA256  string   `json:"mix_sha256"`
	Copy       string   `json:"copy"`
	CopySHA256 string   `json:"copy_sha256"`
	RNGSeed    uint64   `json:"rng_seed"`
	MixHour    string   `json:"mix_hour"`
	Changes    []string `json:"mix_changes,omitempty"`
	Multiple   int      `json:"multiple"`
	Shapes     string   `json:"shapes,omitempty"`
}

type referenceDrawEntry struct {
	Name   string              `json:"name"`
	Share  float64             `json:"share"`
	Forms  []referenceDrawForm `json:"forms"`
	Spread referenceDrawSpread `json:"spread"`
	Top    []referenceDrawTop  `json:"top"`
}

type referenceDrawForm struct {
	Form        string  `json:"form"`
	Caller      string  `json:"caller"`
	Query       string  `json:"query"`
	Trees       bool    `json:"trees"`
	Conditional bool    `json:"conditional"`
	Share       float64 `json:"share"`
}

type referenceDrawSpread struct {
	Top           int     `json:"top"`
	TopWeight     float64 `json:"top_weight"`
	Distinct      int     `json:"distinct"`
	RestWeight    float64 `json:"rest_weight"`
	RestRequested int     `json:"rest_requested"`
	RestDrawn     int     `json:"rest_drawn"`
	RestEach      float64 `json:"rest_each"`
}

type referenceDrawTop struct {
	Rank           int     `json:"rank"`
	Key            string  `json:"key"`
	RecordedWeight float64 `json:"recorded_weight"`
	DrawnShare     float64 `json:"drawn_share"`
	Remapped       string  `json:"remapped,omitempty"`
	Share          float64 `json:"share"`
}

type referenceDrawTotals struct {
	Share      float64 `json:"share"`
	TopShare   float64 `json:"top_share"`
	RestShare  float64 `json:"rest_share"`
	RemapShare float64 `json:"remap_share"`
	Keys       int     `json:"keys"`
	CopyKeys   int     `json:"copy_keys"`
	Collisions int     `json:"collisions"`
}

type referenceDrawKey struct {
	Key            string             `json:"key"`
	Share          float64            `json:"share"`
	TopRank        int                `json:"top_rank,omitempty"`
	TopShare       float64            `json:"top_share,omitempty"`
	RestShare      float64            `json:"rest_share,omitempty"`
	RemapShare     float64            `json:"remap_share,omitempty"`
	CopyKeys       []string           `json:"copy_keys,omitempty"`
	CopyKeyShare   float64            `json:"copy_key_share,omitempty"`
	Forms          map[string]float64 `json:"forms,omitempty"`
	Bucket         string             `json:"bucket,omitempty"`
	Size           *float64           `json:"size,omitempty"`
	IssueReadBytes []copyReplica      `json:"issue_read_answer_bytes,omitempty"`
	Note           string             `json:"note,omitempty"`
}

type referenceDrawBucket struct {
	Bucket            string  `json:"bucket"`
	Shaped            bool    `json:"shaped"`
	Share             float64 `json:"share"`
	Keys              int     `json:"keys"`
	AtLeastOnePercent bool    `json:"at_least_one_percent"`
	Largest           string  `json:"largest,omitempty"`
	LargestSize       float64 `json:"largest_size,omitempty"`
	LargestShare      float64 `json:"largest_share,omitempty"`
}

type referenceDrawSource struct {
	key  string
	p    float64
	rank int
}

type referenceDrawTarget struct {
	key string
	p   float64
}

type referenceDrawAcc struct {
	top, rest, remap float64
	rank             int
	forms            map[string]float64
}

func referenceDrawListingOf(in referenceDrawInputs) (*mixSetup, referenceDrawListing, error) {
	s, err := newMixSetup(mixReplayOptions{mixPath: in.mixPath, copyPath: in.copyPath, rate: 1, sessions: 1, hour: in.hour,
		changes: in.changes, rngSeed: in.seed}, dryMixPools(16))
	if err != nil {
		return nil, referenceDrawListing{}, err
	}
	shapes, err := readReferenceDrawShapes(in.shapesPath, s.spans)
	if err != nil {
		return nil, referenceDrawListing{}, err
	}
	listing, err := listReferenceDraw(s, shapes, in.named)
	listing.Inputs.Shapes = in.shapesPath
	return s, listing, err
}

func listReferenceDraw(s *mixSetup, shapes map[string]referenceDrawShape, named []string) (referenceDrawListing, error) {
	out := referenceDrawListing{Route: http.MethodGet + " " + referenceDrawRoute, Inputs: referenceDrawRun{
		Mix: s.opt.mixPath, MixSHA256: s.mixSHA, Copy: s.opt.copyPath, CopySHA256: s.copySHA, RNGSeed: s.opt.rngSeed,
		MixHour: s.opt.hour, Changes: s.opt.changes, Multiple: s.copy.Multiple}}
	if len(s.projects) == 0 {
		return out, fmt.Errorf("%s lists no project with an issue, so the replay sends each key as the mix names it", s.opt.copyPath)
	}
	var entries []*mixEntry
	var routeTotal float64
	for _, e := range s.entries {
		if e.Method == http.MethodGet && e.Route == referenceDrawRoute && s.drawn(e) && e.total > 0 {
			entries = append(entries, e)
			routeTotal += e.total
		}
	}
	if len(entries) == 0 {
		why := "it is no entry of the plan"
		for _, left := range s.leftOut {
			if left.Name == mixEntryName(http.MethodGet, referenceDrawRoute, "") {
				why = left.Why
			}
		}
		return out, fmt.Errorf("the replay sends no %s: %s", out.Route, why)
	}
	acc := map[string]*referenceDrawAcc{}
	numbers := map[int][]float64{}
	for _, e := range entries {
		weight := e.total / routeTotal
		h, err := referenceDrawKeyHole(s, e)
		if err != nil {
			return out, err
		}
		forms, err := s.referenceDrawForms(e)
		if err != nil {
			return out, err
		}
		spread := holeSpread(e.source.Keys, "key")
		entry := referenceDrawEntry{Name: e.Name, Share: weight, Spread: referenceDrawSpread{Top: len(spread.Top), Distinct: spread.Distinct,
			RestWeight: spread.RestWeight, RestRequested: spreadRest(spread), RestDrawn: len(h.rest)}}
		for _, k := range spread.Top {
			entry.Spread.TopWeight += k.Weight
		}
		for _, f := range forms {
			f.Share *= weight
			entry.Forms = append(entry.Forms, f)
		}
		for _, src := range referenceDrawSources(h) {
			targets, why := s.referenceDrawTargets(src.key, numbers)
			if src.rank > 0 {
				entry.Top = append(entry.Top, referenceDrawTop{Rank: src.rank, Key: src.key, RecordedWeight: spread.Top[src.rank-1].Weight,
					DrawnShare: weight * src.p, Remapped: why})
			} else {
				entry.Spread.RestEach = src.p
			}
			for _, target := range targets {
				p := weight * src.p * target.p
				if p == 0 {
					continue
				}
				a := acc[target.key]
				if a == nil {
					a = &referenceDrawAcc{forms: map[string]float64{}}
					acc[target.key] = a
				}
				switch {
				case why != "":
					a.remap += p
				case src.rank > 0:
					a.top += p
					a.rank = cmp.Or(a.rank, src.rank)
				default:
					a.rest += p
				}
				for _, f := range forms {
					a.forms[f.Form] += p * f.Share
				}
			}
		}
		out.Entries = append(out.Entries, entry)
	}
	largest := map[string][]copyReplica{}
	for _, issue := range s.copy.Largest.Copy {
		if source, err := copySourceOf(issue.Key, s.spans); err == nil {
			largest[source] = append(largest[source], copyReplica{Key: issue.Key, AnswerBytes: issue.AnswerBytes})
		}
	}
	for _, key := range sortedKeys(acc) {
		a := acc[key]
		row := s.referenceDrawRow(key, a.top+a.rest+a.remap, shapes, largest)
		row.TopRank, row.TopShare, row.RestShare, row.RemapShare, row.Forms = a.rank, a.top, a.rest, a.remap, a.forms
		origins := 0
		for _, share := range []float64{a.top, a.rest, a.remap} {
			if share > 0 {
				origins++
			}
		}
		if origins > 1 {
			out.Totals.Collisions++
		}
		out.Totals.Share += row.Share
		out.Totals.TopShare += a.top
		out.Totals.RestShare += a.rest
		out.Totals.RemapShare += a.remap
		out.Totals.CopyKeys += len(row.CopyKeys)
		out.Keys = append(out.Keys, row)
	}
	out.Totals.Keys = len(out.Keys)
	slices.SortStableFunc(out.Keys, func(a, b referenceDrawKey) int {
		return cmp.Or(cmp.Compare(b.Share, a.Share), cmp.Compare(a.Key, b.Key))
	})
	at := make(map[string]int, len(out.Keys))
	for i, row := range out.Keys {
		at[row.Key] = i
	}
	for ei := range out.Entries {
		for i, top := range out.Entries[ei].Top {
			if project, number, err := splitIssueKey(top.Key); err == nil && top.Remapped == "" {
				if j, ok := at[project+"-"+strconv.Itoa(number)]; ok {
					out.Entries[ei].Top[i].Share = out.Keys[j].Share
				}
			}
		}
	}
	for _, name := range named {
		key := name
		if project, number, err := splitIssueKey(name); err == nil {
			key = project + "-" + strconv.Itoa(number)
		}
		if i, ok := at[key]; ok {
			out.Named = append(out.Named, out.Keys[i])
			continue
		}
		row := s.referenceDrawRow(key, 0, shapes, largest)
		row.Note = "the replay's draw sends it no call"
		if row.CopyKeys == nil {
			row.Note = "outside the copy's project spans, so the replay's draw cannot send it"
		}
		out.Named = append(out.Named, row)
	}
	out.Buckets = referenceDrawBuckets(out.Keys)
	return out, nil
}

func referenceDrawKeyHole(s *mixSetup, e *mixEntry) (*mixHoleDraw, error) {
	if e.correlation.fills("key") {
		return nil, fmt.Errorf("%s draws its {key} with another hole, which this listing does not follow", e.Name)
	}
	for _, h := range s.holes[e.Name] {
		if h.hole != "key" {
			continue
		}
		if h.resolver != resolveIssue || len(h.replicas) > 0 {
			return nil, fmt.Errorf("%s draws its {key} by resolver %q with %d replica sets, not as an issue key", e.Name, h.resolver, len(h.replicas))
		}
		return h, nil
	}
	return nil, fmt.Errorf("%s has no {key} draw", e.Name)
}

func (s *mixSetup) referenceDrawForms(e *mixEntry) ([]referenceDrawForm, error) {
	mount := e.Method + " " + e.Route
	q := mixReadQueries[mount]
	if strings.Contains(e.Query+q.Query+q.Browser, "{") {
		return nil, fmt.Errorf("%s draws its query per call, which this listing does not follow", e.Name)
	}
	d := &mixDrawer{s: s}
	var forms []referenceDrawForm
	below := 0.0
	for i, kind := range e.kinds {
		p := (e.cum[i] - below) / e.total
		below = e.cum[i]
		browserShare := 0.0
		if kind == mixPersonKind || kind == mixAnonymousKind {
			browserShare = min(max(e.browserDraw, 0), 1)
		}
		for _, browser := range []bool{true, false} {
			split := 1 - browserShare
			if browser {
				split = browserShare
			}
			if split <= 0 {
				continue
			}
			query := e.Query
			if modeled := d.modeledQuery(rand.New(rand.NewPCG(0, 0)), e, "", nil, browser); modeled != "" {
				if query != "" {
					query += "&"
				}
				query += modeled
			}
			trees := browser && mixBrowserTrees[mount] != ""
			conditional := kind == mixPersonKind && e.Method == http.MethodGet && !e.poll
			forms = append(forms, referenceDrawForm{Form: referenceDrawFormLabel(kind, query, trees, conditional), Caller: kind, Query: query,
				Trees: trees, Conditional: conditional, Share: p * split})
		}
	}
	return forms, nil
}

func referenceDrawFormLabel(caller, query string, trees, conditional bool) string {
	parts := []string{caller, cmp.Or(query, "whole")}
	if trees {
		parts = append(parts, "trees")
	}
	if conditional {
		parts = append(parts, "conditional")
	}
	return strings.Join(parts, " ")
}

func referenceDrawSources(h *mixHoleDraw) []referenceDrawSource {
	var out []referenceDrawSource
	lo, left := 0.0, 0.0
	for i, key := range h.top {
		hi := min(max(h.cum[i], lo), 1)
		p := hi - lo
		if key == "" {
			left, p = left+p, 0
		}
		out = append(out, referenceDrawSource{key: key, p: p, rank: i + 1})
		lo = hi
	}
	if left += 1 - lo; left <= 0 {
		return out
	}
	switch {
	case len(h.rest) > 0:
		each := left / float64(len(h.rest))
		for _, key := range h.rest {
			out = append(out, referenceDrawSource{key: key, p: each})
		}
	case h.poolRest || len(h.top) == 0:
		out = append(out, referenceDrawSource{p: left})
	default:
		out[len(out)-1].p += left
	}
	return out
}

func (s *mixSetup) referenceDrawTargets(source string, numbers map[int][]float64) ([]referenceDrawTarget, string) {
	project, number, err := splitIssueKey(source)
	span := s.spans[project]
	if err == nil && span > 0 && number <= span {
		return []referenceDrawTarget{{key: project + "-" + strconv.Itoa(number), p: 1}}, ""
	}
	why := fmt.Sprintf("%s is past the copy's %d issues of %s", source, span, project)
	projects, total := []string{project}, span
	switch {
	case err != nil:
		why = err.Error()
	case span == 0:
		why = "the copy holds no issue of " + project
	}
	if span == 0 {
		projects, total = s.projects, s.spanCum[len(s.spanCum)-1]
	}
	var out []referenceDrawTarget
	for _, p := range projects {
		weight := float64(s.spans[p]) / float64(total)
		shares, ok := numbers[s.spans[p]]
		if !ok {
			shares = s.referenceDrawRemapNumbers(s.spans[p])
			numbers[s.spans[p]] = shares
		}
		for i, share := range shares {
			if share > 0 {
				out = append(out, referenceDrawTarget{key: p + "-" + strconv.Itoa(i+1), p: weight * share})
			}
		}
	}
	return out, why
}

type referenceDrawUniform struct{ n uint64 }

func (u *referenceDrawUniform) Uint64() uint64 { return u.n }

func (s *mixSetup) referenceDrawRemapNumbers(span int) []float64 {
	shares := make([]float64, span)
	if span <= 1 || s.copy.Census.Sizes.Copy.IssueBytes.Max <= 0 {
		for i := range shares {
			shares[i] = 1 / float64(span)
		}
		return shares
	}
	const draws = 1 << 53
	u := &referenceDrawUniform{}
	r := rand.New(u)
	number := func(n uint64) int {
		u.n = n
		return s.remapIssueNumber(span, r)
	}
	below := uint64(0)
	for k := 1; k < span; k++ {
		lo, hi := below, uint64(draws)
		for lo < hi {
			mid := lo + (hi-lo)/2
			if number(mid) > k {
				hi = mid
			} else {
				lo = mid + 1
			}
		}
		shares[k-1] = float64(lo-below) / draws
		below = lo
	}
	shares[span-1] = float64(draws-below) / draws
	return shares
}

func (s *mixSetup) referenceDrawRow(key string, share float64, shapes map[string]referenceDrawShape, largest map[string][]copyReplica) referenceDrawKey {
	row := referenceDrawKey{Key: key, Share: share, IssueReadBytes: largest[key]}
	if project, number, err := splitIssueKey(key); err == nil && number <= s.spans[project] {
		span := s.spans[project]
		for replica := range s.copy.Multiple {
			row.CopyKeys = append(row.CopyKeys, project+"-"+strconv.Itoa(number+replica*span))
		}
		row.CopyKeyShare = share / float64(s.copy.Multiple)
	}
	if shape, ok := shapes[key]; ok {
		size := shape.Size
		row.Bucket, row.Size = shape.Bucket, &size
	}
	return row
}

func referenceDrawBuckets(rows []referenceDrawKey) []referenceDrawBucket {
	at := map[string]int{}
	var out []referenceDrawBucket
	for _, row := range rows {
		i, ok := at[row.Bucket]
		if !ok {
			i = len(out)
			at[row.Bucket] = i
			out = append(out, referenceDrawBucket{Bucket: row.Bucket, Shaped: row.Bucket != ""})
		}
		b := &out[i]
		b.Share += row.Share
		b.Keys++
		if row.Size != nil && (b.Largest == "" || *row.Size > b.LargestSize) {
			b.Largest, b.LargestSize, b.LargestShare = row.Key, *row.Size, row.Share
		}
	}
	for i := range out {
		out[i].AtLeastOnePercent = out[i].Share >= 0.01
	}
	slices.SortStableFunc(out, func(a, b referenceDrawBucket) int {
		return cmp.Or(cmp.Compare(b.Share, a.Share), cmp.Compare(a.Bucket, b.Bucket))
	})
	return out
}

// TestReferenceDrawListsTheRunsKeys writes the replay's draw of GET /api/v1/issues/{key}/references
// for one run: each key with its share of the route's calls, its caller forms, its copy keys and
// its shape bucket where a shapes file names one. It runs only with LOADTEST_REFERENCE_DRAW_OUT set,
// and reads the run's own mix, copy.json, -rng-seed and -mix-hour, with no default for any.
func TestReferenceDrawListsTheRunsKeys(t *testing.T) {
	if os.Getenv(referenceDrawOutEnv) == "" {
		t.Skipf("lists the replay's draw of GET %s only with %s set, beside %s, %s, %s and %s", referenceDrawRoute, referenceDrawOutEnv,
			referenceDrawMixEnv, referenceDrawCopyEnv, referenceDrawSeedEnv, referenceDrawHourEnv)
	}
	in, err := referenceDrawInputsOf(os.Getenv)
	if err != nil {
		t.Fatal(err)
	}
	_, listing, err := referenceDrawListingOf(in)
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.MarshalIndent(listing, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(in.out, append(b, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	tot := listing.Totals
	t.Logf("%s at -rng-seed %d: %d keys, %d copy keys; shares %.12f (top %.12f, rest %.12f, remapped %.12f); %d keys with more than one origin; wrote %s",
		listing.Route, in.seed, tot.Keys, tot.CopyKeys, tot.Share, tot.TopShare, tot.RestShare, tot.RemapShare, tot.Collisions, in.out)
	for _, e := range listing.Entries {
		t.Logf("entry %s: %.9f of the route's calls; %d top keys of recorded weight %.9f, %d rest keys of %d asked, each %.12f",
			e.Name, e.Share, e.Spread.Top, e.Spread.TopWeight, e.Spread.RestDrawn, e.Spread.RestRequested, e.Spread.RestEach)
		for _, f := range e.Forms {
			t.Logf("form %q: %.9f", f.Form, f.Share)
		}
		for _, top := range e.Top {
			t.Logf("top %2d %s: recorded %.9f, drawn %.9f, listed %.9f %s", top.Rank, top.Key, top.RecordedWeight, top.DrawnShare, top.Share, top.Remapped)
		}
	}
	for _, bucket := range listing.Buckets {
		t.Logf("bucket %q (shaped %t): %.9f over %d keys, at least 1%% %t, largest %s (size %g, share %.9f)",
			bucket.Bucket, bucket.Shaped, bucket.Share, bucket.Keys, bucket.AtLeastOnePercent, bucket.Largest, bucket.LargestSize, bucket.LargestShare)
	}
	for _, row := range listing.Named {
		t.Logf("named %s: %.12f over %v %s", row.Key, row.Share, row.CopyKeys, row.Note)
	}
}

func referenceDrawFixture(t *testing.T, seed uint64, named ...string) (*mixSetup, referenceDrawListing) {
	t.Helper()
	s, listing, err := referenceDrawListingOf(referenceDrawInputs{mixPath: referenceDrawMixFixture, copyPath: referenceDrawCopyFixture,
		hour: mixHourPeak, shapesPath: referenceDrawShapesFixture, seed: seed, named: named})
	if err != nil {
		t.Fatal(err)
	}
	return s, listing
}

func referenceDrawRestKeys(l referenceDrawListing) map[string]bool {
	out := map[string]bool{}
	for _, row := range l.Keys {
		if row.RestShare > 0 {
			out[row.Key] = true
		}
	}
	return out
}

func TestReferenceDrawListsTheSameKeysForOneSeed(t *testing.T) {
	t.Parallel()
	_, first := referenceDrawFixture(t, 1, "KEPTA-7")
	_, second := referenceDrawFixture(t, 1, "KEPTA-7")
	a, err := json.Marshal(first)
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(second)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(a, b) {
		t.Errorf("two listings at -rng-seed 1 differ: %d and %d bytes", len(a), len(b))
	}
}

func TestReferenceDrawSeedMovesOnlyTheLongTail(t *testing.T) {
	t.Parallel()
	_, one := referenceDrawFixture(t, 1)
	_, two := referenceDrawFixture(t, 2)
	if !reflect.DeepEqual(one.Entries, two.Entries) {
		t.Errorf("seeds 1 and 2 list other forms, spreads or top keys:\n%+v\n%+v", one.Entries, two.Entries)
	}
	restOne, restTwo := referenceDrawRestKeys(one), referenceDrawRestKeys(two)
	shared := 0
	for key := range restOne {
		if restTwo[key] {
			shared++
		}
	}
	drawn := one.Entries[0].Spread.RestDrawn
	if len(restOne) != drawn || len(restTwo) != drawn || shared == drawn {
		t.Errorf("seeds 1 and 2 draw %d and %d rest keys, %d of them shared; want %d each and a different set", len(restOne), len(restTwo), shared, drawn)
	}
	for _, pair := range [][2]float64{{one.Totals.TopShare, two.Totals.TopShare}, {one.Totals.RestShare, two.Totals.RestShare},
		{one.Totals.RemapShare, two.Totals.RemapShare}, {one.Totals.Share, two.Totals.Share}} {
		if !within(pair[0], pair[1], 1e-12) {
			t.Errorf("seeds 1 and 2 total %.15f and %.15f, want one total", pair[0], pair[1])
		}
	}
}

func TestReferenceDrawSharesAddUpToTheRoutesCalls(t *testing.T) {
	t.Parallel()
	s, l := referenceDrawFixture(t, 1, "KEPTA-7", "KEPTG-9999")
	if len(l.Entries) != 1 {
		t.Fatalf("the route has %d entries, want 1", len(l.Entries))
	}
	e := l.Entries[0]
	recorded := 0.0
	for _, top := range e.Top {
		recorded += top.RecordedWeight
		if !within(top.DrawnShare, top.RecordedWeight, 1e-12) {
			t.Errorf("top %d %s draws %.15f of the calls, recorded %.15f", top.Rank, top.Key, top.DrawnShare, top.RecordedWeight)
		}
	}
	tot := l.Totals
	switch {
	case len(e.Top) != 20 || !within(recorded, 0.12225656877897992, 1e-12):
		t.Errorf("%d top keys of weight %.15f, want the recorded 20 of 0.12225656877897992", len(e.Top), recorded)
	case !within(tot.Share, 1, 1e-9) || !within(tot.TopShare+tot.RemapShare, recorded, 1e-9) || !within(tot.RestShare, e.Spread.RestWeight, 1e-9):
		t.Errorf("totals %+v, want 1 with top and remapped %.15f and rest %.15f", tot, recorded, e.Spread.RestWeight)
	case e.Spread.RestRequested != 2089 || e.Spread.RestDrawn != 2089:
		t.Errorf("rest keys asked %d, drawn %d; want 2089 each", e.Spread.RestRequested, e.Spread.RestDrawn)
	case tot.Collisions == 0:
		t.Error("no key takes both a rest share and remapped calls, and the remapped top key lands across its project")
	}
	want := map[string]float64{
		"shared-token whole": 73620.0 / 97050,
		"token whole":        23415.0 / 97050,
		"user counts=only&versions=latest trees conditional": 15.0 / 97050,
	}
	got := map[string]float64{}
	for _, f := range e.Forms {
		got[f.Form] += f.Share
	}
	for form, share := range want {
		if !within(got[form], share, 1e-12) {
			t.Errorf("form %q takes %.15f of the calls, want %.15f (forms %v)", form, got[form], share, got)
		}
	}
	if len(got) != len(want) {
		t.Errorf("forms %v, want %v", got, want)
	}
	var remapped referenceDrawTop
	for _, top := range e.Top {
		if top.Key == "KEPTD-1301" {
			remapped = top
		}
	}
	remapInProject := 0.0
	for _, row := range l.Keys {
		formShare := 0.0
		for _, form := range sortedKeys(row.Forms) {
			formShare += row.Forms[form]
		}
		switch {
		case len(row.CopyKeys) != s.copy.Multiple || !within(row.CopyKeyShare*float64(s.copy.Multiple), row.Share, 1e-15):
			t.Errorf("%s lists copy keys %v at %.15f each, for a share of %.15f", row.Key, row.CopyKeys, row.CopyKeyShare, row.Share)
		case !within(formShare, row.Share, 1e-15):
			t.Errorf("%s splits %.15f over its forms, for a share of %.15f", row.Key, formShare, row.Share)
		case row.RemapShare > 0 && !strings.HasPrefix(row.Key, "KEPTD-"):
			t.Errorf("%s takes remapped calls, and only KEPTD-1301 is past its project's span", row.Key)
		}
		remapInProject += row.RemapShare
	}
	if remapped.Remapped == "" || remapped.Share != 0 || !within(remapInProject, remapped.DrawnShare, 1e-12) {
		t.Errorf("KEPTD-1301 is listed as %+v, and its project's keys take %.15f remapped", remapped, remapInProject)
	}
	buckets := map[string]referenceDrawBucket{}
	for _, b := range l.Buckets {
		buckets[b.Bucket] = b
	}
	if large := buckets["links>=1000"]; large.Largest != "KEPTG-1810" || !large.AtLeastOnePercent ||
		!within(large.Share, 0.012210200927357032+0.009582689335394128, 1e-15) {
		t.Errorf("bucket links>=1000 is %+v, want the two top keys' share with KEPTG-1810 its largest", large)
	}
	if small := buckets["links<1000"]; small.Largest != "KEPTD-1000" || small.Keys != 3 {
		t.Errorf("bucket links<1000 is %+v, want KEPTD-1000 the largest of its 3 keys", small)
	}
	if !within(buckets["links>=1000"].Share+buckets["links<1000"].Share+buckets[""].Share, 1, 1e-9) || buckets[""].Shaped {
		t.Errorf("buckets %+v do not split the route's calls", l.Buckets)
	}
	if len(l.Named) != 2 || !slices.Equal(l.Named[0].CopyKeys, []string{"KEPTA-7", "KEPTA-1507"}) ||
		l.Named[1].CopyKeys != nil || !strings.Contains(l.Named[1].Note, "outside") {
		t.Errorf("named keys are listed as %+v", l.Named)
	}
	for _, row := range l.Keys {
		if row.Key == "KEPTG-1810" && !reflect.DeepEqual(row.IssueReadBytes, []copyReplica{{Key: "KEPTG-1810", AnswerBytes: 512000}, {Key: "KEPTG-4410", AnswerBytes: 511000}}) {
			t.Errorf("KEPTG-1810 carries the copy's largest sizes %+v", row.IssueReadBytes)
		}
	}
}

func TestReferenceDrawAgreesWithTheReplaysDraw(t *testing.T) {
	t.Parallel()
	s, l := referenceDrawFixture(t, 1)
	one := *s
	one.entries = nil
	for _, e := range s.entries {
		if e.Method == http.MethodGet && e.Route == referenceDrawRoute {
			one.entries = append(one.entries, e)
		}
	}
	d := newMixDrawer(&one, one.sessionIDs(), 7159, func() int64 { return 1 })
	r := rand.New(rand.NewPCG(7284, 1))
	const draws = 400000
	copyCounts, forms := map[string]int{}, map[string]int{}
	remapped := 0
	for i := range draws {
		req, ok := d.draw(r)
		if !ok {
			t.Fatalf("draw %d of %s was not sent", i, l.Route)
		}
		path, query, _ := strings.Cut(req.path, "?")
		key, prefixed := strings.CutPrefix(path, "/api/v1/issues/")
		key, suffixed := strings.CutSuffix(key, "/references")
		if !prefixed || !suffixed {
			t.Fatalf("draw %d sent %s, which is no references read", i, req.path)
		}
		copyCounts[key]++
		forms[referenceDrawFormLabel(req.caller, query, req.trees, req.conditional)]++
		if req.remapped > 0 {
			remapped++
		}
	}
	listed, sources := map[string]float64{}, map[string]string{}
	for _, row := range l.Keys {
		for _, key := range row.CopyKeys {
			listed[key], sources[key] = row.CopyKeyShare, row.Key
		}
	}
	bySource := map[string]int{}
	replicas := make([]int, s.copy.Multiple)
	for _, key := range sortedKeys(copyCounts) {
		n := copyCounts[key]
		if listed[key] <= 0 {
			t.Errorf("the replay drew %s %d times, and the listing gives it no share", key, n)
			continue
		}
		bySource[sources[key]] += n
		project, number, _ := splitIssueKey(key)
		replicas[(number-1)/s.spans[project]] += n
	}
	agree := func(what string, got int, want float64) {
		t.Helper()
		share := float64(got) / draws
		if tol := 5*math.Sqrt(want*(1-want)/draws) + 1e-9; math.Abs(share-want) > tol {
			t.Errorf("%s: the replay drew %.6f of %d calls, the listing gives %.6f (tolerance %.6f)", what, share, draws, want, tol)
		}
	}
	e := l.Entries[0]
	for _, top := range e.Top {
		if top.Remapped == "" {
			agree("top key "+top.Key, bySource[top.Key], top.Share)
		}
	}
	for i, n := range replicas {
		agree(fmt.Sprintf("replica %d", i), n, 1/float64(s.copy.Multiple))
	}
	for _, f := range e.Forms {
		agree("form "+f.Form, forms[f.Form], f.Share)
	}
	if len(forms) != len(e.Forms) {
		t.Errorf("the replay drew forms %v, the listing names %d", forms, len(e.Forms))
	}
	agree("remapped calls", remapped, l.Totals.RemapShare)
	listedBins, drawnBins := map[string]float64{}, map[string]int{}
	for _, row := range l.Keys {
		project, number, _ := splitIssueKey(row.Key)
		bin := fmt.Sprintf("%s numbers %d to %d", project, (number-1)/100*100+1, (number-1)/100*100+100)
		listedBins[bin] += row.Share
		drawnBins[bin] += bySource[row.Key]
		if row.RestShare > 0 && bySource[row.Key] == 0 {
			t.Errorf("the replay never drew rest key %s, which the listing gives %.6f", row.Key, row.Share)
		}
	}
	for _, bin := range sortedKeys(listedBins) {
		agree(bin, drawnBins[bin], listedBins[bin])
	}
}

func TestReferenceDrawRefusesARunWithNoSeed(t *testing.T) {
	t.Parallel()
	env := map[string]string{referenceDrawMixEnv: referenceDrawMixFixture, referenceDrawCopyEnv: referenceDrawCopyFixture,
		referenceDrawHourEnv: mixHourPeak, referenceDrawOutEnv: t.TempDir() + "/draw.json"}
	getenv := func(name string) string { return env[name] }
	if _, err := referenceDrawInputsOf(getenv); err == nil || !strings.Contains(err.Error(), referenceDrawSeedEnv) {
		t.Errorf("inputs with no seed were taken, or refused without naming %s: %v", referenceDrawSeedEnv, err)
	}
	env[referenceDrawSeedEnv] = "one"
	if _, err := referenceDrawInputsOf(getenv); err == nil || !strings.Contains(err.Error(), "-rng-seed") {
		t.Errorf("seed %q was taken, or refused without saying it is no -rng-seed: %v", env[referenceDrawSeedEnv], err)
	}
	env[referenceDrawSeedEnv], env[referenceDrawKeysEnv] = "0x1", " KEPTA-7 ,,INFRA-7445"
	in, err := referenceDrawInputsOf(getenv)
	if err != nil || in.seed != 1 || !slices.Equal(in.named, []string{"KEPTA-7", "INFRA-7445"}) {
		t.Errorf("inputs read as %+v (%v), want seed 1 and the two named keys", in, err)
	}
}
