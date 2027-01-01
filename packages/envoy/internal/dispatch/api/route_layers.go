package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/usecases/asking"
)

type layerJudge func(s *server, ctx context.Context, q core.Queryer, caller core.RuleCaller, step *core.RuleStep, body []byte) (layerJudgement, error)

// layerJudgement is what one layer answers a call before it is made. undecided says that only the
// call itself finds the answer, or that a row the call names is missing or unreadable to its caller.
type layerJudgement struct {
	refusal   error
	undecided bool
	marked    context.Context
}

type routeCall struct {
	route  *core.ApiRoute
	path   string
	values core.StepPath
	body   []byte
}

func routeMountedAt(routes []core.ApiRoute, method, pattern string) *core.ApiRoute {
	for index := range routes {
		if routes[index].Method == method && routes[index].Pattern == pattern {
			return &routes[index]
		}
	}
	panic("api: no mounted route " + method + " " + pattern)
}

// layersAdmit says whether every layer in front of the handler of call lets caller through. It
// writes nothing and does not run the handler.
func (s *server) layersAdmit(ctx context.Context, q core.Queryer, r *http.Request, caller core.RuleCaller, call routeCall, layers []routeLayer) (bool, error) {
	step := &core.RuleStep{Route: call.route, Path: call.values, SentPath: call.path}
	for _, layer := range slices.Backward(layers) {
		if !layer.applies(*call.route) {
			continue
		}
		judged, err := layer.judge(s, ctx, q, caller, step, call.body)
		switch {
		case err != nil:
			return false, err
		case judged.refusal != nil:
			if s.handlerRefusalOf(r, judged.refusal).status >= http.StatusInternalServerError {
				return false, judged.refusal
			}
			return false, nil
		case judged.undecided:
			return false, nil
		case judged.marked != nil:
			ctx = judged.marked
		}
	}
	return true, nil
}

func routeUsesControllerRule(route core.ApiRoute) bool {
	return routeWrites(route) && callerRuleAlternative(route.Caller) == core.ControllerRuleForAPI
}

func (*server) judgesNothing(context.Context, core.Queryer, core.RuleCaller, *core.RuleStep, []byte) (layerJudgement, error) {
	return layerJudgement{}, nil
}

func (s *server) judgeBodyDrain(_ context.Context, _ core.Queryer, _ core.RuleCaller, step *core.RuleStep, body []byte) (layerJudgement, error) {
	if limit, tooLarge := s.bodyBoundOf(step.Route); int64(len(body)) > limit {
		return layerJudgement{refusal: tooLarge}, nil
	}
	return layerJudgement{}, nil
}

func (s *server) judgeLimitedToken(_ context.Context, _ core.Queryer, caller core.RuleCaller, step *core.RuleStep, _ []byte) (layerJudgement, error) {
	return layerJudgement{refusal: core.LimitedCallerRefusal(limitedGateActor(caller), core.LimitedTokenFactsOf(step.Route), s.LimitedTokenMessages(),
		step.Route.Method, step.Path)}, nil
}

func (*server) judgeCallerScopes(_ context.Context, _ core.Queryer, caller core.RuleCaller, step *core.RuleStep, _ []byte) (layerJudgement, error) {
	if step.Route.Sight == core.SightProjectSettingsForAPI {
		if err := core.FullMemberRefusal(projectSettingsRefusal, caller.Viewer); err != nil {
			return layerJudgement{refusal: err}, nil
		}
	}
	return layerJudgement{refusal: callerScopesRefusal(caller.Actor, core.CallerKindFactsOf(step.Route.Caller.Kind))}, nil
}

func (s *server) judgeCallerRule(_ context.Context, _ core.Queryer, caller core.RuleCaller, step *core.RuleStep, _ []byte) (layerJudgement, error) {
	rule := step.Route.Caller
	var refusal error
	switch rule.Kind {
	case core.CallerSignedInForAPI, core.CallerPersonForAPI, core.CallerFollowerForAPI:
		return layerJudgement{}, nil
	case core.CallerBearerForAPI:
		refusal = core.BearerRefusal(rule)
	case core.CallerIssueCreatorForAPI:
		refusal = core.IssueCreateScopeRefusal(core.IssueCreateNeitherScopeText)
	default:
		return layerJudgement{}, fmt.Errorf("no layer judges the caller rule %s, which %s %s states", callerKindName(rule.Kind), step.Route.Method, step.Route.Pattern)
	}
	if !core.CallerKindFactsOf(rule.Kind).Refuses(s.Server, nil, caller.Actor, caller.Human) {
		return layerJudgement{}, nil
	}
	return layerJudgement{refusal: refusal}, nil
}

func (*server) judgeCallerRuleLate(ctx context.Context, q core.Queryer, caller core.RuleCaller, step *core.RuleStep, _ []byte) (layerJudgement, error) {
	rule := step.Route.Caller
	if rule.Kind != core.CallerFollowerForAPI || core.ActsForAnySession(caller.Actor, caller.Human) {
		return layerJudgement{}, nil
	}
	named, _ := step.Decoded.Body.(core.ActorInput)
	if rule.WritesAnotherSession(caller.Actor, step.Path, func() (model.Actor, error) { return core.SessionActorOf(ctx, q, caller.Actor, named.Actor) }) {
		return layerJudgement{refusal: core.Errorf(core.CallerRuleRefusalCode(rule), "%s", core.CallerKindFactsOf(rule.Kind).Message)}, nil
	}
	return layerJudgement{}, nil
}

func (s *server) judgeIDPrefixes(ctx context.Context, q core.Queryer, caller core.RuleCaller, step *core.RuleStep, _ []byte) (layerJudgement, error) {
	readable, err := s.resolveStepPrefixes(ctx, q, caller, step)
	if err != nil {
		return layerJudgement{refusal: err}, nil
	}
	return layerJudgement{undecided: !readable}, nil
}

func (s *server) judgeSignIn(_ context.Context, _ core.Queryer, caller core.RuleCaller, step *core.RuleStep, _ []byte) (layerJudgement, error) {
	if err := core.DeploysScopeRefusal(caller.Credential, step.Route.DeploysScope || step.Route.CallerIntrospection, s.DeploysRefusal); err != nil {
		return layerJudgement{refusal: err}, nil
	}
	if step.Route.CallerIntrospection {
		return layerJudgement{}, nil
	}
	return layerJudgement{refusal: core.SignInRefusal(caller.Actor, caller.Broker)}, nil
}

func (s *server) judgeSight(ctx context.Context, q core.Queryer, caller core.RuleCaller, step *core.RuleStep, _ []byte) (layerJudgement, error) {
	route := *step.Route
	if !apiaccess.SightHoldsNoRow(route.Sight) {
		ctx = core.WithHeldViewer(ctx, caller.Viewer)
	}
	if !apiaccess.HoldsEveryCaller(route) && caller.Project.Tied() {
		apiaccess.HoldListedProject(ctx, caller.Actor.Credential, caller.Viewer, caller.Project.Key())
		return layerJudgement{marked: ctx}, nil
	}
	if route.IDs != nil && route.IDs.Kind == "comment" {
		if err := s.OwnerlessRefusal(ctx, q, step.Path.PathValue("id")); err != nil {
			return layerJudgement{refusal: err}, nil
		}
	}
	if err := sightClassRefusal(route, caller.Viewer); err != nil {
		return layerJudgement{refusal: err}, nil
	}
	if !sightReadsPathRow(route.Sight) || (&apiaccess.Server{Server: s.Server}).HeldByTheHiddenTargetCheck(route) || apiaccess.BrowserRefusedLater(route, caller.Human) {
		return layerJudgement{marked: ctx}, nil
	}
	if (&apiaccess.Server{Server: s.Server}).SightPassesUnread(route, step.Path.PathValue("key"), caller.Actor, caller.Human, caller.Viewer, true) {
		return layerJudgement{marked: ctx}, nil
	}
	refusal, err := apiaccess.SightRowRefusal(ctx, q, route, step.Path, caller.Actor, caller.Viewer)
	return layerJudgement{marked: ctx, undecided: refusal != nil}, err
}

func (s *server) judgeProjectScope(ctx context.Context, q core.Queryer, caller core.RuleCaller, step *core.RuleStep, _ []byte) (layerJudgement, error) {
	return layerJudgement{refusal: s.projectScopeRefusal(ctx, q, caller.Project, caller.Credential, caller.ReadsProjects, step.Route, step.Path)}, nil
}

func (s *server) judgeControllerRule(ctx context.Context, q core.Queryer, caller core.RuleCaller, step *core.RuleStep, _ []byte) (layerJudgement, error) {
	_, err := s.controllerScopeRefusal(ctx, q, caller.Actor, step.Route, step.Path)
	return layerJudgement{refusal: err}, nil
}

func (s *server) judgeDelegatedWrite(ctx context.Context, q core.Queryer, caller core.RuleCaller, step *core.RuleStep, body []byte) (layerJudgement, error) {
	route := step.Route
	if !route.Decoded() || !caller.Delegated() || route.Delegation == "" {
		return layerJudgement{}, nil
	}
	switch route.Body.Kind {
	case core.BodyJSONForAPI, core.BodyStateUnionForAPI, core.BodyKindUnionForAPI:
	default:
		return layerJudgement{}, nil
	}
	decoded, delivery, decodeErr, err := s.delegatedWriteRefusal(ctx, q, caller.Project.Key(), caller.Actor.ID, route, step.Path, body)
	switch {
	case decodeErr != nil:
		return layerJudgement{refusal: decodeErr}, nil
	case err != nil:
		step.Decoded = decoded
		return layerJudgement{refusal: err}, nil
	case delivery != nil:
		return layerJudgement{undecided: true}, nil
	}
	step.Decoded = decoded
	return layerJudgement{}, nil
}

func (*server) judgeV2Body(_ context.Context, _ core.Queryer, _ core.RuleCaller, step *core.RuleStep, body []byte) (layerJudgement, error) {
	if step.Decoded != nil {
		return layerJudgement{}, nil
	}
	step.Decoded = &core.V2Request{}
	switch step.Route.Body.Kind {
	case core.BodyJSONForAPI, core.BodyStateUnionForAPI, core.BodyKindUnionForAPI:
		decoded, err := mustV2Decoder(*step.Route).decodeBody(step.Path, body)
		if err != nil {
			return layerJudgement{refusal: err}, nil
		}
		step.Decoded = decoded
	}
	return layerJudgement{}, nil
}

func (s *server) judgeOwnerlessComment(ctx context.Context, q core.Queryer, _ core.RuleCaller, step *core.RuleStep, _ []byte) (layerJudgement, error) {
	if !writesAComment(*step.Route) {
		return layerJudgement{}, nil
	}
	return layerJudgement{refusal: s.OwnerlessRefusal(ctx, q, step.Path.PathValue("id"))}, nil
}

func (*server) judgeCredentialCreationStates(_ context.Context, _ core.Queryer, caller core.RuleCaller, step *core.RuleStep, _ []byte) (layerJudgement, error) {
	return layerJudgement{refusal: credentialCreationStateRefusal(caller.Credential, step.Route, step.Decoded)}, nil
}

func (*server) judgeApproveOnlyStates(_ context.Context, _ core.Queryer, caller core.RuleCaller, step *core.RuleStep, _ []byte) (layerJudgement, error) {
	return layerJudgement{refusal: approveOnlyStateRefusal(caller.Credential, step.Route, step.Decoded)}, nil
}

func (s *server) judgeV2Authorities(ctx context.Context, q core.Queryer, caller core.RuleCaller, step *core.RuleStep, _ []byte) (layerJudgement, error) {
	if len(step.Route.Authorities) == 0 && !core.AddressesSessions(step.Route.Body) {
		return layerJudgement{}, nil
	}
	target := step.SentPath
	if target == "" {
		target = step.Route.Pattern
	}
	request, err := http.NewRequestWithContext(ctx, step.Route.Method, target, nil)
	if err != nil {
		return layerJudgement{}, err
	}
	for _, name := range core.PatternWildcards(step.Route.Pattern) {
		request.SetPathValue(name, step.Path.PathValue(name))
	}
	_, err = s.authorityRefusal(ctx, q, caller.Actor, caller.Session, step.Route, request, step.Decoded)
	return layerJudgement{refusal: err}, nil
}

func (s *server) judgeClosedOwner(ctx context.Context, q core.Queryer, caller core.RuleCaller, step *core.RuleStep, _ []byte) (layerJudgement, error) {
	readable, err := s.closedOwnerRefusal(ctx, q, caller.ReadsProjects, step.Route, step.Path)
	if err != nil {
		return layerJudgement{refusal: err}, nil
	}
	return layerJudgement{undecided: !readable}, nil
}

// judgeApproveOnlyAskAnswer judges a call with no Idempotency-Key as one with it: the handler then
// refuses what the gate leaves to it.
func (s *server) judgeApproveOnlyAskAnswer(ctx context.Context, q core.Queryer, caller core.RuleCaller, step *core.RuleStep, _ []byte) (layerJudgement, error) {
	if !step.Route.ApproveApprovalAsks || caller.Credential == nil || !caller.Credential.ApproveOnly {
		return layerJudgement{}, nil
	}
	found, sees, err := core.ReadCallerRow(ctx, q, core.ProjectPathAskForAPI, step.Path, caller.Viewer)
	if err != nil || !found || !sees {
		return layerJudgement{undecided: true}, err
	}
	kind, err := askKind(ctx, q, step.Path.PathValue("id"))
	if err != nil {
		return layerJudgement{}, err
	}
	return layerJudgement{refusal: asking.RefuseApproveOnly(kind)}, nil
}

func (*server) judgeV2Upload(_ context.Context, _ core.Queryer, _ core.RuleCaller, step *core.RuleStep, body []byte) (layerJudgement, error) {
	if step.Route.Body.Kind != core.BodyUploadForAPI {
		return layerJudgement{}, nil
	}
	decoded, err := mustV2Decoder(*step.Route).decodeBody(step.Path, body)
	if err != nil {
		return layerJudgement{refusal: err}, nil
	}
	step.Decoded = decoded
	return layerJudgement{}, nil
}

func (s *server) judgeStepTargets(ctx context.Context, q core.Queryer, caller core.RuleCaller, step *core.RuleStep, _ []byte) (layerJudgement, error) {
	readable, err := s.stepTargetsReadable(ctx, q, caller, step)
	return layerJudgement{undecided: !readable}, err
}

func (s *server) stepTargetsReadable(ctx context.Context, q core.Queryer, caller core.RuleCaller, step *core.RuleStep) (bool, error) {
	segments := strings.Split(step.Route.Pattern, "/")
	for index := 1; index < len(segments); index++ {
		of := pathObjectOf(segments[index-1], segments[index])
		if of == core.ProjectPathNoneForAPI || of == core.ProjectPathSessionForAPI && step.Route.ProjectOf != core.ProjectPathSessionForAPI {
			continue
		}
		found, sees, err := core.ReadCallerRow(ctx, q, of, step.Path, caller.Viewer)
		if err != nil || !found || !sees {
			return false, err
		}
		held, err := s.stepTargetHeld(ctx, q, of, step.Path.PathValue(strings.Trim(segments[index], "{}")))
		if err != nil || !held {
			return false, err
		}
	}
	return bodyProjectReadable(ctx, q, caller, step)
}

func bodyProjectReadable(ctx context.Context, q core.Queryer, caller core.RuleCaller, step *core.RuleStep) (bool, error) {
	if step.Route.Scope != core.ScopeProjectInBodyForAPI || step.Decoded == nil {
		return true, nil
	}
	var body struct {
		Project string `json:"project"`
	}
	if json.Unmarshal(step.Decoded.Raw, &body) != nil {
		return true, nil
	}
	project := strings.TrimSpace(body.Project)
	if project == "" {
		return true, nil
	}
	found, sees, err := core.ReadCallerRow(ctx, q, core.ProjectPathProjectForAPI, core.StepPath{"key": project}, caller.Viewer)
	return found && sees, err
}

func (s *server) stepTargetHeld(ctx context.Context, q core.Queryer, of core.ProjectPathForAPI, value string) (bool, error) {
	switch of {
	case core.ProjectPathIssueForAPI:
		return core.IssueHeld(ctx, q, value)
	case core.ProjectPathProjectForAPI:
		_, err := s.LoadProject(ctx, q, value)
		return heldUnlessNotFound(err)
	case core.ProjectPathArtifactForAPI:
		_, err := core.LoadArtifactRowByID(ctx, q, value)
		return heldUnlessNotFound(err)
	case core.ProjectPathAskForAPI:
		return s.AskReads().In(q).Held(ctx, value)
	case core.ProjectPathCommentForAPI:
		return core.HeldV2(ctx, q, value, "comment", conversations.CommentHeldSQL)
	case core.ProjectPathMessageForAPI:
		return core.HeldV2(ctx, q, value, "message", core.MessageHeldSQL)
	case core.ProjectPathResultForAPI:
		return core.HeldV2(ctx, q, value, "check result", resultHeldSQL)
	}
	return true, nil
}

func heldUnlessNotFound(err error) (bool, error) {
	var refusal *apicode.Refused
	if errors.As(err, &refusal) && refusal.Code.Status() == http.StatusNotFound {
		return false, nil
	}
	return err == nil, err
}

func (s *server) judgeSeenTarget(ctx context.Context, q core.Queryer, caller core.RuleCaller, step *core.RuleStep, _ []byte) (layerJudgement, error) {
	marked, err := s.seenStepTarget(ctx, q, step.Route, step.Path, caller.Viewer)
	return layerJudgement{marked: marked}, err
}
