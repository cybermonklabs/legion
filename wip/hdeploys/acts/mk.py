import re,subprocess
S='acc2491f06ae3ed61eaf7c33bf73dbe4b011fa40'; P='packages/envoy/internal/dispatch'
row=subprocess.run(['git','-C','/legion/scratch/tmp/i10462/clone1','show',S+':'+P+'/api/issues/route_api_v2_priorities_{id}_acts+get.go'],capture_output=True,text=True,check=True).stdout
words=re.search(r'Description: (.*?),\n\t\tHandler:',row,re.S)[1]
open('priorityacts.go','w').write('''// Package priorityacts declares the acts of one of Dispatch's priorities: what was stated about it, by whom
// and when.
package priorityacts

import (
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Operations is the module's set.
var Operations = routing.NewSet("priority-acts", routing.Policy{})

var List = routing.Declare(Operations, routing.Operation[ListInput, ListAnswer]{
	Huma: huma.Operation{
		Method: http.MethodGet,
		Path:   "/priorities/{id}/acts",
		Description: '''+words+''',
	},
	Policy: routing.Policy{
		Resource: "acts",
		Kind:     routing.KindCollection,
		Versions: routing.OnlyV2,
		Caller:   routing.Caller{Kind: routing.CallerSignedIn},
		Sight:    routing.SightOpenOnly,
		Read:     routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
		IDs:      &routing.IDRoute{Reason: "a priority id, a slug of its own and no uuid at all"},
		Refusals: []apicode.Refusal{
			{Condition: apicode.LimitOutOfBounds, Code: apicode.InvalidLimit},
			{Condition: apicode.OffsetOutOfBounds, Code: apicode.InvalidOffset},
			{Condition: apicode.PriorityMissing, Code: apicode.PriorityNotFound},
		},
	},
})

type ListInput struct {
	routing.Chain
	ID     string `path:"id"`
	Limit  int    `query:"limit" minimum:"1" maximum:"200" default:"50"`
	Offset int    `query:"offset" minimum:"0" default:"0"`
	Sort   string `query:"sort" enum:"at,-at" default:"-at"`
}

type ListAnswer struct {
	Body dispatchwire.Page[displaymodel.PriorityAct]
}
''')
open('priority_act_operations.go','w').write('''package issues

import (
	"context"
	"slices"

	"github.com/sjawhar/envoy/dispatchops/priorityacts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/prioritystore"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

// PriorityActOperations binds the operation of a priority's acts to its handler, which runs on the server
// that server answers.
func PriorityActOperations(server func() *core.Server) []routing.Binding {
	handle := priorityActHandlers{server}
	return []routing.Binding{routing.Bind(priorityacts.List, handle.list, routing.Hooks{})}
}

type priorityActHandlers struct{ server func() *core.Server }

func (h priorityActHandlers) list(ctx context.Context, in *priorityacts.ListInput) (*priorityacts.ListAnswer, error) {
	s := &Server{Server: h.server()}
	_, held, err := prioritystore.Read(ctx, s.Deps.Store.Pool, in.ID)
	if err != nil {
		return nil, err
	}
	if !held {
		return nil, core.Errorf(apicode.PriorityNotFound, "no priority of the id %q", in.ID)
	}
	acts, err := priorityActsOf(ctx, s.Deps.Store.Pool, in.ID)
	if err != nil {
		return nil, err
	}
	if in.Sort == "at" {
		slices.Reverse(acts)
	}
	page := routing.PageOf(acts, routing.PageQuery{Limit: in.Limit, Offset: in.Offset})
	request, _ := routing.RequestOf(ctx)
	reader := s.ReadDisplayTrees(ctx, request.Headers.Get(texttrees.Header) == "1")
	shapePriorityActs(reader, page.Items)
	reader.Resolve()
	return &priorityacts.ListAnswer{Body: page}, nil
}
''')
open('priority_acts.go','w').write('''package app

import (
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
)

func priorityActs(core.Deps) Built {
	var server *core.Server
	return Built{
		Operations: issues.PriorityActOperations(func() *core.Server { return server }),
		Background: func(background *api.Background) { server = background.Server },
	}
}
''')
open('priority_acts_test.go','w').write('''//go:build testhooks

package app_test

import (
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/dispatchops/priorityacts"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestTheActsOfAPriorityAreCalledWithTheirOwnTypes reads what a create, a change and a delete of one priority
// state, on a composed server, with the input and the output that the operation declares.
func TestTheActsOfAPriorityAreCalledWithTheirOwnTypes(t *testing.T) {
	t.Parallel()
	client, address := calledAs(t, "alice", apptest.New(t, apptest.WithDatabase(storetest.Open(t))).Mux)
	write := func(method, path, body string, status int) {
		t.Helper()
		request, err := http.NewRequestWithContext(t.Context(), method, address+"/api/v2/priorities"+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Content-Type", "application/json")
		response, err := client.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		if response.StatusCode != status {
			t.Fatalf("%s /priorities%s answered %d, want %d", method, path, response.StatusCode, status)
		}
	}
	read := func(input priorityacts.ListInput) priorityacts.ListAnswer {
		t.Helper()
		answer, err := apptest.Call(t.Context(), priorityacts.List, client, address, input)
		if err != nil || answer.Status != http.StatusOK || len(answer.Output.Body.Items) != 1 {
			t.Fatalf("the acts of %+v answered %d %+v, %v, want 200 and one act", input, answer.Status, answer.Output, err)
		}
		return answer.Output
	}

	write(http.MethodPost, "", `{"id": "ship-it", "title": "Ship it"}`, http.StatusCreated)
	write(http.MethodPatch, "/ship-it", `{"title": "Ship it now"}`, http.StatusOK)
	newest := read(priorityacts.ListInput{ID: "ship-it", Limit: 1}).Body
	if act := newest.Items[0]; act.Field != "title" || act.Value != "Ship it now" || newest.Total < 2 {
		t.Errorf("the newest act is %+v of %d, want the new title, one of two or more", act, newest.Total)
	}
	last := read(priorityacts.ListInput{ID: "ship-it", Limit: 1, Offset: newest.Total - 1, Sort: "at"}).Body
	if last.Items[0].Value != "Ship it now" {
		t.Errorf("the last act from the oldest on is %+v, want the new title", last.Items[0])
	}

	write(http.MethodDelete, "/ship-it", "", http.StatusNoContent)
	if gone := read(priorityacts.ListInput{ID: "ship-it", Limit: 1}).Body.Items[0]; gone.Field != "state" || gone.Value != "gone" {
		t.Errorf("the newest act of the deleted priority is %+v, want its delete", gone)
	}
	_, err := apptest.Call(t.Context(), priorityacts.List, client, address, priorityacts.ListInput{ID: "none"})
	if problem := (*routing.Problem)(nil); !errors.As(err, &problem) || problem.Code() != "PRIORITY_NOT_FOUND" {
		t.Errorf("the acts of no priority answered %v, want PRIORITY_NOT_FOUND", err)
	}
}
''')
open('BUILD.bazel','w').write('''load("//bazel/go:defs.bzl", "go_library")

go_library(
    name = "priorityacts",
    srcs = ["priorityacts.go"],
    importpath = "github.com/sjawhar/envoy/dispatchops/priorityacts",
    visibility = ["//packages/envoy:__subpackages__"],
    deps = [
        "//packages/envoy/dispatchwire",
        "//packages/envoy/internal/dispatch/api/apicode",
        "//packages/envoy/internal/dispatch/displaymodel",
        "//packages/envoy/internal/dispatch/platform/routing",
        "@com_github_danielgtaylor_huma_v2//:huma",
    ],
)
''')
