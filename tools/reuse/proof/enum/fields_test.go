package enum

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/reuse"
	"github.com/sjawhar/legion/tools/reuse/internal/fields"
)

// neverDecides holds each field of a request that can never change the decision, with the reason
// it cannot. TestEveryFieldOfARequestChangesADecision holds each to that: two requests that differ
// in it alone are decided the same, to the last field of the decision.
var neverDecides = map[string]string{
	".Records.unreadable[]": "a decision reads whether the store could not read a record, never which",
	".Invalid{}.Run":        "a decision reads whether a record was withdrawn, never by which run",
	".Invalid{}.Commit":     "a decision reads whether a record was withdrawn, never at which commit",
	".Invalid{}.Reason":     "a decision reads whether a record was withdrawn, never why",
}

type coverage struct {
	alone   map[string]bool
	beside  map[string]bool
	places  map[string]map[string]bool
	equal   map[string]bool
	differs map[string]bool
	sizes   map[string]map[int]bool
}

// cover reads groups of inputs, the first of each the one the rest were made from, and says of
// each field whether two inputs that differ in it alone are decided differently: alone, where one
// of the two is the first of its group, and beside, where both hold an element twice and one of
// the two copies is changed. It reads what differs from the inputs, never from how they were made.
func cover[T any](groups [][]T, named func(T) T, decided func(T) string) coverage {
	c := coverage{
		alone: map[string]bool{}, beside: map[string]bool{}, places: map[string]map[string]bool{},
		equal: map[string]bool{}, differs: map[string]bool{}, sizes: map[string]map[int]bool{},
	}
	for _, group := range groups {
		texts := make([]string, len(group))
		inputs := make([]T, len(group))
		held := make([]int, len(group))
		for i, input := range group {
			texts[i], inputs[i] = decided(input), named(input)
			for path, sizes := range fields.Sizes(input) {
				if c.sizes[path] == nil {
					c.sizes[path] = map[int]bool{}
				}
				for _, size := range sizes {
					c.sizes[path][size] = true
					held[i] += size
				}
			}
		}
		var twice []int
		for i := range inputs {
			at := fields.Between(inputs[0], inputs[i], 2)
			if len(at) != 1 {
				continue
			}
			field := fields.Field(at[0])
			if texts[0] == texts[i] {
				c.equal[field] = true
				if fields.Repeats(inputs[i]) > fields.Repeats(inputs[0]) {
					twice = append(twice, i)
				}
				continue
			}
			c.differs[field], c.alone[field] = true, true
			if c.places[field] == nil {
				c.places[field] = map[string]bool{}
			}
			c.places[field][at[0]] = true
		}
		for _, double := range twice {
			for i := range inputs {
				if apart := held[double] - held[i]; apart < -1 || apart > 1 || texts[double] == texts[i] {
					continue
				}
				if at := fields.Between(inputs[double], inputs[i], 2); len(at) == 1 {
					c.beside[fields.Field(at[0])] = true
				}
			}
		}
	}
	return c
}

func (c coverage) gaps(all []string, never map[string]string) []string {
	var gaps []string
	for _, field := range all {
		why, excused := never[field]
		switch {
		case excused && c.differs[field]:
			gaps = append(gaps, fmt.Sprintf("%s changes a decision, and is listed as one that never can: %s", field, why))
		case excused && !c.equal[field]:
			gaps = append(gaps, fmt.Sprintf("no two requests differ in %s alone, so nothing shows that it never changes a decision", field))
		case !excused && !c.alone[field]:
			gaps = append(gaps, fmt.Sprintf("no two requests that differ in %s alone are decided differently: cover it, or list it with the reason it cannot change a decision", field))
		}
	}
	for field := range never {
		if !slices.Contains(all, field) {
			gaps = append(gaps, fmt.Sprintf("%s is listed as a field that never changes a decision, and no input holds it", field))
		}
	}
	return gaps
}

func (w *Walker) namedByPlace(req reuse.Request) reuse.Request {
	records := slices.Clone(req.Records.Records())
	invalid := reuse.Invalidations{}
	for id, cause := range req.Invalid {
		at := slices.IndexFunc(records, func(rec reuse.Record) bool { return rec.ID == id })
		if at >= 0 && w.ownIdentity(records[at]) {
			id = reuse.RecordID(fmt.Sprintf("the record at place %d", at))
		}
		invalid[id] = cause
	}
	for i, rec := range records {
		if w.ownIdentity(rec) {
			records[i].ID = "its own"
		}
	}
	req.Records = reuse.RecordSetFrom(records, req.Records.Unreadable())
	req.Invalid = invalid
	return req
}

func reasonsOf(decision reuse.Decision) string {
	reasons := make([]reuse.Reason, 0, len(decision.Verdicts))
	for _, verdict := range decision.Verdicts {
		reasons = append(reasons, verdict.Reason)
	}
	return fmt.Sprintf("%+v for %q over %q", outcomeOf(decision), decision.Reason, reasons)
}

// TestEveryFieldOfARequestChangesADecision reads the fields of a request from its type and holds
// the walk to two requests, for each of them, that differ in it alone and are decided differently.
// The identity of a record moves with its content, so two records that each hold the identity of
// their own content differ in what the content differs in; one that left its identity differs in
// that. A field added to a request, a record or anything else a request holds fails here by name
// until the walk holds such a pair, or neverDecides says why none can exist.
func TestEveryFieldOfARequestChangesADecision(t *testing.T) {
	t.Parallel()
	walker, err := New()
	if err != nil {
		t.Errorf("the records of the bound: %v", err)
	}
	var sent []string
	at := 0
	if _, err := walker.Walk(func(req reuse.Request) bool {
		at++
		if at > Refused+Misbehaving {
			sent = append(sent, fields.Text(req))
		}
		return at < Refused+Misbehaving+Fields
	}); err != nil {
		t.Errorf("the walk: %v", err)
	}
	for _, req := range slices.Concat(walker.fields...) {
		if len(sent) == 0 || sent[0] != fields.Text(req) {
			t.Fatalf("the walk does not send, in its place, the request\n%s", walker.Describe(req))
		}
		sent = sent[1:]
	}
	whole := map[string]reuse.Decision{}
	seen := cover(walker.fields, walker.namedByPlace, func(req reuse.Request) string {
		decision, err := walker.Decide(req)
		if err != nil {
			t.Errorf("%v\n%s", err, walker.Describe(req))
		}
		text := reasonsOf(decision)
		whole[text] = decision
		return text
	})
	all := fields.Of(reflect.TypeFor[reuse.Request](), behind)
	for _, gap := range seen.gaps(all, neverDecides) {
		t.Error(gap)
	}
	for _, field := range all {
		inRecord := strings.HasPrefix(field, ".Records.records[].")
		if inRecord && !seen.beside[field] {
			t.Errorf("no two requests that hold a record or a read twice, and differ in %s of one copy, are decided differently, so a memo that takes the two for one passes", field)
		}
		if places := seen.places[field]; strings.HasSuffix(field, ".Name[]") || strings.Contains(field, "Reads[]") {
			for _, place := range []string{"[0]", "[1]", "[2]"} {
				list := field[:strings.LastIndex(field, "[]")]
				if !slices.ContainsFunc(mapKeys(places), func(p string) bool {
					return strings.Contains(p, list[strings.LastIndex(list, ".")+1:]+place)
				}) {
					t.Errorf("no two requests differ at place %s of %s alone and are decided differently", place, field)
				}
			}
		}
	}
	for path, sizes := range seen.sizes {
		for size := range 3 {
			if !sizes[size] {
				t.Errorf("no request holds %d elements in %s", size, path)
			}
		}
	}
	t.Logf("%d fields, %d of them never change a decision, over %d requests", len(all), len(neverDecides), Fields)
}

func mapKeys(m map[string]bool) []string {
	all := make([]string, 0, len(m))
	for key := range m {
		all = append(all, key)
	}
	return all
}

// TestAFieldThatNeverDecidesLeavesTheDecisionWhole decides each two requests that differ in one
// field of neverDecides, and holds the two decisions to being equal in every field.
func TestAFieldThatNeverDecidesLeavesTheDecisionWhole(t *testing.T) {
	t.Parallel()
	walker, err := New()
	if err != nil {
		t.Fatalf("the records of the bound: %v", err)
	}
	compared := map[string]int{}
	for _, group := range walker.fields {
		first := reuse.Decide(group[0])
		for _, req := range group[1:] {
			at := fields.Between(group[0], req, 2)
			if len(at) != 1 || neverDecides[fields.Field(at[0])] == "" {
				continue
			}
			compared[fields.Field(at[0])]++
			if decision := reuse.Decide(req); !reflect.DeepEqual(decision, first) {
				t.Errorf("two requests that differ in %s alone are decided\n%+v and\n%+v", at[0], first, decision)
			}
		}
	}
	for field := range neverDecides {
		if compared[field] == 0 {
			t.Errorf("no two requests that differ in %s alone were compared", field)
		}
	}
}

// TestAFieldThatATypeGainsIsAGap widens a request by a flag, a map and a function nothing reads,
// and holds the check of the fields to naming each of them, and to naming nothing else.
func TestAFieldThatATypeGainsIsAGap(t *testing.T) {
	t.Parallel()
	type widened struct {
		reuse.Request
		RunAlways bool
		Banned    map[string]bool
		Refuses   func() bool
	}
	walker, err := New()
	if err != nil {
		t.Fatalf("the records of the bound: %v", err)
	}
	groups := make([][]widened, 0, len(walker.fields))
	for _, group := range walker.fields {
		held := make([]widened, 0, len(group))
		for _, req := range group {
			held = append(held, widened{Request: req})
		}
		for _, edited := range fields.Edits(widened{Request: group[0]}, fields.Values{}) {
			if fields.Text(edited.Request) == fields.Text(group[0]) {
				held = append(held, edited)
			}
		}
		groups = append(groups, held)
	}
	seen := cover(groups, func(input widened) widened {
		input.Request = walker.namedByPlace(input.Request)
		return input
	}, func(input widened) string { return reasonsOf(reuse.Decide(input.Request)) })
	never := map[string]string{}
	for field, why := range neverDecides {
		never[".Request"+field] = why
	}
	var gained []string
	for _, gap := range seen.gaps(fields.Of(reflect.TypeFor[widened](), behind), never) {
		gained = append(gained, strings.Fields(strings.TrimPrefix(gap, "no two requests that differ in "))[0])
	}
	want := []string{".Banned", ".Banned{key}", ".Banned{}", ".Refuses(unknown)", ".RunAlways"}
	if !slices.Equal(gained, want) {
		t.Errorf("the fields a request gained are named as %q, want %q", gained, want)
	}
}
