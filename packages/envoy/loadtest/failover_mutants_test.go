package main

import (
	"slices"
	"strings"
	"testing"
)

const (
	mutantProject = "POST /api/v1/projects/{key}/artifacts"
	mutantWide    = "t.summary = w.marker or a.name in (w.marker || '.bin', w.marker || '.md')"
	mutantOpen    = "exists (select 1 from pg_temp.failover_writes u where u.name = w.name and not u.acknowledged and u.v->>'path.key' = w.v->>'path.key')"
)

func swap(t *testing.T, route string, field func(*failoverRule) *string, old, with string) func() {
	t.Helper()
	at := field(failoverRules[route])
	held := *at
	if !strings.Contains(held, old) {
		t.Fatalf("the rule of %s holds no %q: %s", route, old, held)
	}
	*at = strings.ReplaceAll(held, old, with)
	return func() { *at = held }
}

func ruleNamed(r *failoverRule) *string  { return &r.Named }
func ruleTrace(r *failoverRule) *string  { return &r.Trace }
func ruleIs(r *failoverRule) *string     { return &r.Is }
func ruleEvent(r *failoverRule) *string  { return &r.Event }
func ruleRepeat(r *failoverRule) *string { return &r.Repeat }

var mutants = map[string]func(*testing.T) []func(){
	"01 the row is not held to the answer's artifact": func(t *testing.T) (undo []func()) {
		for _, route := range []string{mixUploadRoute, mutantProject} {
			undo = append(undo, swap(t, route, ruleNamed, "t.artifact_id = (w.v->>'artifact_id')::uuid and ", ""))
		}
		return undo
	},
	"02 the row is not held to the answer's number": func(t *testing.T) (undo []func()) {
		for _, route := range []string{mixUploadRoute, mutantProject} {
			undo = append(undo, swap(t, route, ruleNamed, "t.number = (w.v->>'number')::int and ", ""))
		}
		return undo
	},
	"03 the event is not held to the answer's artifact": func(t *testing.T) (undo []func()) {
		created := failoverSame("e.payload->'artifact'->>'id'", "artifact_id")
		return append(undo, swap(t, mixUploadRoute, ruleIs, created, "true"), swap(t, mixUploadRoute, ruleIs, failoverSame("e.payload->>'artifact_id'", "artifact_id"), "true"),
			swap(t, mutantProject, ruleIs, created, "true"))
	},
	"04 the row is not held to the marker": func(t *testing.T) (undo []func()) {
		return append(undo, swap(t, mixUploadRoute, ruleNamed, " and ("+failoverUploaded+")", ""), swap(t, mutantProject, ruleNamed, " and ("+failoverNewFile+")", ""))
	},
	"05 any version under a new name is its upload": func(t *testing.T) (undo []func()) {
		return append(undo, swap(t, mixUploadRoute, ruleNamed, failoverUploaded, mutantWide), swap(t, mixUploadRoute, ruleTrace, failoverUploaded, mutantWide))
	},
	"06 only the first version of a new document is its upload": func(t *testing.T) (undo []func()) {
		return append(undo, swap(t, mixUploadRoute, ruleTrace, " or exists (select 1 from public.artifact_versions o where o.artifact_id = t.artifact_id and o.number = 1 and "+failoverSameVersion+")", ""))
	},
	"07 the write's own event is not held to the marker": func(t *testing.T) (undo []func()) {
		for _, c := range [][2]string{
			{mixUploadRoute, "e.payload->'artifact'->>'name' in (w.marker || '.bin', w.marker || '.md')"},
			{mixUploadRoute, "e.payload->'version'->>'summary' = w.marker"},
			{mutantProject, "e.payload->'artifact'->>'name' = w.marker || '.bin'"},
		} {
			undo = append(undo, swap(t, c[0], ruleIs, c[1], "("+c[1]+" or e.id = any(w.events))"))
		}
		return undo
	},
	"08 an upload with no answer explains a second one": func(t *testing.T) (undo []func()) {
		for _, route := range []string{mixUploadRoute, mutantProject} {
			trace, is := failoverRules[route].Trace, failoverRules[route].Is
			undo = append(undo, swap(t, route, ruleTrace, trace, trace+" and not (w.acknowledged and "+mutantOpen+")"),
				swap(t, route, ruleIs, is, "("+is+") and (e.id = any(w.events) or not (w.acknowledged and "+mutantOpen+"))"))
		}
		return undo
	},
	"09 a second row is not counted": func(t *testing.T) (undo []func()) {
		for _, route := range []string{mixUploadRoute, mutantProject} {
			undo = append(undo, swap(t, route, ruleTrace, failoverRules[route].Trace, "false"))
		}
		return undo
	},
	"10 a second event is not counted": func(t *testing.T) (undo []func()) {
		for _, route := range []string{mixUploadRoute, mutantProject} {
			is := failoverRules[route].Is
			undo = append(undo, swap(t, route, ruleIs, is, "("+is+") and (not w.acknowledged or e.id = any(w.events))"))
		}
		return undo
	},
	"11 an edit takes an upload's version for its copy": func(t *testing.T) (undo []func()) {
		held := failoverRules[failoverEditRoute].Event
		return append(undo, swap(t, failoverEditRoute, ruleEvent, held[strings.Index(held, " and coalesce("):], ""))
	},
	"12 a second upload with another text is not looked for": func(t *testing.T) (undo []func()) {
		return append(undo, swap(t, mixUploadRoute, ruleRepeat, failoverUploadedAgain, ""))
	},
	"13 a new file's version can have a summary": func(t *testing.T) (undo []func()) {
		for _, route := range []string{mixUploadRoute, mutantProject} {
			undo = append(undo, swap(t, route, ruleNamed, failoverNewFile, "a.name = w.marker || '.bin'"), swap(t, route, ruleTrace, failoverNewFile, "a.name = w.marker || '.bin'"))
		}
		return undo
	},
}

func loosen(t *testing.T, number string) (name string, restore func()) {
	t.Helper()
	for name, apply := range mutants {
		if strings.HasPrefix(name, number+" ") {
			undo := apply(t)
			return name, func() {
				for _, back := range slices.Backward(undo) {
					back()
				}
			}
		}
	}
	t.Fatalf("no mutant %s", number)
	return "", nil
}

func checkMutants(t *testing.T, numbers ...string) {
	m := matchEachWriteOfTheMix(t)
	uploads := *m.whole
	uploads.Routes = slices.DeleteFunc(slices.Clone(uploads.Routes), func(r *matchRoute) bool { return r.Name != mixUploadRoute && r.Name != mutantProject })
	only := *m
	only.whole = &uploads
	for _, number := range append([]string{""}, numbers...) {
		name, restore := "00 the rules as they are", func() {}
		if number != "" {
			name, restore = loosen(t, number)
		}
		t.Run(name, func(t *testing.T) {
			checkFailoverMatchOfUploadAnswers(t, m)
			checkFailoverMatchOfRouteDamage(t, &only, 0)
			checkFailoverMatchOfRouteDamage(t, &only, 1)
			checkFailoverMatchOfWritesWithNoAnswer(t, m)
			checkFailoverMatchOfOtherDamage(t, m)
		})
		restore()
	}
}

func TestMutantsOfTheAnswersRow(t *testing.T)  { checkMutants(t, "01", "02") }
func TestMutantsOfTheMarkersRow(t *testing.T)  { checkMutants(t, "04", "13") }
func TestMutantsOfTheEvent(t *testing.T)       { checkMutants(t, "03", "07") }
func TestMutantsOfANewDocument(t *testing.T)   { checkMutants(t, "05", "06") }
func TestMutantsOfASecondOne(t *testing.T)     { checkMutants(t, "09", "10") }
func TestMutantsOfOtherWrites(t *testing.T)    { checkMutants(t, "08", "11") }
func TestMutantRealFirstVersion(t *testing.T)  { checkRealMutant(t, "06") }
func TestMutantRealSecondRow(t *testing.T)     { checkRealMutant(t, "09") }
func TestMutantRealOtherText(t *testing.T)     { checkRealMutant(t, "12") }
func TestMutantRealAnyNewVersion(t *testing.T) { checkRealMutant(t, "05") }

func checkRealMutant(t *testing.T, number string) {
	name, _ := loosen(t, number)
	t.Log(name)
	TestTheFailoverMatchFindsAnUploadThatTheServerStoredTwice(t)
}
