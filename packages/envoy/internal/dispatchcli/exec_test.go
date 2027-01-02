package dispatchcli

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchclient"
	"github.com/sjawhar/envoy/dispatchwire/tools"
	"github.com/spf13/cobra"
)

type executorClient struct {
	events   []string
	requests []dispatchclient.Request
	checkErr error
	mode     dispatchclient.Mode
}

func (d *executorClient) Check(_ context.Context, route tools.Route, query, members []string) error {
	d.events = append(d.events, fmt.Sprintf("check:%s:%s:%s", route.Path, strings.Join(query, ","), strings.Join(members, ",")))
	return d.checkErr
}

func (d *executorClient) Mode(context.Context) (dispatchclient.Mode, error) {
	d.events = append(d.events, "mode")
	return d.mode, nil
}

func (d *executorClient) Send(_ context.Context, req dispatchclient.Request, answer any) (dispatchclient.Answer, error) {
	d.events = append(d.events, "send:"+req.Route.Path)
	d.requests = append(d.requests, req)
	if a, ok := answer.(*executorAnswer); ok {
		a.OK = true
	}
	return dispatchclient.Answer{Status: http.StatusOK}, nil
}

func (d *executorClient) Raw(context.Context, string, string, http.Header, []byte) (dispatchclient.Answer, error) {
	d.events = append(d.events, "raw")
	return dispatchclient.Answer{Status: http.StatusOK}, nil
}

type executorInput struct {
	Given   string `json:"given"`
	Omitted string `json:"omitted,omitempty"`
}

type executorAnswer struct {
	OK bool `json:"ok"`
}

func TestExecutorStepOrder(t *testing.T) {
	for _, caller := range []bool{false, true} {
		t.Run(fmt.Sprintf("caller-key=%t", caller), func(t *testing.T) {
			backend := &executorClient{mode: dispatchclient.Keyed}
			cmd := &cobra.Command{Use: "sample"}
			cmd.Flags().String("idempotency-key", "", "")
			if caller {
				if err := cmd.ParseFlags([]string{"--idempotency-key", "caller-key"}); err != nil {
					t.Fatal(err)
				}
			}
			decl := tools.Declaration{
				Steps: []tools.Step{
					{Name: "view", Route: tools.Route{Method: http.MethodGet, Path: "/view"}},
					{Name: "update", Route: tools.Route{Method: http.MethodPost, Path: "/update"}, Writes: true},
				},
				Guards: []tools.Guard{{Step: "update", Description: "Check fixture", ServerTwin: "checkFixture"}},
			}
			guards := map[string]Guard{"update": func(context.Context, Exec, StepInput) error {
				backend.events = append(backend.events, "guard")
				return nil
			}}
			x := &commandExec{cmd: cmd, declaration: decl, client: backend, index: backend, guards: guards}
			if _, err := x.Step(t.Context(), "view", StepInput{Query: url.Values{"key": {"one"}}}, nil); err != nil {
				t.Fatal(err)
			}
			var answer executorAnswer
			if _, err := x.Step(t.Context(), "update", StepInput{Body: executorInput{Given: "value"}}, &answer); err != nil {
				t.Fatal(err)
			}
			if !answer.OK {
				t.Error("Client received no typed answer destination")
			}
			want := []string{"check:/view:key:", "send:/view", "check:/update::given", "mode"}
			if !caller {
				want = append(want, "guard")
			}
			want = append(want, "send:/update")
			if !reflect.DeepEqual(backend.events, want) {
				t.Errorf("Step order = %v, want %v", backend.events, want)
			}
			if got := backend.requests[1]; got.Invocation != nil || got.Key == "" || caller && got.Key != "caller-key" {
				t.Errorf("Single write key = %q, invocation = %#v", got.Key, got.Invocation)
			}
			if len(x.records) != 2 || x.records[1].Name != "update" || x.records[1].Route.Path != "/update" || x.records[1].Body != reflect.TypeFor[executorInput]() || x.records[1].Answer != reflect.TypeFor[*executorAnswer]() {
				t.Errorf("Step record = %#v", x.records)
			}
		})
	}
}

func TestExecutorRefusesBeforeModeOrSend(t *testing.T) {
	backend := &executorClient{checkErr: errors.New("the schema misses this operation")}
	x := &commandExec{cmd: &cobra.Command{Use: "sample"}, client: backend, index: backend, declaration: tools.Declaration{
		Steps: []tools.Step{{Name: "write", Writes: true, Route: tools.Route{Method: http.MethodPatch, Path: "/write"}}},
	}}
	if _, err := x.Step(t.Context(), "undefined", StepInput{}, nil); err == nil || len(backend.events) != 0 {
		t.Fatalf("Undeclared step ran: %v, %v", err, backend.events)
	}
	if _, err := x.Step(t.Context(), "write", StepInput{}, nil); !errors.Is(err, backend.checkErr) || !reflect.DeepEqual(backend.events, []string{"check:/write::"}) {
		t.Fatalf("Skew refusal: %v, %v", err, backend.events)
	}
}

func TestExecutorCompoundWriteKeys(t *testing.T) {
	decl := tools.Declaration{Steps: []tools.Step{
		{Name: "one", Writes: true, Route: tools.Route{Method: http.MethodPost, Path: "/one"}},
		{Name: "two", Writes: true, Route: tools.Route{Method: http.MethodPost, Path: "/two"}},
	}}
	run := func(title string) []dispatchclient.Request {
		cmd := &cobra.Command{Use: "sample"}
		cmd.Flags().String("invocation-id", "", "")
		cmd.Flags().String("title", "", "")
		if err := cmd.ParseFlags([]string{"--invocation-id", "0183e845-86cc-7faa-83b9-e504d7fc995c", "--title", title}); err != nil {
			t.Fatal(err)
		}
		backend := &executorClient{mode: dispatchclient.Invocations}
		x := &commandExec{cmd: cmd, client: backend, index: backend, declaration: decl}
		for _, name := range []string{"one", "two"} {
			if _, err := x.Step(t.Context(), name, StepInput{}, nil); err != nil {
				t.Fatal(err)
			}
		}
		want := []string{"check:/one::", "mode", "send:/one", "check:/two::", "send:/two"}
		if !reflect.DeepEqual(backend.events, want) {
			t.Errorf("Compound events = %v, want %v", backend.events, want)
		}
		return backend.requests
	}
	first, repeat, changed := run("same"), run("same"), run("different")
	for i := range first {
		if first[i].Invocation == nil || repeat[i].Invocation == nil || changed[i].Invocation == nil {
			t.Fatal("Compound write has no invocation")
		}
		if first[i].Key == "" || first[i].Key != repeat[i].Key || first[i].Invocation.Digest == "" || *first[i].Invocation != *repeat[i].Invocation || first[i].Invocation.Digest == changed[i].Invocation.Digest {
			t.Errorf("Compound write did not bind the caller's input: %#v %#v %#v", first[i], repeat[i], changed[i])
		}
	}
	if *first[0].Invocation != *first[1].Invocation || first[0].Key == first[1].Key {
		t.Errorf("Compound writes did not share one invocation and distinct keys: %#v", first)
	}
}

func TestExecutorUnknownWriteExit(t *testing.T) {
	failure := &dispatchclient.Error{Outcome: dispatchclient.Unknown, Sent: true}
	problem, ok := commandFailure(failure, nil).(*clikit.CommandError)
	if !ok || problem.Exit != 75 || problem.Problem.Applied != clikit.AppliedUnknown {
		t.Fatalf("Unknown write outcome: %#v", problem)
	}
}
