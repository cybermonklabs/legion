//go:build testhooks

package routes_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

type clearedText struct {
	Text string
	Null bool
}

func (text *clearedText) UnmarshalJSON(data []byte) error {
	if string(data) == "null" {
		text.Null = true
		return nil
	}
	return json.Unmarshal(data, &text.Text)
}

type markClaim struct {
	Claim clearedText `json:"claim"`
}

type markName struct {
	Name string `json:"name"`
}

type markClaimPost struct {
	Kind   string `json:"kind" enum:"claim"`
	Number int64  `json:"number"`
	markClaim
}

type markNamePost struct {
	Kind   string `json:"kind" enum:"name"`
	Number int64  `json:"number"`
	markName
}

type echo struct {
	Entry  string `json:"entry"`
	Number string `json:"number"`
	Body   string `json:"body"`
	Query  string `json:"query"`
}

func echoed(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	core.WriteJSON(w, http.StatusOK, echo{Entry: r.Pattern, Number: r.PathValue("number"), Body: string(body), Query: r.URL.RawQuery})
}

func marksRow() core.RouteRowForTest {
	claim := faultEntry(http.MethodPost, "/issues/{key}/made-up-claims/{number}", markClaim{})
	name := faultEntry(http.MethodPost, "/issues/{key}/made-up-names/{number}", markName{})
	claim.Handler, name.Handler = echoed, echoed
	numbered := map[string]string{"key": "node", "number": "number"}
	return core.RouteRowForTest{
		Method: http.MethodPost, Pattern: "/made-up-marks/{node}", Versions: core.OnlyV2ForAPI, Shape: claim.Shape,
		Body: core.RequestBodyForAPI{Kind: core.BodyKindUnionForAPI, Arms: map[string]reflect.Type{
			"claim": reflect.TypeFor[markClaimPost](), "name": reflect.TypeFor[markNamePost](),
		}},
		By:    core.CaseChoice{Value: "kind"},
		Cases: core.Cases{"claim": {Entry: claim, Path: numbered}, "name": {Entry: name, Path: numbered}},
	}
}

type holderPost struct {
	Claim  clearedText `json:"claim"`
	Colour *string     `json:"colour"`
}

func holdersRow() core.RouteRowForTest {
	held := faultEntry(http.MethodPost, "/issues/{key}/made-up-holders", holderPost{})
	freed := faultEntry(http.MethodPost, "/issues/{key}/made-up-releases", struct{}{})
	held.Handler, freed.Handler = echoed, echoed
	return core.RouteRowForTest{
		Method: http.MethodPost, Pattern: "/made-up-holders/{key}", Versions: core.OnlyV2ForAPI, Shape: held.Shape,
		Body: core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: holderPost{}},
		By: core.CaseChoice{Fields: []string{"claim", "colour"}, Names: []string{"held", "freed"},
			Pick: func(_ *http.Request, sent *core.CaseFields, _ func() (model.Viewer, error)) (string, error) {
				switch {
				case sent.Null("claim"):
					return "freed", nil
				case sent.Has("claim"):
					return "held", nil
				}
				return "", sent.Refuse("claim", "claim is required")
			}},
		Cases: core.Cases{"held": {Entry: held}, "freed": {Entry: freed, Takes: []string{"claim"}}},
	}
}

type noticeQuery struct {
	Issue *string `query:"issue"`
}

func noticesRow() core.RouteRowForTest {
	entry := faultEntry(http.MethodPost, "/issues/{key}/made-up-notices", faultNote{})
	entry.Handler = echoed
	return core.RouteRowForTest{
		Method: http.MethodPost, Pattern: "/made-up-notices", Versions: core.OnlyV2ForAPI, Shape: entry.Shape, Query: noticeQuery{}, Body: entry.Body,
		Cases: core.Cases{"notice": {Entry: entry, Path: map[string]string{"key": "issue"}}},
	}
}

// A field that the chosen case does not take is never dropped in silence, and what the switch takes
// for a path value or leaves for the entry arrives as it was sent.
func TestASwitchHandsEachFieldToItsCaseOrRefusesIt(t *testing.T) {
	t.Parallel()
	rig := newSwitchRig(t)
	rig.Handler = testserver.BesideRows(rig.Served, rig.Handler, marksRow(), holdersRow(), noticesRow())
	marks, holders, notices := "/api/v2/made-up-marks/"+rig.issue, "/api/v2/made-up-holders/"+rig.issue, "/api/v2/made-up-notices?issue="+rig.issue
	for _, sent := range []struct {
		name, target, body, code string
		words                    []string
		want                     echo
	}{
		{name: "a number for the path", target: marks, body: `{"kind":"claim","number":12,"claim":"me"}`,
			want: echo{Entry: "POST /api/v2/issues/{key}/made-up-claims/{number}", Number: "12", Body: `{"claim":"me"}`}},
		{name: "a null that the case takes", target: marks, body: `{"kind":"claim","number":12,"claim":null}`,
			want: echo{Entry: "POST /api/v2/issues/{key}/made-up-claims/{number}", Number: "12", Body: `{"claim":null}`}},
		{name: "a null that only another case takes", target: marks, body: `{"kind":"name","number":12,"name":"A","claim":null}`,
			code: "INVALID_BODY", words: []string{"claim is taken with kind claim, and not with kind name"}},
		{name: "such a null in another spelling", target: marks, body: `{"kind":"name","number":12,"name":"A","Claim":null}`,
			code: "INVALID_BODY", words: []string{"Claim is taken with kind claim, and not with kind name"}},
		{name: "a fraction as number", target: marks, body: `{"kind":"name","number":1.0,"name":"A"}`, code: "INVALID_BODY", words: []string{"number must be a whole number"}},
		{name: "a power as number", target: marks, body: `{"kind":"name","number":1e0,"name":"A"}`, code: "INVALID_BODY", words: []string{"number must be a whole number"}},
		{name: "a text as number", target: marks, body: `{"kind":"name","number":"12","name":"A"}`, code: "INVALID_BODY", words: []string{"number must be a whole number"}},
		{name: "a truth as number", target: marks, body: `{"kind":"name","number":true,"name":"A"}`, code: "INVALID_BODY", words: []string{"number must be a whole number"}},
		{name: "the value of the path in the body too", target: marks, body: `{"kind":"name","number":12,"name":"A","node":"` + rig.issue + `"}`,
			code: "INVALID_BODY", words: []string{"node stands in the body"}},
		{name: "the value of the path in the query too", target: marks + "?node=" + rig.issue, body: `{"kind":"name","number":12,"name":"A"}`, code: "QUERY_KEY_UNKNOWN", words: []string{"node"}},
		{name: "a member in the query", target: marks + "?number=12", body: `{"kind":"name","number":12,"name":"A"}`, code: "QUERY_KEY_UNKNOWN", words: []string{"number"}},

		{name: "a try in the body of a route without one", target: marks, body: `{"kind":"name","number":12,"name":"A","dry_run":true}`, code: "INVALID_BODY", words: []string{"dry_run is a parameter of the query"}},
		{name: "such a try in another spelling", target: marks, body: `{"kind":"name","number":12,"name":"A","Dry_Run":true}`, code: "INVALID_BODY", words: []string{"dry_run is a parameter of the query"}},
		{name: "such a try beside a choice by fields", target: holders, body: `{"claim":"me","dry_run":true}`, code: "INVALID_BODY", words: []string{"dry_run is a parameter of the query"}},

		{name: "a target in the query", target: notices, body: `{"text":"Hello."}`, want: echo{Entry: "POST /api/v2/issues/{key}/made-up-notices", Body: `{"text":"Hello."}`}},
		{name: "two targets in the query", target: notices + "&issue=" + rig.other, body: `{"text":"Hello."}`, code: "INVALID_QUERY", words: []string{"issue is given 2 times"}},
		{name: "a second target in the body", target: notices, body: `{"text":"Hello.","issue":"` + rig.other + `"}`, code: "INVALID_BODY", words: []string{"issue stands in the body"}},
		{name: "such a target in another spelling", target: notices, body: `{"text":"Hello.","ISSUE":"` + rig.other + `"}`, code: "INVALID_BODY", words: []string{"issue stands in the body"}},

		{name: "a choice that a null makes", target: holders, body: `{"claim":null}`,
			want: echo{Entry: "POST /api/v2/issues/{key}/made-up-releases", Body: `{}`}},
		{name: "two fields of the choice that the entry reads", target: holders, body: `{"claim":"me","colour":"red"}`,
			want: echo{Entry: "POST /api/v2/issues/{key}/made-up-holders", Body: `{"claim":"me","colour":"red"}`}},
		{name: "a field of the choice that its case does not take", target: holders, body: `{"claim":null,"colour":"red"}`,
			code: "INVALID_BODY", words: []string{"colour is taken with held, and not with freed"}},
		{name: "no field of the choice", target: holders, body: `{}`, code: "INVALID_BODY", words: []string{"claim is required"}},
		{name: "a zero byte in a field of the choice", target: holders, body: `{"claim":"me\u0000"}`, code: "NUL_CHARACTER", words: []string{"claim"}},
	} {
		answer := rig.post(t, sent.target, sent.body, "")
		if sent.code != "" {
			requireRefused(t, sent.name, answer, http.StatusBadRequest, sent.code, sent.words...)
			continue
		}
		if answer.Code != http.StatusOK {
			t.Errorf("%s: answered %d %s, want 200", sent.name, answer.Code, answer.Body.String())
			continue
		}
		if got := apitest.DecodeBody[echo](t, answer); got != sent.want {
			t.Errorf("%s: the entry read %+v, want %+v", sent.name, got, sent.want)
		}
	}
}

// A request that asks for a try in a word that nothing reads is refused and not taken for the
// write, in a body and in the form of an upload. At an address without cases it stays as it was.
func TestATryInAWordThatNothingReadsWritesNothing(t *testing.T) {
	t.Parallel()
	rig := newSwitchRig(t)
	var writes atomic.Int32
	upload := testserver.ServedRow(t, rig.Served, http.MethodPost, "/issues/{key}/artifacts")
	rig.Handler = testserver.BesideRows(rig.Served, rig.Handler, triedPosts(&writes), core.RouteRowForTest{
		Method: http.MethodPost, Pattern: "/made-up-files", Versions: core.OnlyV2ForAPI, Shape: upload.Shape, Body: upload.Body, List: upload.List,
		Query: testserver.WithParameters(upload.Query, "issue"),
		Cases: core.Cases{"issue": {Entry: upload, Path: map[string]string{"key": "issue"}}},
	})
	files := func() int { return int(apitest.CountRows(t, rig.Database, `select count(*) from artifacts`)) }
	send := func(target, word string, form bool) *httptest.ResponseRecorder {
		t.Helper()
		name := uuid.NewString() + ".md"
		contents := map[string]string{"name": name, "content": "# One\n"}
		if word != "" {
			contents[word] = "true"
		}
		encoded, err := json.Marshal(contents)
		if err != nil {
			t.Fatal(err)
		}
		request := httptest.NewRequest(http.MethodPost, target, strings.NewReader(string(encoded)))
		request.Header.Set("Content-Type", "application/json")
		if form {
			delete(contents, "content")
			body, contentType, err := apitest.MultipartUpload(contents, name, "text/markdown", []byte("# One\n"))
			if err != nil {
				t.Fatal(err)
			}
			request = httptest.NewRequest(http.MethodPost, target, body)
			request.Header.Set("Content-Type", contentType)
		}
		return rig.Serve(apitest.WithPerson(request, apitest.BrokerTestPerson))
	}
	const said = "dry_run is a parameter of the query, and nothing was written"
	before, here, there := files(), "/api/v2/made-up-files?issue="+rig.issue, "/api/v2/issues/"+rig.issue+"/artifacts"
	for _, word := range []string{"dry_run", "Dry_Run", "DRY_RUN", "dryRun", "dryrun", "dry-run"} {
		requireRefused(t, "a note with "+word, rig.post(t, "/api/v2/made-up-posts", `{"kind":"note","issue":"`+rig.issue+`","text":"Hello.","`+word+`":true}`, ""),
			http.StatusBadRequest, "INVALID_BODY", said)
		for _, form := range []bool{false, true} {
			requireRefused(t, "an upload with "+word, send(here, word, form), http.StatusBadRequest, "INVALID_BODY", said)
		}
	}
	for _, word := range []string{"issue", "ISSUE"} {
		for _, form := range []bool{false, true} {
			requireRefused(t, "an upload with a second target in "+word, send(here, word, form), http.StatusBadRequest, "INVALID_BODY", "issue stands in the body; send it in the query alone")
		}
	}
	if after := files(); writes.Load() != 0 || after != before {
		t.Errorf("the refused requests wrote %d notes and %d files", writes.Load(), after-before)
	}
	for _, form := range []bool{false, true} {
		for target, word := range map[string]string{here: "", there: "dryRun"} {
			if answer := send(target, word, form); answer.Code/100 != 2 {
				t.Errorf("an upload to %s with %q (a form: %v): answered %d %s, want it stored", target, word, form, answer.Code, answer.Body.String())
			}
		}
	}
}

// A removal reads no body of its own, and at an address with cases a body that asks for a try, names
// another case or another target stops it: it would remove something all the same. A body that says
// nothing of these, or is none, is left alone as at any other address.
func TestASwitchLooksAtTheBodyOfARemoval(t *testing.T) {
	t.Parallel()
	rig := newSwitchRig(t)
	var removals atomic.Int32
	entry := faultEntry(http.MethodDelete, "/issues/{key}/made-up-notes", nil)
	entry.Handler = func(w http.ResponseWriter, _ *http.Request) {
		removals.Add(1)
		core.WriteJSON(w, http.StatusOK, []string{})
	}
	rig.Handler = testserver.BesideRows(rig.Served, rig.Handler, core.RouteRowForTest{
		Method: http.MethodDelete, Pattern: "/made-up-notes/{key}", Versions: core.OnlyV2ForAPI, Shape: entry.Shape, Cases: core.Cases{"note": {Entry: entry}},
	}, core.RouteRowForTest{
		Method: http.MethodDelete, Pattern: "/made-up-notes", Versions: core.OnlyV2ForAPI, Shape: entry.Shape,
		Query: testserver.WithParameters(testserver.WithKinds(nil, "note"), "issue"), By: core.CaseChoice{Value: "kind"},
		Cases: core.Cases{"note": {Entry: entry, Path: map[string]string{"key": "issue"}}},
	})
	remove := func(target, body string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodDelete, target, strings.NewReader(body))
		return rig.Serve(apitest.WithPerson(request, apitest.BrokerTestPerson))
	}
	const try = "dry_run is a parameter of the query, and nothing was written"
	for address, refused := range map[string]map[string]string{
		"/api/v2/made-up-notes/" + rig.issue: {
			`{"dry_run":true}`: try, `{"reason":"Old.","dryRun":true}`: try, `{"key":"another"}`: "key stands in the body; send it in the path alone",
		},
		"/api/v2/made-up-notes?kind=note&issue=" + rig.issue: {
			`{"dry_run":true}`: try, `{"kind":"vote"}`: "kind stands in the body; send it in the query alone", `{"Issue":"another"}`: "issue stands in the body; send it in the query alone",
		},
	} {
		for body, words := range refused {
			requireRefused(t, address+" with "+body, remove(address, body), http.StatusBadRequest, "INVALID_BODY", words)
		}
		requireRefused(t, address+" with a body that is too long", remove(address, `{"reason":"`+strings.Repeat("a", int(core.MaxJSONRequestBytesForTest))+`"}`),
			http.StatusRequestEntityTooLarge, "REQUEST_TOO_LARGE")
		if ran := removals.Swap(0); ran != 0 {
			t.Errorf("%s: %d of the refused removals ran", address, ran)
		}
		for _, body := range []string{"", "{}", `{"reason":"Old."}`, "no JSON"} {
			if answer := remove(address, body); answer.Code != http.StatusOK || removals.Swap(0) != 1 {
				t.Errorf("%s with the body %q: answered %d %s, want one removal", address, body, answer.Code, answer.Body.String())
			}
		}
	}
}

type partQuery struct {
	Parts []string `query:"parts,comma" enum:"rows,faults"`
	Names []string `query:"names,comma"`
	Place *string  `query:"place"`
}

type partFaultsQuery struct {
	Parts []string `query:"parts,comma" enum:"rows,faults"`
	Place *string  `query:"place"`
}

func partsRow(pattern, named string, by core.CaseChoice) core.RouteRowForTest {
	entry := func(pattern string) core.RouteRowForTest {
		row := testserver.MadeUpRow()
		row.Pattern, row.Versions, row.List = pattern, core.OnlyV2ForAPI, core.ListBoundsForTest{}
		row.Sight, row.Handler = core.SightOpenOnlyForAPI, echoed
		return row
	}
	faults := core.Case{Entry: entry("/made-up-faults")}
	faults.Entry.Query = partFaultsQuery{}
	one := core.Case{Entry: entry("/made-up-rows/{number}"), Path: map[string]string{"number": "names"}}
	if by.Pick != nil {
		one.Takes = []string{"parts"}
	}
	return core.RouteRowForTest{
		Method: http.MethodGet, Pattern: pattern, Versions: core.OnlyV2ForAPI, Query: partQuery{}, Shape: one.Entry.Shape,
		By: by, Cases: core.Cases{named: one, "faults": faults},
	}
}

func pickOfParts(_ *http.Request, sent *core.CaseFields, _ func() (model.Viewer, error)) (string, error) {
	switch names := sent.Text("names"); {
	case !slices.Contains(strings.Split(sent.Text("parts"), ","), "rows"):
		return "faults", nil
	case strings.Contains(names, ","):
		return "", sent.Refuse("names", "one name goes with rows, and this request sends %s", names)
	}
	return "rows", nil
}

// A list that the address states with commas is one list however often a request sends it, for a Pick
// that reads it. A parameter that names the case by its value or by being there, that no Pick reads, or
// that holds one value is still refused when it is sent twice.
func TestASwitchReadsAListThatIsSentInPartsForItsPickAlone(t *testing.T) {
	t.Parallel()
	rig := newSwitchRig(t)
	names := []string{"rows", "faults"}
	rig.Handler = testserver.BesideRows(rig.Served, rig.Handler,
		partsRow("/made-up-picked", "rows", core.CaseChoice{Fields: []string{"parts", "names", "place"}, Names: names, Pick: pickOfParts}),
		partsRow("/made-up-unread", "rows", core.CaseChoice{Fields: []string{"parts"}, Names: names, Pick: pickOfParts}),
		partsRow("/made-up-valued", "rows", core.CaseChoice{Value: "parts"}),
		partsRow("/made-up-sent", "names", core.CaseChoice{Sent: []string{"names"}, None: "faults"}))
	const rows, faults = "GET /api/v2/made-up-rows/{number}", "GET /api/v2/made-up-faults"
	for _, sent := range []struct {
		target, refusal string
		want            echo
	}{
		{target: "picked?parts=rows,faults&names=a", want: echo{Entry: rows, Number: "a"}},
		{target: "picked?parts=rows&parts=faults&names=a", want: echo{Entry: rows, Number: "a"}},
		{target: "picked?parts=faults&parts=rows&names=a", want: echo{Entry: rows, Number: "a"}},
		{target: "picked?parts=rows&names=a,b", refusal: "one name goes with rows, and this request sends a,b"},
		{target: "picked?parts=rows&names=a&names=b", refusal: "one name goes with rows, and this request sends a,b"},
		{target: "picked?parts=faults&parts=faults", want: echo{Entry: faults, Query: "parts=faults&parts=faults"}},
		{target: "picked?place=here&place=there", refusal: "place is given 2 times; it holds one value"},
		{target: "unread?parts=rows&parts=faults&names=a", want: echo{Entry: rows, Number: "a"}},
		{target: "unread?parts=rows&names=a&names=b", refusal: "names is given 2 times; it holds one value"},
		{target: "valued?parts=rows&names=a", want: echo{Entry: rows, Number: "a"}},
		{target: "valued?parts=rows&parts=rows&names=a", refusal: "parts is given 2 times; it holds one value"},
		{target: "sent?names=a", want: echo{Entry: rows, Number: "a"}},
		{target: "sent?names=a&names=b", refusal: "names is given 2 times; it holds one value"},
	} {
		answer := rig.Serve(apitest.WithPerson(httptest.NewRequest(http.MethodGet, "/api/v2/made-up-"+sent.target, nil), apitest.BrokerTestPerson))
		if sent.refusal != "" {
			requireRefused(t, sent.target, answer, http.StatusBadRequest, "INVALID_QUERY", sent.refusal)
			continue
		}
		if answer.Code != http.StatusOK {
			t.Errorf("%s: answered %d %s, want 200", sent.target, answer.Code, answer.Body.String())
			continue
		}
		if got := apitest.DecodeBody[echo](t, answer); got != sent.want {
			t.Errorf("%s: the entry read %+v, want %+v", sent.target, got, sent.want)
		}
	}
}

type colouredCount struct {
	Colour string `json:"colour"`
	faultNote
}

// A key belongs to the request with its case: the same words for another case are another request.
// And a member that only a try takes is refused with the name of that try.
func TestASwitchTellsTheCasesApartForAKeyAndForATry(t *testing.T) {
	t.Parallel()
	rig := newSwitchRig(t)
	var writes atomic.Int32
	row := triedPosts(&writes)
	row.Body.Arms["count"] = reflect.TypeFor[struct {
		Kind  string `json:"kind" enum:"count"`
		Issue string `json:"issue"`
		colouredCount
	}]()
	changeDry(&row, "count", func(held *core.Case) { held.Entry.Body.Type = colouredCount{} })
	rig.Handler = testserver.BesideRows(rig.Served, rig.Handler, row)
	post := func(kind, more, key string) *httptest.ResponseRecorder {
		return rig.post(t, "/api/v2/made-up-posts", `{"kind":"`+kind+`","issue":"`+rig.issue+`","text":"Hello."`+more+`}`, key)
	}
	key := uuid.NewString()
	if first := post("note", "", key); first.Code != http.StatusOK || writes.Load() != 1 {
		t.Fatalf("a note: answered %d %s after %d writes", first.Code, first.Body.String(), writes.Load())
	}
	requireRefused(t, "a paint of the same words under the key of the note", post("paint", "", key), http.StatusUnprocessableEntity, contracts.IdempotencyKeyReused)
	requireRefused(t, "a note with a member that only a try takes", post("note", `,"colour":"red"`, ""), http.StatusBadRequest, "INVALID_BODY",
		"colour is taken with a dry run of kind count, and not with kind note")
	if writes.Load() != 1 {
		t.Errorf("%d writes, want the one of the note", writes.Load())
	}
}

// A client that waits to be told to send its body reads the refusal of one that is too long, as at
// the address of the case.
func TestASwitchTellsAWaitingClientThatItsBodyIsTooLong(t *testing.T) {
	t.Parallel()
	rig := newSwitchRig(t)
	row := triedPosts(new(atomic.Int32))
	rig.Handler = testserver.BesideRows(rig.Served, rig.Handler, row, row.Cases["note"].Entry)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rig.Handler.ServeHTTP(w, apitest.WithPerson(r, apitest.BrokerTestPerson))
	}))
	testcleanup.Add(t, server.Close)
	header := http.Header{}
	header.Set("Content-Type", "application/json")
	header.Set("Expect", "100-continue")
	for target, start := range map[string]string{
		"/api/v2/issues/" + rig.issue + "/made-up-notes": `{"text":"`,
		"/api/v2/made-up-posts":                          `{"kind":"note","issue":"` + rig.issue + `","text":"`,
	} {
		body := start + strings.Repeat("a", int(core.MaxJSONRequestBytesForTest)) + `"}`
		sent := apitest.SendPartOfBody(t, server.Listener.Addr().String(), http.MethodPost, target, header, len(body), nil)
		if told, answer := sent.Answer(); told.StatusCode != http.StatusContinue {
			t.Errorf("%s: answered %d %s, want 100", target, told.StatusCode, answer)
			continue
		}
		if refused, answer := sent.Finish([]byte(body)); refused.StatusCode != http.StatusRequestEntityTooLarge {
			t.Errorf("%s: answered %d %s, want 413", target, refused.StatusCode, answer)
		}
	}
}
