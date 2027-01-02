package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames"
)

func readEvents(ctx context.Context, deps Deps, ids []int64) ([]*batchEvent, error) {
	rows, err := deps.Store.Pool.Query(ctx, `
		select e.id, e.issue_key, e.artifact_id::text, e.project_key,
		       coalesce(e.project_key, i.project_key, ar.project_key, ''),
		       e.seq, e.type, e.actor, e.notify, e.created_at, e.payload,
		       coalesce(ar.slug, ''), coalesce(i.route, ai.route),
		       coalesce(case when i.claimed_by->>'kind' = 'session' then i.claimed_by->>'id' end, ''),
		       `+access.AnyPrivateProjectSQL+`, `+access.SomebodyMissesSQL("coalesce(e.project_key, i.project_key, ar.project_key)")+`,
		       coalesce(e.owed_keys = `+architectFactOnly+`, false)
		from events e
		left join issues i on i.key = e.issue_key
		left join artifacts ar on ar.id = e.artifact_id
		left join issues ai on ai.key = ar.issue_key
		where e.id = any($1::bigint[])
		order by e.id
	`, ids)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (*batchEvent, error) {
		item := &batchEvent{}
		var actor, payload []byte
		if err := row.Scan(&item.event.ID, &item.event.IssueKey, &item.event.ArtifactID, &item.event.ProjectKey,
			&item.event.Project, &item.event.Seq, &item.event.Type, &actor, &item.event.Notify,
			&item.event.CreatedAt, &payload, &item.slug, &item.routing.route, &item.routing.claimant, &item.anyPrivate, &item.somebodyMisses, &item.architectOnly); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(actor, &item.event.Actor); err != nil {
			return nil, err
		}
		item.event.Payload = storedPayload(deps, item.event, payload)
		item.reachesNobody = events.ReachesNobody(item.event)
		item.event, item.asksUnfollow = asPublished(item.event)
		return item, nil
	})
}

func storedPayload(deps Deps, event model.Event, stored []byte) any {
	payload, err := model.DecodeEventPayload(event.Type, stored)
	if err != nil {
		deps.log().Error("dispatch outbox: decode event payload", "event_id", event.ID, "event_type", event.Type, "error", err)
		return model.UndecodedEventPayload(stored)
	}
	return payload
}

// SelectWriteDestinations reads where the stored events ids go, without publishing them. It reads
// session and role information within the context that envoy returns, and the database within
// ctx. It asks for that context only when it needs session or role information. An event whose
// payload does not decode gives an error beside the destinations that are known, its own and those
// of the other events.
func SelectWriteDestinations(ctx context.Context, envoy func() context.Context, deps Deps, ids []int64) ([]model.WriteEventDestinations, error) {
	items, err := readEvents(ctx, deps, ids)
	if err != nil {
		return nil, err
	}
	if len(items) != len(ids) {
		return nil, fmt.Errorf("read %d of %d write events", len(items), len(ids))
	}
	var failures []error
	for _, item := range items {
		if _, undecoded := item.event.Payload.(model.UndecodedEventPayload); undecoded {
			failures = append(failures, fmt.Errorf("the payload of event %d (%s) does not decode, so whom else it reaches is unknown", item.event.ID, item.event.Type))
		}
		if item.event.Type == model.ControllerFeedEventType {
			continue
		}
		owned := item.event.IssueKey != nil || item.event.ArtifactID != nil || item.event.ProjectKey != nil
		if owned && !item.reachesNobody {
			item.owner = "owned"
			if item.item, err = envelope(item.event, item.slug, nil); err != nil {
				return nil, err
			}
		}
	}
	want := newWanted()
	for _, item := range items {
		if item.owner != "" {
			_, _ = eventDestinations(item, want)
		}
	}
	found, err := loadLookups(ctx, deps.Store.Pool, deps.relaying, want)
	if err != nil {
		return nil, err
	}
	found.checkChildArchitectScopes(ctx, func(ctx context.Context, holder string) architectSessionScope {
		if deps.Sessions != nil {
			ctx = envoy()
		}
		return deps.readArchitectScope(ctx, holder)
	}, want.childArchitects)
	roleCtx := ctx
	if deps.RoleClaims != nil && (want.copyPolicy || len(found.documents) != 0 || len(found.threads) != 0 ||
		len(found.primaries) != 0 || len(found.roots) != 0 || len(found.messages) != 0) {
		roleCtx = envoy()
	}
	resolved := prepareRecipientRoles(roleCtx, deps, want, found)
	var routed []string
	for _, item := range items {
		if item.owner == "" {
			continue
		}
		chosen, err := eventDestinations(item, found)
		if err != nil {
			failures = append(failures, err)
		}
		item.destinationsOf = chosen.list
		item.awaitingArchitect = chosen.awaitingArchitect
		for _, dest := range chosen.list {
			_, known := resolved[dest.role]
			if dest.role != "" && !known && !slices.Contains(routed, dest.role) {
				routed = append(routed, dest.role)
			}
		}
	}
	leaveOutUnseenCopies(ctx, deps, items)
	if len(routed) > 0 {
		added := resolveRoles(envoy(), deps, routed)
		if resolved == nil {
			resolved = added
		} else {
			for role, resolution := range added {
				resolved[role] = resolution
			}
		}
	}
	result := make([]model.WriteEventDestinations, 0, len(items))
	for _, item := range items {
		answer := model.WriteEventDestinations{Event: item.event}
		answer.AwaitingArchitect = item.awaitingArchitect != architectAvailable
		for _, dest := range item.destinationsOf {
			if dest.unjudged != nil {
				if !slices.Contains(failures, dest.unjudged) {
					failures = append(failures, dest.unjudged)
				}
				continue
			}
			if dest.messageReplyID != "" {
				sessionID, _ := subjectnames.AgentSession(dest.subject)
				decision, err := decideMessageReplyCopy(ctx, deps, item.event.ID, dest.messageReplyID, sessionID)
				if err != nil {
					failures = append(failures, err)
					continue
				}
				switch decision {
				case skipped:
					continue
				case waiting:
					answer.Items = append(answer.Items, model.WriteRecipient{Kind: "session", ID: sessionID, State: "pending"})
					continue
				}
			}
			if dest.role == "" {
				routedTo(&answer, dest.subject)
				continue
			}
			resolution := resolved[dest.role]
			forward := eventRoleForward(deps, item, dest.role, resolution)
			recipient := model.WriteRecipient{Kind: "role", ID: dest.role, State: "routed"}
			if forward.holder != "" {
				recipient.SessionID = new(forward.holder)
			}
			switch {
			case resolution.err != nil:
				recipient.State = "unknown"
				failures = append(failures, resolution.err)
			case forward.keptFor != "", forward.service != nil && !resolution.live():
				recipient.State = "will_keep"
			case forward.skip != "":
				recipient.State = "skipped"
			case forward.err != nil:
				recipient.State = "pending"
			}
			answer.Items = append(answer.Items, recipient)
		}
		result = append(result, answer)
	}
	return result, errors.Join(failures...)
}

func routedTo(answer *model.WriteEventDestinations, subject string) {
	if destinationKey(subject) == ownerTopicKey {
		answer.Subjects = append(answer.Subjects, subject)
		return
	}
	id, ok := subjectnames.AgentSession(subject)
	if ok {
		answer.Items = append(answer.Items, model.WriteRecipient{Kind: "session", ID: id, State: "routed"})
	}
}
