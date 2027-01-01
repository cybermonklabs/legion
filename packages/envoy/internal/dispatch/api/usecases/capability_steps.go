package usecases

import (
	"encoding/json"
	"fmt"
	"maps"

	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/requestkit"
	apigoing "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/going"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/goingtools"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/toolspec"
)

func (s *Server) PlanCapabilitySteps(caller core.RuleCaller, request requestkit.CapabilityCheckRequest) ([]requestkit.PlannedStep, []requestkit.CapabilityGapAnswer, error) {
	if _, named := request.Targets["actor"]; named {
		return nil, nil, core.Errorf(apicode.InvalidBody, "actor is named in targets: the acting session is policy.actor, so name it there alone")
	}
	arguments := make(goingtools.Arguments, len(request.Targets)+len(request.Policy))
	for name, target := range request.Targets {
		arguments[name] = goingtools.ArgumentString(target)
	}
	var actor json.RawMessage
	for _, name := range slices.Sorted(maps.Keys(request.Policy)) {
		value, err := goingtools.CanonicalArgument(request.Policy[name])
		if err != nil {
			return nil, nil, fmt.Errorf("read policy.%s: %w", name, err)
		}
		if name == "actor" {
			actor = value
			continue
		}
		if _, named := request.Targets[name]; named {
			return nil, nil, core.Errorf(apicode.InvalidBody, "%s is named in both targets and policy: name each argument of the call once", name)
		}
		arguments[name] = value
	}
	var steps []requestkit.PlannedStep
	var gaps []requestkit.CapabilityGapAnswer
	if strings.Contains(request.Command, " ") {
		var held bool
		if steps, gaps, held = requestkit.CliBindingSteps(s.CapabilityRoutes, request.Command, arguments); !held {
			return nil, []requestkit.CapabilityGapAnswer{requestkit.NoDeclarationGap(request.Command, noDeclarationReason(request.Command))}, nil
		}
	} else {
		entry, held := s.GoingV2.Lookup(request.Command)
		if !held {
			return nil, []requestkit.CapabilityGapAnswer{requestkit.NoDeclarationGap(request.Command, noDeclarationReason(request.Command))}, nil
		}
		var err error
		if steps, gaps, err = goingSteps(s.CapabilityRoutes, entry, arguments, caller.Session); err != nil {
			return nil, nil, err
		}
	}
	judged := make([]requestkit.PlannedStep, 0, len(steps))
	for _, step := range steps {
		name := step.Route.Method + " " + step.Route.Pattern
		if _, declared := core.JudgedRoutes[name]; !declared {
			gaps = append(gaps, requestkit.NoDeclarationGap(name, "no judge of the capability route runs this route's rules yet, so no verdict here says whether its call would be refused"))
			continue
		}
		if actor != nil {
			body, err := withStepActor(step, actor)
			if err != nil {
				return nil, nil, err
			}
			step.Body = body
		}
		judged = append(judged, step)
	}
	return judged, gaps, nil
}

func noDeclarationReason(command string) string {
	for _, left := range apigoing.GoingToolsLeftOut {
		if left.Tool == command {
			return "the going catalogue leaves " + command + " out, so no declaration covers it: " + left.Reason
		}
	}
	if rows, writes := goingtools.WritesV2()[command]; writes && len(rows) == 0 {
		return command + " is bound to no /api/v2 route yet, and its /api/v1 route is no declaration, so no declaration covers it"
	}
	if slices.ContainsFunc(toolspec.DispatchTools, func(tool toolspec.DispatchTool) bool { return tool.Name == command }) {
		return command + " is a read, which the going catalogue maps to no write, so no declaration covers it"
	}
	return "no tool spec and no command binding of a mounted route is named " + strconv.Quote(command) + ", so no declaration covers it"
}

func goingSteps(routes []core.ApiRoute, entry core.GoingAction, arguments goingtools.Arguments, session string) ([]requestkit.PlannedStep, []requestkit.CapabilityGapAnswer, error) {
	declared := make(map[string]toolspec.ToolField, len(entry.Request))
	for _, field := range entry.Request {
		declared[field.Name] = field
	}
	var gaps []requestkit.CapabilityGapAnswer
	called := make(goingtools.Arguments, len(arguments))
	for _, name := range slices.Sorted(maps.Keys(arguments)) {
		field, takes := declared[name]
		if !takes || (entry.Action == apigoing.GoingCLIOnly.Action && name == apigoing.GoingCLIOnly.Argument) {
			gaps = append(gaps, requestkit.InputNotDeclaredGap(name))
			continue
		}
		if reason := core.CheckGoingValue(field, arguments[name]); reason != "" {
			return nil, nil, core.Errorf(apicode.InvalidBody, "argument %q %s", name, reason)
		}
		called[name] = arguments[name]
	}
	if reason := apigoing.CheckGoingOneOf(entry.Action, called); reason != "" {
		return nil, nil, core.Errorf(apicode.InvalidBody, "%s: %s", entry.Action, reason)
	}
	if reason := apigoing.CheckGoingEndedClose(entry.Action, called); reason != "" {
		return nil, nil, core.Errorf(apicode.InvalidBody, "%s: %s", entry.Action, reason)
	}
	var steps []requestkit.PlannedStep
	for _, call := range requestkit.CommandCallsOf(entry.Action, called) {
		step, uncovered := goingStep(routes, entry, call, session)
		if step != nil {
			steps = append(steps, *step)
		}
		for _, gap := range uncovered {
			if !slices.Contains(gaps, gap) {
				gaps = append(gaps, gap)
			}
		}
	}
	return steps, gaps, nil
}

// goingStep is the step of one call, nil where the call's arguments fill no route of its action.
func goingStep(routes []core.ApiRoute, entry core.GoingAction, call requestkit.CommandCall, session string) (*requestkit.PlannedStep, []requestkit.CapabilityGapAnswer) {
	var gaps []requestkit.CapabilityGapAnswer
	called := call.Arguments
	for _, name := range call.Ignored {
		gaps = append(gaps, requestkit.InputNotDeclaredGap(name))
	}
	if call.Elsewhere != "" {
		return nil, append(gaps, requestkit.RouteNotChosenGap(call.Elsewhere))
	}
	route, path, chosen := apigoing.ChooseGoingRoute(entry, called, session)
	if !chosen {
		return nil, append(gaps, requestkit.RouteNotChosenGap(apigoing.GoingNoRouteReason(entry)))
	}
	values := make(core.StepPath, len(route.Path))
	for placeholder, argument := range route.Path {
		if argument == goingtools.CallerSession {
			values[placeholder] = session
			continue
		}
		values[placeholder] = called.Text(argument)
	}
	mounted := requestkit.RouteMountedAt(routes, route.Method, route.Pattern)
	body := apigoing.GoingRequestBody(entry, route, called)
	for _, name := range slices.Sorted(maps.Keys(called)) {
		member := route.Members[name]
		if member.Unsent != "" || (member.Joins && !apigoing.GoingJoinStarted(body, member.To)) {
			inPath := false
			for _, argument := range route.Path {
				if argument == name {
					inPath = true
					break
				}
			}
			if !inPath {
				gaps = append(gaps, requestkit.InputNotDeclaredGap(name))
			}
		}
	}
	encoded := body.JSON()
	if members, read := stepBodyMembers(mounted, values, encoded); read {
		for _, member := range slices.Sorted(maps.Keys(body)) {
			if !core.DeclaresMember(members, member) {
				gaps = append(gaps, requestkit.InputNotDeclaredGap(member))
			}
		}
	}
	return &requestkit.PlannedStep{Route: mounted, Path: path, Values: values, Body: encoded, Call: call}, gaps
}

func stepBodyMembers(route *core.ApiRoute, path core.PathValues, data []byte) (map[string]struct{}, bool) {
	switch route.Body.Kind {
	case requestkit.BodyNone:
		return nil, true
	case core.BodyJSONForAPI, core.BodyUploadForAPI:
		return core.MembersDeclaredBy(reflect.TypeOf(route.Body.Type)), true
	}
	typ, err := MustV2Decoder(*route).armOf(path, data)
	if err != nil {
		return nil, false
	}
	return core.MembersDeclaredBy(typ), true
}

func withStepActor(step requestkit.PlannedStep, actor json.RawMessage) ([]byte, error) {
	members, read := stepBodyMembers(step.Route, step.Values, step.Body)
	if !read || !core.DeclaresMember(members, "actor") {
		return step.Body, nil
	}
	body := map[string]json.RawMessage{}
	if len(step.Body) > 0 {
		if err := json.Unmarshal(step.Body, &body); err != nil {
			return nil, fmt.Errorf("read the body of %s %s: %w", step.Route.Method, step.Route.Pattern, err)
		}
	}
	body["actor"] = actor
	return json.Marshal(body)
}
