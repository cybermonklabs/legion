package usecases

import (
	"context"
	"errors"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchops/follows"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/documents"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/text/mentions"
)

const howSubscription = "subscription"

type outsideAnswer struct {
	ask func(ctx context.Context) error
}

func (*outsideAnswer) Error() string {
	return "usecases: a read needs an answer from outside the database"
}

func (s *Server) inSnapshot(ctx context.Context, read func(ctx context.Context, tx pgx.Tx, viewer model.Viewer) error) error {
	for {
		err := s.StoreOf(ctx).Pool.InSnapshot(ctx, func(tx pgx.Tx) error {
			ctx, _, err := core.SnapshotViewerOf(ctx, tx)
			if err != nil {
				return core.ViewerReadRefusal(err)
			}
			viewer, held := core.ViewerFrom(ctx)
			if !held {
				return core.ErrNoRequestViewer
			}
			return read(ctx, tx, viewer)
		})
		outside, needed := errors.AsType[*outsideAnswer](err)
		if !needed {
			return err
		}
		if err := outside.ask(ctx); err != nil {
			return err
		}
	}
}

type agentSight struct {
	server *Server
	w      http.ResponseWriter
	pods   core.RosterVisibility
}

func (sight *agentSight) seen(ctx context.Context, tx pgx.Tx, agents []string) (map[string]bool, error) {
	seen, err := sight.server.AgentsSeenIn(ctx, tx, agents, sight.pods)
	if errors.Is(err, core.ErrPodBindingsUnread) {
		return nil, &outsideAnswer{ask: func(ctx context.Context) error {
			sight.server.ReadPodBindings(ctx, sight.w, &sight.pods)
			return nil
		}}
	}
	return seen, err
}

func (sight *agentSight) titledAndSeen(ctx context.Context, tx pgx.Tx, rows []follows.Follow) ([]follows.Follow, error) {
	agents := make([]string, len(rows))
	for index, row := range rows {
		agents[index] = row.Agent
	}
	seen, err := sight.seen(ctx, tx, agents)
	if err != nil {
		return nil, err
	}
	rows = slices.DeleteFunc(rows, func(row follows.Follow) bool { return !seen[row.Agent] })
	titles, err := titlesOfSeen(ctx, tx, slices.DeleteFunc(agents, func(agent string) bool { return !seen[agent] })...)
	if err != nil {
		return nil, err
	}
	for index := range rows {
		rows[index].Title = titles[rows[index].Agent]
	}
	return rows, nil
}

func titlesOfSeen(ctx context.Context, tx pgx.Tx, agents ...string) (titles map[string]string, err error) {
	err = store.AsOwnerIn(ctx, tx, follows.OwnerReadsTitles, func(q store.Queryer) error {
		titles, err = delivery.ResolveSessionTitles(ctx, q, agents)
		return err
	})
	return titles, err
}

func speaksFor(ctx context.Context, session string) error {
	caller, _, ok := core.AdmittedCallerIn(ctx)
	switch {
	case !ok:
		return core.ErrNoAdmittedCaller
	case core.CredentialProvesSession(caller) && session != "" && session != caller.ID:
		return core.AnotherSessionError()
	}
	return nil
}

func (s *Server) followersOf(ctx context.Context, w http.ResponseWriter, node string) ([]follows.Follow, error) {
	id, whole := access.CanonicalID(node)
	short := !whole && !text.IsIssueKey(node) && mentions.IsIDPrefix(node) && refs.CanStartUUID(node)
	if !whole && !short {
		subscribers, err := (&issues.Server{Server: s.Server}).IssueSubscribers(ctx, w, node)
		return subscriptions(follows.FollowNode{Kind: graphstore.KindIssue, ID: node}, subscribers), err
	}
	caller, _, ok := core.AdmittedCallerIn(ctx)
	if !ok {
		return nil, core.ErrNoAdmittedCaller
	}
	agents := &agentSight{server: s, w: w}
	var kind string
	var followers []follows.Follow
	if err := s.inSnapshot(ctx, func(ctx context.Context, tx pgx.Tx, viewer model.Viewer) (err error) {
		if short {
			if id, err = wholeNodeID(ctx, tx, caller, node, s.prefixViewer(caller, viewer)); err != nil {
				return err
			}
		}
		if kind, err = kindSeen(ctx, tx, id, viewer); err != nil || kind == graphstore.KindArtifact {
			return err
		}
		if followers, err = s.followers(ctx, tx, follows.FollowNode{Kind: kind, ID: id}); err != nil {
			return err
		}
		followers, err = agents.titledAndSeen(ctx, tx, followers)
		return err
	}); err != nil {
		return nil, err
	}
	if kind != graphstore.KindArtifact {
		return followers, nil
	}
	document, err := s.followableDocument(ctx, id)
	if err != nil {
		return nil, err
	}
	subscribers, err := (&documents.Server{Server: s.Server}).DocumentSubscribers(ctx, w, document)
	return subscriptions(follows.FollowNode{Kind: graphstore.KindArtifact, ID: id}, subscribers), err
}

func (s *Server) followableDocument(ctx context.Context, id string) (model.Artifact, error) {
	document, err := s.StandingDocument(ctx, id)
	if err == nil {
		err = core.RefuseNoProjectDocument(core.ApiV2, document)
	}
	return document, err
}

func (s *Server) prefixViewer(caller model.Actor, viewer model.Viewer) refs.Viewer {
	person, session := refs.DirectPostReader(caller)
	return refs.Viewer{Human: person, Session: session, Origins: s.Deps.Origins, Projects: viewer, Documents: true}
}

func wholeNodeID(ctx context.Context, tx pgx.Tx, caller model.Actor, short string, viewer refs.Viewer) (string, error) {
	var found []refs.Candidate
	for _, kind := range []string{graphstore.KindAsk, graphstore.KindComment, graphstore.KindArtifact} {
		one, err := refs.ResolvePrefix(ctx, tx, caller.Recorded(), kind, refs.Scope{}, short, viewer)
		var several *refs.ErrPrefixAmbiguous
		switch {
		case err == nil:
			found = append(found, one)
		case errors.As(err, &several):
			found = append(found, several.Candidates...)
		case !errors.Is(err, pgx.ErrNoRows):
			return "", err
		}
	}
	switch len(found) {
	case 0:
		return "", noNodeHasID(short)
	case 1:
		return found[0].ID, nil
	}
	return "", &refs.ErrPrefixAmbiguous{Prefix: short, Candidates: found}
}

func noNodeHasID(id string) error {
	return core.Errorf(apicode.NotFound, "no issue, document, question or comment has the id %s", id)
}

var projectPathOfKind = map[string]routing.ProjectPath{
	graphstore.KindIssue: routing.ProjectPathIssue, graphstore.KindArtifact: routing.ProjectPathArtifact,
	graphstore.KindAsk: routing.ProjectPathAsk, graphstore.KindComment: routing.ProjectPathComment,
}

func pathOfNode(node follows.FollowNode) core.StepPath {
	if node.Kind == graphstore.KindIssue {
		return core.StepPath{"key": node.ID}
	}
	return core.StepPath{"id": node.ID}
}

func seesNode(ctx context.Context, q core.Queryer, node follows.FollowNode, viewer model.Viewer) (bool, error) {
	_, sees, err := core.ReadSightRow(ctx, q, projectPathOfKind[node.Kind], pathOfNode(node), viewer)
	if err != nil || !sees || node.Kind != graphstore.KindComment {
		return sees, err
	}
	direct, owner, opening, _, err := core.DirectPostOwner(ctx, q, node.ID)
	if err != nil || !direct {
		return err == nil, err
	}
	if sees, err := core.SeesDirectPost(ctx, q, opening, viewer); err != nil || !sees {
		return false, err
	}
	caller, _, ok := core.AdmittedCallerIn(ctx)
	if !ok {
		return false, core.ErrNoAdmittedCaller
	}
	person, session := refs.DirectPostReader(caller)
	if person || session == "" {
		return person, nil
	}
	return core.SeenToSpeakInDirectConversation(ctx, q, owner, opening, session, node.ID, 0, viewer)
}

func kindSeen(ctx context.Context, tx pgx.Tx, id string, viewer model.Viewer) (string, error) {
	named := ""
	for _, kind := range []string{graphstore.KindAsk, graphstore.KindComment, graphstore.KindArtifact} {
		sees, err := seesNode(ctx, tx, follows.FollowNode{Kind: kind, ID: id}, viewer)
		if err != nil {
			return "", err
		}
		if sees {
			named = kind
		}
	}
	if named == "" {
		return "", noNodeHasID(id)
	}
	return named, nil
}

func subscriptions(node follows.FollowNode, subscribers []conversationkit.Subscriber) []follows.Follow {
	rows := make([]follows.Follow, len(subscribers))
	for index, row := range subscribers {
		subscription := &follows.FollowSubscription{
			Topics: row.Topics, Removable: new(row.Removable), LastSeen: new(row.LastSeen), UnsubscribeRequested: row.UnsubscribeRequested,
		}
		if row.Via != "" {
			subscription.Via = new(row.Via)
		}
		if row.State != "" {
			subscription.AgentState = new(row.State)
		}
		rows[index] = follows.Follow{Agent: row.SessionID, Title: row.Title, Node: node, How: howSubscription, Subscription: subscription}
	}
	return rows
}

func (s *Server) followsOf(ctx context.Context, w http.ResponseWriter, agent string) ([]follows.Follow, error) {
	agents := &agentSight{server: s, w: w}
	var known *bool
	var rows []follows.Follow
	err := s.inSnapshot(ctx, func(ctx context.Context, tx pgx.Tx, viewer model.Viewer) error {
		rows = nil
		seen, err := agents.seen(ctx, tx, []string{agent})
		if err != nil || !seen[agent] {
			return err
		}
		titles, err := titlesOfSeen(ctx, tx, agent)
		if err != nil {
			return err
		}
		asked, err := s.askedToEnd(ctx, tx, agent, viewer)
		if err != nil {
			return err
		}
		if len(asked) > 0 && known == nil {
			return &outsideAnswer{ask: func(ctx context.Context) error {
				listed, err := s.knownToEnvoy(ctx, agent)
				known = &listed
				return err
			}}
		}
		if rows, err = followedBy(ctx, tx, agent, viewer); err != nil {
			return err
		}
		if known != nil && *known {
			for _, node := range asked {
				rows = append(rows, follows.Follow{Node: node, How: howSubscription, Subscription: &follows.FollowSubscription{UnsubscribeRequested: true}})
			}
		}
		for index := range rows {
			rows[index].Agent, rows[index].Title = agent, titles[agent]
		}
		return nil
	})
	return rows, err
}

func (s *Server) knownToEnvoy(ctx context.Context, agent string) (bool, error) {
	if s.Deps.Envoy == nil {
		return false, nil
	}
	known, err := conversationkit.Of(s.Server).KnownSessions(ctx, []string{agent})
	return len(known) > 0, err
}

func (s *Server) askedToEnd(ctx context.Context, tx pgx.Tx, agent string, viewer model.Viewer) ([]follows.FollowNode, error) {
	requests, err := core.UnsubscribeRequests(ctx, tx, "payload ->> 'session_id'", agent)
	if err != nil {
		return nil, err
	}
	var nodes []follows.FollowNode
	judged := map[follows.FollowNode]bool{}
	for _, request := range requests {
		node := follows.FollowNode{Kind: graphstore.KindIssue, ID: core.Deref(request.Owner.IssueKey)}
		if request.Owner.IssueKey == nil {
			node = follows.FollowNode{Kind: graphstore.KindArtifact, ID: core.Deref(request.Owner.ArtifactID)}
		}
		if !request.Open || judged[node] {
			continue
		}
		judged[node] = true
		subscribable, err := s.subscribable(ctx, tx, node, viewer)
		if err != nil {
			return nil, err
		}
		if subscribable {
			nodes = append(nodes, node)
		}
	}
	return nodes, nil
}

func (s *Server) subscribable(ctx context.Context, tx pgx.Tx, node follows.FollowNode, viewer model.Viewer) (bool, error) {
	sees, err := seesNode(ctx, tx, node, viewer)
	if err != nil || !sees || node.Kind != graphstore.KindArtifact {
		return sees, err
	}
	document, err := s.LoadArtifact(ctx, tx, node.ID)
	if err != nil {
		return false, err
	}
	return core.ArtifactDeletedError(document) == nil && core.RefuseNoProjectDocument(core.ApiV2, document) == nil, nil
}
