package dispatchcli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchclient"
	"github.com/sjawhar/envoy/dispatchwire/tools"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

type stepRecord struct {
	Name   string
	Route  tools.Route
	Body   reflect.Type
	Answer reflect.Type
}

type commandExec struct {
	*runtimeFrame
	cmd         *cobra.Command
	args        []string
	declaration tools.Declaration
	own         []string
	guards      map[string]Guard
	sessionless bool
	dryRunReads bool
	oneWrite    bool

	client dispatchclient.Client
	index  dispatchclient.Index
	mode   dispatchclient.Mode

	invocation    *dispatchclient.Invocation
	key           string
	calls         map[string]int
	fileInput     map[string][][]byte
	records       []stepRecord
	writes        []clikit.Step
	notices       []string
	stdout        io.Writer
	writtenLine   string
	writtenErr    error
	identity      func() (Identity, error)
	subscriptions func() ([]string, bool)
}

func (x *commandExec) Command() *cobra.Command { return x.cmd }

func (x *commandExec) Step(ctx context.Context, name string, in StepInput, answer any) (dispatchclient.Answer, error) {
	i := slices.IndexFunc(x.declaration.Steps, func(step tools.Step) bool { return step.Name == name })
	if i < 0 || len(x.own) != 0 && !slices.Contains(x.own, name) {
		return dispatchclient.Answer{}, clikit.Failure(clikit.Problem{Code: "UNDECLARED_STEP", Detail: fmt.Sprintf("%s does not declare a step named %q.", x.cmd.CommandPath(), name)})
	}
	step := x.declaration.Steps[i]
	if x.DryRun() && (step.Writes || !x.dryRunReads) {
		return dispatchclient.Answer{}, clikit.Usage("--dry-run cannot send a Dispatch operation.")
	}
	if step.Writes && x.oneWrite && len(x.writes) != 0 {
		return dispatchclient.Answer{}, clikit.Failure(clikit.Problem{Code: "SECOND_WRITE", Detail: fmt.Sprintf("%s sends one write a call, and it tried a second write, %q, which was not sent.", x.cmd.CommandPath(), name)})
	}
	if err := x.resolveClient(ctx); err != nil {
		return dispatchclient.Answer{}, err
	}
	if x.index != nil && step.Route.Document != tools.Unlisted {
		members, err := requestMembers(in.Body)
		if err != nil {
			return dispatchclient.Answer{}, err
		}
		var query []string
		for key, values := range in.Query {
			if len(values) > 0 {
				query = append(query, key)
			}
		}
		slices.Sort(query)
		if err := x.index.Check(ctx, step.Route, query, members); err != nil {
			return dispatchclient.Answer{}, err
		}
	}
	request := dispatchclient.Request{Route: step.Route, Path: in.Path, Query: in.Query, Body: in.Body, Keyless: step.Keyless}
	if step.Writes && !step.Keyless {
		if err := x.prepareWrite(ctx, step, &request); err != nil {
			return dispatchclient.Answer{}, err
		}
		ownKey := flagValue(x.cmd, "idempotency-key") != "" || flagValue(x.cmd, "invocation-id") != ""
		guarded := false
		for _, guard := range x.declaration.Guards {
			if guard.Step != name {
				continue
			}
			guarded = true
			if ownKey && guard.ServerTwin == "" && guard.Notice != "" && !slices.Contains(x.notices, guard.Notice) {
				x.notices = append(x.notices, guard.Notice)
			}
		}
		if guarded && !ownKey && x.guards[name] != nil {
			if err := x.guards[name](ctx, x, in); err != nil {
				return dispatchclient.Answer{}, err
			}
		}
	}
	x.records = append(x.records, stepRecord{Name: name, Route: step.Route, Body: reflect.TypeOf(in.Body), Answer: reflect.TypeOf(answer)})
	result, err := x.client.Send(ctx, request, answer)
	if step.Writes {
		outcome := clikit.AppliedYes
		if err != nil {
			outcome = clikit.AppliedNo
			var remote *dispatchclient.Error
			if errors.As(err, &remote) && remote.Outcome != "" {
				outcome = clikit.Applied(remote.Outcome)
			}
		}
		x.writes = append(x.writes, clikit.Step{Step: name, Applied: outcome, Key: request.Key})
	}
	return result, err
}

func requestMembers(body any) ([]string, error) {
	switch form := body.(type) {
	case nil:
		return nil, nil
	case Multipart:
		return form.Members(), nil
	case *Multipart:
		if form == nil {
			return nil, nil
		}
		return form.Members(), nil
	}
	data, err := json.Marshal(body)
	if err != nil {
		return nil, clikit.Failure(clikit.Problem{Code: "INVALID_REQUEST_BODY", Detail: err.Error()})
	}
	if len(data) == 0 || data[0] != '{' {
		return nil, nil
	}
	var members map[string]json.RawMessage
	if err := json.Unmarshal(data, &members); err != nil {
		return nil, clikit.Failure(clikit.Problem{Code: "INVALID_REQUEST_BODY", Detail: err.Error()})
	}
	return slices.Sorted(maps.Keys(members)), nil
}

func flagValue(cmd *cobra.Command, name string) string {
	if f := cmd.Flag(name); f != nil {
		return f.Value.String()
	}
	return ""
}

func (x *commandExec) prepareWrite(ctx context.Context, step tools.Step, request *dispatchclient.Request) error {
	compound := x.compoundWrite()
	if compound && x.mode == "" {
		mode, err := x.client.Mode(ctx)
		if err != nil {
			return err
		}
		x.mode = mode
	}
	if x.key == "" {
		id, key := flagValue(x.cmd, "invocation-id"), flagValue(x.cmd, "idempotency-key")
		if id != "" && key != "" {
			return clikit.Usage("Give only one of --idempotency-key and --invocation-id.")
		}
		if id != "" && !compound {
			return clikit.Usage("Use --invocation-id for a command that makes several writes.")
		}
		if id != "" && x.mode != dispatchclient.Invocations {
			return clikit.Usage("This server does not support --invocation-id.")
		}
		if key != "" && compound && x.mode == dispatchclient.Invocations {
			return clikit.Usage("Use --invocation-id for a command that makes several writes.")
		}
		x.key = key
		if compound && x.mode == dispatchclient.Invocations {
			x.key = id
		}
		if x.key == "" {
			generated, err := uuid.NewRandom()
			if err != nil {
				return clikit.Failure(clikit.Problem{Code: "FAILED", Detail: "Could not create a key for the write."})
			}
			x.key = generated.String()
		}
		if compound && x.mode == dispatchclient.Invocations {
			digest, err := x.inputDigest()
			if err != nil {
				return err
			}
			x.invocation = &dispatchclient.Invocation{ID: x.key, Digest: digest}
		}
	}
	if x.calls == nil {
		x.calls = make(map[string]int)
	}
	x.calls[step.Name]++
	request.Key = x.key
	if compound {
		request.Key = dispatchclient.StepKey(x.key, step.Name)
		request.Invocation = x.invocation
	}
	if call := x.calls[step.Name]; call > 1 {
		request.Key = dispatchclient.StepKey(x.key, step.Name+"#"+strconv.Itoa(call))
	}
	return nil
}

func (x *commandExec) compoundWrite() bool {
	if x.oneWrite {
		return false
	}
	count := 0
	for _, step := range x.declaration.Steps {
		if step.Writes && (len(x.own) == 0 || slices.Contains(x.own, step.Name)) {
			count++
		}
	}
	return count > 1
}

func (x *commandExec) inputDigest() (string, error) {
	setFlags := map[string]string{}
	x.cmd.Flags().VisitAll(func(flag *pflag.Flag) {
		switch flag.Name {
		case "idempotency-key", "invocation-id", "json", "fields", "help":
			return
		}
		if _, read := x.fileInput[flag.Name]; !read {
			setFlags[flag.Name] = flag.Value.String()
		}
	})
	input := struct {
		Operands []string            `json:"operands"`
		Flags    map[string]string   `json:"flags"`
		Files    map[string][][]byte `json:"files"`
	}{Operands: x.args, Flags: setFlags, Files: x.fileInput}
	return dispatchclient.Digest(strings.TrimSpace(x.cmd.CommandPath()), input)
}

func (x *commandExec) Raw(ctx context.Context, method, path string, header http.Header, body []byte) (dispatchclient.Answer, error) {
	if x.DryRun() {
		return dispatchclient.Answer{}, clikit.Usage("--dry-run cannot send a Dispatch request.")
	}
	if err := x.resolveClient(ctx); err != nil {
		return dispatchclient.Answer{}, err
	}
	return x.client.Raw(ctx, method, path, header, body)
}

func commandFailure(err error, writes []clikit.Step) error {
	var failed *dispatchclient.Error
	if !errors.As(err, &failed) {
		return err
	}
	p := failed.Problem
	result := clikit.Problem{Type: p.Type, Title: p.Title, Status: p.Status, Detail: p.Detail, Code: p.Code, Applied: clikit.Applied(p.Applied), Hint: p.Hint, Problems: p.Problems, Members: failed.Members()}
	if result.Detail == "" {
		result.Detail = p.Error
	}
	if failed.Outcome != "" {
		result.Applied = clikit.Applied(failed.Outcome)
	}
	if len(writes) > 1 {
		result.Steps = writes
	} else {
		for _, step := range p.Steps {
			result.Steps = append(result.Steps, clikit.Step{Step: step.Step, Key: step.Key, Applied: clikit.Applied(step.Applied)})
		}
	}
	if len(writes) > 0 {
		result.IdempotencyKey = writes[len(writes)-1].Key
	}
	if failed.Outcome == dispatchclient.Unknown && failed.Sent {
		return clikit.UnknownOutcome(75, result)
	}
	return clikit.Failure(result)
}
