package usecases

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchops/follows"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	apiasks "github.com/sjawhar/envoy/internal/dispatch/api/asks"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/documents"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text/mentions"
	"github.com/sjawhar/envoy/internal/dispatch/usecases/asking"
)

type askedFollow struct {
	agent    string
	node     follows.FollowNode
	follows  bool
	ofThread bool
}

func readFollowChange(follower, node string, change follows.FollowChange) (askedFollow, error) {
	asked := askedFollow{node: follows.FollowNode{Kind: change.Kind, ID: node}, follows: change.State == follows.StateFollowing}
	switch change.Kind {
	case graphstore.KindAsk, graphstore.KindComment:
		asked.ofThread = true
	case graphstore.KindIssue, graphstore.KindArtifact:
	default:
		return askedFollow{}, core.InputErrorf("kind", apicode.InvalidInput, "kind must be one of issue, artifact, ask, comment")
	}
	if id, ok := access.CanonicalID(node); ok && change.Kind != graphstore.KindIssue {
		asked.node.ID = id
	}
	leaves := asked.ofThread && change.State == follows.StateStopped
	agent, err := askroutes.FollowerSessionOf(follower, !leaves)
	if err != nil {
		return askedFollow{}, core.InputErrorf("follower", apicode.InvalidInput, "{follower} must be the id of an agent: %v", err)
	}
	asked.agent = agent
	switch {
	case change.State == follows.StateStopped, asked.follows && asked.ofThread:
		return asked, nil
	case asked.follows:
		return askedFollow{}, core.InputErrorf("state", apicode.InvalidInput,
			"the agent's own program subscribes to an issue or a document: state following is for a question or a comment")
	}
	return askedFollow{}, core.InputErrorf("state", apicode.InvalidInput, "state must be one of following, stopped")
}

func (s *Server) admitFollowChange(ctx context.Context, follower, node string, change follows.FollowChange) error {
	asked, err := readFollowChange(follower, node, change)
	if err != nil {
		return err
	}
	if ctx, _, err = s.admitToNode(ctx, asked.node); err != nil {
		return err
	}
	_, err = s.followsAsPerson(ctx, asked, change.Actor)
	return err
}

func (s *Server) admitToNode(ctx context.Context, node follows.FollowNode) (context.Context, follows.FollowNode, error) {
	caller, _, ok := core.AdmittedCallerIn(ctx)
	if !ok {
		return ctx, node, core.ErrNoAdmittedCaller
	}
	ctx, viewer, err := core.SnapshotViewerOf(ctx, s.Database())
	if err != nil {
		return ctx, node, core.ViewerReadRefusal(err)
	}
	route := core.ApiRoute{RouteRow: core.RouteRow{Scope: routing.ScopeProject, ProjectOf: projectPathOfKind[node.Kind]}}
	if node.Kind == graphstore.KindAsk {
		route.IDs = &routing.IDRoute{Kind: graphstore.KindAsk, NotFound: apicode.AskNotFound}
	}
	if node.Kind != graphstore.KindIssue && mentions.IsIDPrefix(node.ID) && refs.CanStartUUID(node.ID) {
		whole, err := core.WholeID(ctx, s.Database(), node.Kind, refs.Scope{}, node.ID, caller, s.prefixViewer(caller, viewer))
		if err != nil {
			return ctx, node, err
		}
		if whole == "" {
			code, _ := apiaccess.SightNotFound(route.ProjectOf, route.IDs)
			return ctx, node, core.Errorf(code, "no %s whose id starts with %q", node.Kind, node.ID)
		}
		node.ID = whole
	}
	path := pathOfNode(node)
	if err := s.projectScopeRefusal(ctx, s.Database(), core.TieOf(caller), caller.Credential, func(context.Context) (model.Viewer, error) {
		return viewer, nil
	}, &route, path); err != nil {
		return ctx, node, err
	}
	sees, err := seesNode(ctx, s.Database(), node, viewer)
	switch {
	case err != nil:
		return ctx, node, err
	case !sees:
		code, missing := apiaccess.SightNotFound(route.ProjectOf, route.IDs)
		return ctx, node, core.Errorf(code, "%s", missing)
	case node.Kind == graphstore.KindComment:
		err = conversations.DirectPostWriteRefusal(ctx, s.Database(), node.ID)
	}
	return ctx, node, err
}

func (s *Server) changeFollow(ctx context.Context, request *routing.Request, follower, node string, change follows.FollowChange) (follows.FollowAnswer, error) {
	asked, err := readFollowChange(follower, node, change)
	if err != nil {
		return follows.FollowAnswer{}, err
	}
	if ctx, asked.node, err = s.admitToNode(ctx, asked.node); err != nil {
		return follows.FollowAnswer{}, err
	}
	who, err := s.followWriter(ctx, request, asked, change.Actor)
	if err != nil {
		return follows.FollowAnswer{}, err
	}
	answer := follows.FollowAnswer{Agent: asked.agent, Node: asked.node, State: change.State}
	switch {
	case asked.node.Kind == graphstore.KindAsk:
		if asked.follows {
			if err = apiasks.RefuseUnreachedFollower(ctx, s.Database(), asked.agent, pathOfNode(asked.node), requestkit.Of(s.Server).ProjectOfAsk); err != nil {
				break
			}
		}
		err = apiasks.Of(s.Server).AskRoutes().SetFollower(ctx, who,
			asking.Follow{AskID: asked.node.ID, Session: asked.agent, Follows: asked.follows, Leaves: !asked.follows},
			func(ctx context.Context, written *asks.Reads, id string) (err error) {
				answer.Since, err = written.FollowSinceUnchecked(ctx, id, asked.agent, asked.follows)
				return err
			})
	case asked.node.Kind == graphstore.KindComment:
		err = (&conversations.Server{Server: s.Server}).SetThreadFollower(ctx, asked.node.ID, asked.agent, who, asked.follows,
			func(askID string) string {
				return fmt.Sprintf("PUT /api/v2/follows/%s/%s with the kind ask", asked.agent, askID)
			},
			func(ctx context.Context, tx pgx.Tx, root, agent, _ string) error {
				stored, err := conversationkit.ReadThreadFollowState(ctx, tx, root, agent)
				answer.Node.ID, answer.Since = root, stored.Since()
				return err
			})
	default:
		answer.State, err = s.endSubscription(ctx, request, asked, who)
	}
	if refused, ok := errors.AsType[*apicode.Refused](err); ok && refused.Code == apicode.FollowerInput {
		err = core.InputErrorf("follower", apicode.InvalidInput, "%v", refused)
	}
	if err != nil {
		return follows.FollowAnswer{}, err
	}
	return answer, nil
}

func (s *Server) endSubscription(ctx context.Context, request *routing.Request, asked askedFollow, who model.Actor) (string, error) {
	var own core.Owner
	var subjects []conversationkit.EventSubject
	if asked.node.Kind == graphstore.KindIssue {
		project, err := s.SeenIssueProject(ctx, asked.node.ID)
		if err != nil {
			return "", err
		}
		own, subjects = core.IssueOwner(asked.node.ID), issues.IssueSubjects(project, asked.node.ID)
	} else {
		document, err := s.followableDocument(ctx, asked.node.ID)
		if err != nil {
			return "", err
		}
		own, subjects = core.DocumentOwner(document.ID), []conversationkit.EventSubject{documents.DocumentSubject(document.Project, document.Slug)}
	}
	err := conversationkit.Of(s.Server).RequestUnsubscribe(ctx, request.Writer(), who, own, asked.agent, subjects...)
	if conversationkit.NotSubscribed(err) {
		return follows.StateStopped, nil
	}
	return follows.StateEndRequested, err
}

func (s *Server) followsAsPerson(ctx context.Context, asked askedFollow, named *model.Actor) (bool, error) {
	caller, human, ok := core.AdmittedCallerIn(ctx)
	if !ok {
		return false, core.ErrNoAdmittedCaller
	}
	if human {
		return true, nil
	}
	itself, unnamed := core.SessionActorOf(ctx, s.Database(), caller, named)
	proven := core.CredentialProvesSession(caller)
	switch {
	case unnamed == nil && itself.ID == asked.agent && (proven || asked.ofThread):
		return false, nil
	case caller.Credential.Holds(model.ScopePerson):
		return true, nil
	case !proven && !asked.ofThread:
		return false, core.UnprovenRemoverError(itself.ID)
	case unnamed != nil:
		return false, unnamed
	}
	return false, core.Errorf(apicode.ActorSessionMismatch,
		"an agent follows and stops for itself: this request acts for session %s, and another agent's follows need the %s scope", itself.ID, model.ScopePerson)
}

func (s *Server) followWriter(ctx context.Context, request *routing.Request, asked askedFollow, named *model.Actor) (model.Actor, error) {
	asPerson, err := s.followsAsPerson(ctx, asked, named)
	if err != nil {
		return model.Actor{}, err
	}
	caller, human, _ := core.AdmittedCallerIn(ctx)
	switch {
	case human && asked.ofThread:
		return recordedActor(request.Callers.From(nil))
	case human:
		return recordedActor(request.Callers.Person())
	case asPerson:
		return s.followPerson(ctx, request, asked, named)
	}
	who, err := recordedActor(request.Callers.From(named))
	if asked.ofThread && caller.Act == nil {
		who.Act = nil
	}
	return who, err
}

func (s *Server) followPerson(ctx context.Context, request *routing.Request, asked askedFollow, named *model.Actor) (model.Actor, error) {
	person, err := recordedActor(request.Callers.Person())
	if err != nil {
		return model.Actor{}, err
	}
	if asked.ofThread {
		err = core.PathSessionPersonRefusal(ctx, s.Database(), person, asked.agent)
	} else {
		err = conversationkit.Of(s.Server).RefuseSeenSessionOfAnotherPerson(ctx, request.Writer(), person, asked.agent)
	}
	if err != nil {
		return model.Actor{}, err
	}
	return s.PersonThroughSession(ctx, person, named)
}

func recordedActor(actor any, err error) (model.Actor, error) {
	if err != nil {
		return model.Actor{}, err
	}
	return actor.(model.Actor), nil
}
