package usecases

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchops/comments"
	"github.com/sjawhar/envoy/dispatchwire/posts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func (s *Server) delegatedWriteRefusal(ctx context.Context, q core.Queryer, covers, subject string, route *core.ApiRoute, path core.PathValues, data []byte) (decoded *core.V2Request, delivery *requestkit.DelegatedDelivery, decodeErr, refusal error) {
	if decoded, decodeErr, refusal = decodeDelegatedBody(route, path, data); decodeErr != nil || refusal != nil {
		return nil, nil, decodeErr, refusal
	}
	delivery, refusal = s.delegatedTargetRefusal(ctx, q, covers, subject, route, path, decoded.Body)
	return decoded, delivery, nil, refusal
}

func decodeDelegatedBody(route *core.ApiRoute, path core.PathValues, data []byte) (decoded *core.V2Request, decodeErr, refusal error) {
	if route.HumaReads {
		if decoded, decodeErr = MustV2Decoder(*route).decodeBody(path, data); decodeErr != nil {
			return nil, decodeErr, nil
		}
		return decoded, nil, delegationBodyRefusal(*route, decoded.Members, data)
	}
	judged := data
	if route.Body.Optional && len(data) == 0 {
		judged = []byte("{}")
	}
	var members map[string]json.RawMessage
	if err := json.Unmarshal(judged, &members); err != nil {
		return nil, core.InvalidJSONBody(err), nil
	}
	if err := delegationBodyRefusal(*route, members, judged); err != nil {
		return nil, nil, err
	}
	decoded, decodeErr = MustV2Decoder(*route).decodeBody(path, data)
	return decoded, decodeErr, nil
}

func delegationBodyRefusal(route core.ApiRoute, members map[string]json.RawMessage, data []byte) error {
	allowed := apiaccess.DelegationMembers(route.Delegation)
	for _, name := range slices.Sorted(maps.Keys(members)) {
		if route.DelegationState != "" && strings.EqualFold(name, "state") {
			continue
		}
		if !slices.ContainsFunc(allowed, func(field string) bool { return strings.EqualFold(name, field) }) {
			return core.DelegationRefusal(fmt.Sprintf("member %q is not a text or placement field of this operation", name))
		}
	}
	if route.DelegationState == "" {
		return nil
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return core.DelegationRefusal("a thread resolution requires the resolved state")
	}
	found := false
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return core.Errorf(apicode.InvalidJSON, "invalid JSON body")
		}
		var raw json.RawMessage
		if err := decoder.Decode(&raw); err != nil {
			return core.Errorf(apicode.InvalidJSON, "invalid JSON body")
		}
		if strings.EqualFold(token.(string), "state") {
			found = true
			var state string
			if json.Unmarshal(raw, &state) != nil || state != route.DelegationState {
				return core.DelegationRefusal("a thread resolution may set only state resolved")
			}
		}
	}
	if !found {
		return core.DelegationRefusal("a thread resolution requires the resolved state")
	}
	return nil
}

func (s *Server) GateDelegatedWrite(route core.ApiRoute, decoder *V2Decoder, next http.HandlerFunc) http.HandlerFunc {
	if route.Delegation == "" {
		return next
	}
	return func(w http.ResponseWriter, r *http.Request) {
		delegated, err := core.DelegatedCaller(r)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if !delegated {
			next(w, r)
			return
		}
		if route.Delegation == core.DelegationCommentReplyForAPI || route.Delegation == core.DelegationDirectReplyForAPI {
			if followUp, err := conversations.FollowUpRequested(r); followUp || err != nil {
				s.WriteHandlerError(w, r, core.DelegationRefusal("a follow-up is not a text answer of this operation"))
				return
			}
		}
		covers, err := s.CallerProject(r)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		actor, _, err := s.BrokerCredentialActor(r)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		var delivery *requestkit.DelegatedDelivery
		if decoder != nil {
			r = requestkit.MarkedDelegated(r)
			data, err := decoder.readJSONBytes(r)
			if err != nil {
				requestkit.Of(s.Server).WriteV2DecodeError(w, r, err)
				return
			}
			decoded, found, decodeErr, err := s.delegatedWriteRefusal(r.Context(), s.Database(), covers.Key(), actor.ID, &route, r, data)
			if decodeErr != nil {
				requestkit.Of(s.Server).WriteV2DecodeError(w, r, decodeErr)
				return
			}
			if err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
			r, delivery = requestkit.WithJSONBody(r, decoded, data), found
		} else {
			body, err := readDelegatedV1Body(r, route)
			if err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
			if delivery, err = s.delegatedTargetRefusal(r.Context(), s.Database(), covers.Key(), actor.ID, &route, r, body); err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
		}
		if delivery != nil {
			if err := s.listenedReplierRefusal(r, actor, *delivery); err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
		}
		next(w, r)
	}
}

func readDelegatedV1Body(r *http.Request, route core.ApiRoute) (any, error) {
	if r.Header.Get("Content-Type") != "" && core.JsonContentTypeRefusal(r) != nil {
		return nil, core.DelegationRefusal("this operation accepts JSON text, not an upload or form")
	}
	data, err := core.ReadBounded(r, route.BodyLimit)
	if err != nil {
		return nil, err
	}
	r.Body = io.NopCloser(bytes.NewReader(data))
	var members map[string]json.RawMessage
	if len(data) != 0 || route.Delegation != routing.DelegationResolve {
		if err := json.Unmarshal(data, &members); err != nil {
			return nil, core.Errorf(apicode.InvalidJSON, "invalid JSON body")
		}
	}
	if err := delegationBodyRefusal(route, members, data); err != nil {
		return nil, err
	}
	return delegationV1Body(route.Delegation, data)
}

func (s *Server) listenedReplierRefusal(r *http.Request, actor model.Actor, delivery requestkit.DelegatedDelivery) error {
	defer core.AuthTimeOf(r.Context()).Span()()
	principal, err := s.CallerPrincipal(r)
	if err != nil {
		return err
	}
	roleReply, err := s.LookUpRoleHolderReply(r.Context(), delivery.Target, delivery.Session, actor, principal)
	if err != nil {
		return err
	}
	if roleReply.Allows(delivery.Target) {
		return nil
	}
	kept, err := (&conversations.Server{Server: s.Server}).KeptMentionReplier(r.Context(), delivery.Comment, delivery.Attempt, &delivery.Target)
	if err != nil {
		return err
	}
	if kept.Takes(delivery.Target, core.Deref(delivery.Session), delivery.State, actor.ID) {
		return nil
	}
	return core.DelegationRefusal("the conversation delivery is not authorized for this subject")
}

func delegationV1Body(operation routing.DelegationWrite, data []byte) (any, error) {
	switch operation {
	case routing.DelegationIssueComment, routing.DelegationDocumentComment:
		return requestkit.DelegationInputOf[core.CommentInput](data)
	case routing.DelegationIssueMessage:
		return requestkit.DelegationInputOf[core.CreateMessageInput](data)
	case routing.DelegationMessageReply:
		return requestkit.DelegationInputOf[conversations.MessageReplyInput](data)
	case core.DelegationCommentReplyForAPI:
		return requestkit.DelegationInputOf[conversations.CommentReplyInput](data)
	}
	return nil, nil
}

// delegatedBodyType is the type as which delegatedTargetRefusal reads the body of operation, nil where
// it reads none.
func delegatedBodyType(operation routing.DelegationWrite) reflect.Type {
	switch operation {
	case routing.DelegationIssueComment, routing.DelegationDocumentComment:
		return reflect.TypeFor[core.CommentInput]()
	case routing.DelegationIssueMessage:
		return reflect.TypeFor[core.CreateMessageInput]()
	case routing.DelegationMessageReply:
		return reflect.TypeFor[conversations.MessageReplyInput]()
	}
	return nil
}

func (s *Server) delegatedTargetRefusal(ctx context.Context, q core.Queryer, covers, subject string, route *core.ApiRoute, path core.PathValues, body any) (*requestkit.DelegatedDelivery, error) {
	defer core.AuthTimeOf(ctx).Span()()
	switch route.Delegation {
	case routing.DelegationIssueComment, routing.DelegationDocumentComment:
		owner := core.Owner{IssueKey: new(path.PathValue("key"))}
		if route.Delegation == routing.DelegationDocumentComment {
			owner = core.Owner{ArtifactID: new(path.PathValue("id"))}
		}
		return nil, s.delegatedCommentRefusal(ctx, q, covers, owner, body.(core.CommentInput))
	case routing.DelegationComment:
		sent := body.(comments.CommentPost)
		if sent.Issue != nil {
			if err := requestkit.DelegatedTargetOutside(ctx, q, core.IssueProject, covers, strings.TrimSpace(*sent.Issue)); err != nil {
				return nil, err
			}
		}
		if sent.Artifact != nil {
			if err := requestkit.DelegatedTargetOutside(ctx, q, requestkit.ArtifactProject, covers, strings.TrimSpace(*sent.Artifact)); err != nil {
				return nil, err
			}
		}
		return nil, s.delegatedCommentRefusal(ctx, q, covers, core.Owner{IssueKey: sent.Issue, ArtifactID: sent.Artifact}, core.CommentInput{
			CommentCreate: posts.CommentCreate{Body: sent.Body, ReplyTo: sent.ReplyTo, AskID: sent.Ask, Anchor: sent.Anchor},
		})
	case routing.DelegationIssueMessage:
		if input := body.(core.CreateMessageInput); input.InReplyTo != nil {
			return nil, requestkit.DelegatedTargetOutside(ctx, q, conversations.CommentProject, covers, strings.TrimSpace(*input.InReplyTo))
		}
	case routing.DelegationMessageReply:
		return s.delegatedReplyRefusal(ctx, q, covers, subject, path.PathValue("id"), body.(conversations.MessageReplyInput).Attempt, nil)
	case routing.DelegationCommentReply, routing.DelegationDirectReply:
		switch input := body.(type) {
		case conversations.CommentReplyInput:
			return s.delegatedReplyRefusal(ctx, q, covers, subject, path.PathValue("id"), input.Attempt, input.Target)
		case conversations.DirectReplyInput:
			return s.delegatedReplyRefusal(ctx, q, covers, subject, path.PathValue("id"), input.Attempt, input.Target)
		}
	}
	return nil, nil
}

func (s *Server) delegatedCommentRefusal(ctx context.Context, q core.Queryer, covers string, owner core.Owner, input core.CommentInput) error {
	if requestkit.BodyNamesDeliveredParty(pmdoc.ReadBodyPartyReferences(pmdoc.LineFeeds(input.Body), s.Deps.Origins)) {
		return core.DelegationRefusal("its body names a session or role outside code, and a delegated write delivers to no party")
	}
	if input.ReplyTo != nil {
		if err := requestkit.DelegatedTargetOutside(ctx, q, conversations.CommentProject, covers, strings.TrimSpace(*input.ReplyTo)); err != nil {
			return err
		}
	}
	if input.AskID != nil {
		if err := requestkit.DelegatedTargetOutside(ctx, q, requestkit.AskProject, covers, strings.TrimSpace(*input.AskID)); err != nil {
			return err
		}
	}
	if input.Anchor == nil {
		return nil
	}
	outside := core.DelegationRefusal("the anchor does not resolve within this write's project")
	outside.Input = "anchor.artifact"
	artifact, err := s.ReadAnchorArtifact(ctx, q, owner, strings.TrimSpace(input.Anchor.Artifact))
	if core.Unaddressed(err) {
		return outside
	}
	var refusal *apicode.Refused
	if errors.As(err, &refusal) && refusal.Code == apicode.InvalidAnchor {
		return outside
	}
	if err != nil {
		return err
	}
	if artifact.Project == "" || artifact.Project != covers {
		return outside
	}
	return nil
}

func (s *Server) delegatedReplyRefusal(
	ctx context.Context, q core.Queryer, covers, subject, commentID string, attempt int, target *string,
) (*requestkit.DelegatedDelivery, error) {
	unresolved := core.DelegationRefusal("the comment does not resolve to a project or an authorized conversation delivery")
	id, ok := access.CanonicalID(commentID)
	if !ok {
		return nil, unresolved
	}
	comment, err := conversationkit.Of(s.Server).LoadComment(ctx, q, id)
	switch {
	case core.Unaddressed(err):
		return nil, unresolved
	case err != nil:
		return nil, err
	case comment.IssueKey != nil:
		return nil, requestkit.DelegatedTargetOutside(ctx, q, core.IssueProject, covers, *comment.IssueKey)
	case comment.ArtifactID != nil:
		return nil, requestkit.DelegatedTargetOutside(ctx, q, conversations.CommentProject, covers, comment.ID)
	}
	noDelivery := core.DelegationRefusal("the conversation reply names no delivery for this subject")
	noDelivery.Input = "attempt"
	if !core.FitsIntegerColumn(attempt) {
		return nil, noDelivery
	}
	delivery := requestkit.DelegatedDelivery{Comment: comment.ID, Attempt: attempt}
	err = q.QueryRow(ctx, `
		select d.target, d.session_id, d.state
		from comment_deliveries d
		where d.comment_id = $1 and d.target = coalesce($2, d.target) and d.attempt = $3
		order by d.target
		limit 1
	`, comment.ID, target, attempt).Scan(&delivery.Target, &delivery.Session, &delivery.State)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, noDelivery
	}
	if err != nil {
		return nil, err
	}
	if delivery.Session != nil && *delivery.Session == subject {
		return nil, nil
	}
	return &delivery, nil
}
