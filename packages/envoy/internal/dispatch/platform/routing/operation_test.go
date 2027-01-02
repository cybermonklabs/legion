package routing

import (
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

type scratchInput struct{}

type scratchItemInput struct {
	ID string `path:"id"`
}

type scratchOutput struct {
	Body struct {
		ID string `json:"id"`
	}
}

func scratchOperation(method, path string, policy Policy) Operation[scratchInput, scratchOutput] {
	return Operation[scratchInput, scratchOutput]{
		Huma:   huma.Operation{Method: method, Path: path, Tags: []string{"scratch"}},
		Policy: policy,
	}
}

func scratchItem(method, path string, policy Policy) Operation[scratchItemInput, scratchOutput] {
	return Operation[scratchItemInput, scratchOutput]{
		Huma:   huma.Operation{Method: method, Path: path, Tags: []string{"scratch"}},
		Policy: policy,
	}
}

func TestTheSetSealsOnItsFirstRead(t *testing.T) {
	set := NewSet("scratch", Policy{})
	first := Declare(set, scratchItem(http.MethodGet, "/scratch/{id}", Policy{}))
	read := set.Operations()
	if len(read) != 1 || read[0].Ref != first.Ref() {
		t.Fatalf("the first read holds %v, want the one declared operation %v", read, first.Ref())
	}
	refusal := func() (refusal any) {
		defer func() { refusal = recover() }()
		Declare(set, scratchOperation(http.MethodPost, "/scratch", Policy{}))
		return nil
	}()
	if message := fmt.Sprint(refusal); refusal == nil || !strings.Contains(message, "POST /scratch") || !strings.Contains(message, "scratch") {
		t.Errorf("a declaration after the first read answered %v, want a panic naming POST /scratch and its module", refusal)
	}
	if again := set.Operations(); len(again) != 1 {
		t.Errorf("a read after the refused declaration holds %d operations, want 1", len(again))
	}
}

func TestAnOperationStatesNoFieldThatIsOverwritten(t *testing.T) {
	for field, state := range map[string]func(*huma.Operation){
		"MaxBodyBytes":                         func(op *huma.Operation) { op.MaxBodyBytes = 1 },
		"Responses":                            func(op *huma.Operation) { op.Responses = map[string]*huma.Response{"200": {}} },
		"OperationID":                          func(op *huma.Operation) { op.OperationID = "read" },
		"Hidden":                               func(op *huma.Operation) { op.Hidden = true },
		"RequestBody.Required":                 func(op *huma.Operation) { op.RequestBody = &huma.RequestBody{Required: true} },
		"a RequestBody, and nothing reads one": func(op *huma.Operation) { op.RequestBody = &huma.RequestBody{} },
	} {
		op := scratchOperation(http.MethodGet, "/scratch", Policy{})
		state(&op.Huma)
		if said := refusalOf(func() { Declare(NewSet("scratch", Policy{}), op) }); !strings.Contains(said, "states "+field) {
			t.Errorf("an operation that states %s is declared with %q, want a refusal that names the field", field, said)
		}
	}
}

func TestAnOperationThatPassesAnswersOnStatesNoneOfItsOwn(t *testing.T) {
	handOn := huma.Operation{Method: http.MethodPost, Path: "/scratch", Description: "Hand a scratch on."}
	answers := AnswerForm{PassedOn: map[string]string{"2XX": "The other server took it."}}
	for what, test := range map[string]struct {
		declare func(*Set)
		refused bool
	}{
		"a status alone": {func(set *Set) {
			Declare(set, Operation[struct{ Chain }, struct{ Status int }]{Huma: handOn, Answers: answers})
		}, false},
		"a Body": {func(set *Set) {
			Declare(set, Operation[struct{ Chain }, struct{ Body []string }]{Huma: handOn, Answers: answers})
		}, true},
		"a header": {func(set *Set) {
			Declare(set, Operation[struct{ Chain }, struct {
				Location string `header:"Location" doc:"Where the scratch is."`
			}]{Huma: handOn, Answers: answers})
		}, true},
	} {
		said := refusalOf(func() { test.declare(NewSet("scratch", Policy{})) })
		if strings.Contains(said, "has a Body or a header") != test.refused || (said != "") != test.refused {
			t.Errorf("an output with %s, whose statuses are another server's, is declared with %q, want a refusal: %t", what, said, test.refused)
		}
	}
}

func refusalOf(declare func()) (said string) {
	defer func() { said, _ = recover().(string) }()
	declare()
	return ""
}

func TestAHeaderOfAnOutputIsInTheDocument(t *testing.T) {
	type described struct {
		Location string `header:"Location" doc:"Where the scratch is."`
		ETag     string `header:"ETag"`
		Length   string `header:"Content-Length" hidden:"true"`
	}
	type silent struct {
		Location string `header:"Location"`
	}
	type untagged struct {
		Status   int
		Location string
		Body     struct{}
	}
	stated := Operation[scratchInput, described]{Huma: huma.Operation{Method: http.MethodPost, Path: "/scratch"}}
	if got, want := stated.Facts().Answers.Headers, map[string]string{"Location": "Where the scratch is."}; !reflect.DeepEqual(got, want) {
		t.Errorf("the answers state the headers %v, want %v", got, want)
	}
	unstated := Operation[scratchInput, silent]{Huma: huma.Operation{Method: http.MethodPost, Path: "/scratch"}}
	if said := refusalOf(func() { unstated.Facts() }); !strings.Contains(said, "the header Location") {
		t.Errorf("an output with a header that nothing describes is declared with %q, want a refusal that names it", said)
	}
	byItsName := Operation[scratchInput, untagged]{Huma: huma.Operation{Method: http.MethodPost, Path: "/scratch"}}
	if said := refusalOf(func() { byItsName.Facts() }); !strings.Contains(said, "the header Location") {
		t.Errorf("an output whose field Huma sends under its own name is declared with %q, want a refusal that names it", said)
	}
	unstated.Answers.Headers = map[string]string{"Location": "Where it is."}
	if said := refusalOf(func() { unstated.Facts() }); said != "" {
		t.Errorf("a header that the operation's Answers describe is refused: %s", said)
	}
}

func TestAModuleDefaultFillsOnlyWhatAnOperationLeavesOut(t *testing.T) {
	defaults := Policy{Caller: Caller{Kind: CallerPerson}, Scope: WriteScope("project"), Freshness: 2}
	set := NewSet("scratch", defaults)
	declared := Declare(set, scratchOperation(http.MethodPost, "/scratch", Policy{Scope: WriteScope("issue")}))
	policy := set.Operations()[0].Policy
	if policy.Caller.Kind != CallerPerson || policy.Freshness != 2 {
		t.Errorf("the stored policy is %+v, want the module's caller and freshness where the operation sets none", policy)
	}
	if policy.Scope != WriteScope("issue") {
		t.Errorf("the stored scope is %q, want the operation's own issue over the module's project", policy.Scope)
	}
	if declared.Policy.Scope != WriteScope("issue") || declared.Policy.Caller.Kind != CallerPerson {
		t.Errorf("Declare returned %+v, want the stored policy", declared.Policy)
	}
}

// The composition refuses a module default that only an operation's own declaration may state, so
// it reads the defaults apart from the policy they filled.
func TestAnOperationCarriesItsModulesDefaultsApartFromItsPolicy(t *testing.T) {
	defaults := Policy{Caller: Caller{Kind: CallerPerson}, Scope: WriteScope("project")}
	set := NewSet("scratch", defaults)
	declared := Declare(set, scratchOperation(http.MethodPost, "/scratch", Policy{Scope: WriteScope("issue")}))
	binding := Bind(Declare(set, boundOperation("/bound")), nil, Hooks{})
	for name, facts := range map[string]OperationFacts{"the set": set.Operations()[0], "the operation": declared.Facts(), "its binding": binding.Facts()} {
		if !reflect.DeepEqual(facts.Defaults, defaults) {
			t.Errorf("%s gives the defaults %+v, want the module's own, %+v", name, facts.Defaults, defaults)
		}
	}
	undeclared := scratchOperation(http.MethodPost, "/scratch", Policy{Scope: WriteScope("issue")})
	if got := undeclared.Facts().Defaults; !reflect.DeepEqual(got, Policy{}) {
		t.Errorf("an operation no set holds gives the defaults %+v, want none", got)
	}
}

// TestDeclareAddsTheRefusalOfAnUndeclaredQueryKey: /api/v1 leaves such a key alone, and a module that reads
// the request itself decides about it.
func TestDeclareAddsTheRefusalOfAnUndeclaredQueryKey(t *testing.T) {
	own := apicode.Refusal{Condition: apicode.LimitOutOfBounds, Code: apicode.InvalidLimit}
	undeclared := apicode.Refusal{Condition: apicode.QueryKeyUndeclared, Code: apicode.QueryKeyUnknown}
	for name, test := range map[string]struct {
		policy Policy
		want   []apicode.Refusal
	}{
		"/api/v2 alone":                {Policy{Versions: OnlyV2}, []apicode.Refusal{undeclared, own}},
		"/api/internal alone":          {Policy{Versions: OnlyInternal}, []apicode.Refusal{undeclared, own}},
		"both versions":                {Policy{}, []apicode.Refusal{own}},
		"a request the module reads":   {Policy{Versions: OnlyV2, Undecoded: true}, []apicode.Refusal{own}},
		"a test hook of /api/v2 alone": {Policy{Versions: OnlyV2, TestHook: true}, []apicode.Refusal{own}},
	} {
		test.policy.Refusals = []apicode.Refusal{own}
		declared := Declare(NewSet("scratch", Policy{}), scratchOperation(http.MethodGet, "/scratch", test.policy))
		if got := declared.Policy.Refusals; !reflect.DeepEqual(got, test.want) {
			t.Errorf("%s: the declared operation states the refusals %v, want %v", name, got, test.want)
		}
	}
}

func TestTheOperationIDIsTodaysRule(t *testing.T) {
	set := NewSet("scratch", Policy{})
	both := Declare(set, scratchItem(http.MethodGet, "/scratch/{id}/as-of", Policy{}))
	onlyV2 := Declare(set, scratchItem(http.MethodPut, "/scratch/{id}", Policy{Versions: OnlyV2}))
	onlyInternal := Declare(set, scratchItem(http.MethodPut, "/scratch/{id}", Policy{Versions: OnlyInternal}))
	cases := []struct {
		name    string
		facts   OperationFacts
		version int
		path    string
		id      string
	}{
		{"an operation of both versions at /api/v1", both.Facts(), 1, "/api/v1/scratch/{id}/as-of", "getApiV1ScratchByIdAsOf"},
		{"an operation of both versions at /api/v2", both.Facts(), 2, "/api/v2/scratch/{id}/as-of", "getApiV2ScratchByIdAsOf"},
		{"an operation of /api/v2 alone", onlyV2.Facts(), 2, "/api/v2/scratch/{id}", "putApiV2ScratchById"},
		{"an operation under /api/internal", onlyInternal.Facts(), 2, "/api/internal/scratch/{id}", "putApiInternalScratchById"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			registered, served := c.facts.Registration(c.version)
			if !served || registered.Path != c.path || registered.OperationID != c.id {
				t.Errorf("Registration(%d) = %s %q (served %t), want %s %q", c.version, registered.Path, registered.OperationID, served, c.path, c.id)
			}
		})
	}
	if _, served := onlyV2.Facts().Registration(1); served {
		t.Error("an operation of /api/v2 alone registers at /api/v1")
	}
	if _, served := onlyInternal.Facts().Registration(1); served {
		t.Error("an operation under /api/internal registers at /api/v1")
	}
	first, _ := both.Facts().Registration(1)
	first.Tags[0] = "written"
	if second, _ := both.Facts().Registration(2); second.Tags[0] != "scratch" {
		t.Errorf("a write into one registration's tags reached another: %v", second.Tags)
	}
}
