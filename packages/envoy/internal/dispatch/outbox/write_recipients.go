package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// CommandReachesAgent reports whether the proposed event would notify a session or role.
// It selects recipients without publishing, recording attempts or refreshing any routing.
func CommandReachesAgent(ctx context.Context, q store.Queryer, event model.Event) (bool, error) {
	item := &batchEvent{pendingEvent: pendingEvent{event: event}}
	if event.IssueKey != nil {
		if err := q.QueryRow(ctx, `select project_key, route,
			coalesce(case when claimed_by->>'kind' = 'session' then claimed_by->>'id' end, '')
			from issues where key=$1`, *event.IssueKey).Scan(&item.event.Project, &item.routing.route, &item.routing.claimant); err != nil {
			return false, err
		}
		if item.routing.claimant != "" {
			return true, nil
		}
	}
	var err error
	item.item, err = envelope(item.event, "", nil)
	if err != nil {
		return false, err
	}
	want := newWanted()
	if _, err := selectEventDestinations(item, want); err != nil {
		return false, err
	}
	found, err := loadLookups(ctx, q, want)
	if err != nil {
		return false, err
	}
	selected, err := selectEventDestinations(item, found)
	if err != nil {
		return false, err
	}
	for _, dest := range selected.list {
		if dest.role != "" || strings.HasPrefix(dest.subject, contracts.AgentTopicPrefix) {
			return true, nil
		}
	}
	return false, nil
}

func SelectWriteDestinations(ctx context.Context, deps Deps, ids []int64) ([]model.WriteEventDestinations, error) {
	rows, err := deps.Store.Pool.Query(ctx, `
		select e.id, e.issue_key, e.artifact_id::text, e.project_key,
		       coalesce(e.project_key, i.project_key, ar.project_key, ''),
		       e.seq, e.type, e.actor, e.notify, e.created_at, e.payload,
		       coalesce(ar.slug, ''), coalesce(i.route, ai.route),
		       coalesce(case when i.claimed_by->>'kind' = 'session' then i.claimed_by->>'id' end, '')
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
	var items []*batchEvent
	for rows.Next() {
		item := &batchEvent{}
		var actor, payload []byte
		err = rows.Scan(&item.event.ID, &item.event.IssueKey, &item.event.ArtifactID, &item.event.ProjectKey,
			&item.event.Project, &item.event.Seq, &item.event.Type, &actor, &item.event.Notify,
			&item.event.CreatedAt, &payload, &item.slug, &item.routing.route, &item.routing.claimant)
		if err == nil {
			err = json.Unmarshal(actor, &item.event.Actor)
		}
		if err == nil {
			err = json.Unmarshal(payload, &item.event.Payload)
		}
		if err != nil {
			break
		}
		item.event, item.asksUnfollow = asPublished(item.event)
		if item.event.IssueKey != nil || item.event.ArtifactID != nil || item.event.ProjectKey != nil {
			item.owner = "owned"
			item.item, err = envelope(item.event, item.slug, nil)
			if err != nil {
				break
			}
		}
		items = append(items, item)
	}
	if err == nil {
		err = rows.Err()
	}
	rows.Close()
	if err != nil {
		return nil, err
	}
	if len(items) != len(ids) {
		return nil, fmt.Errorf("read %d of %d write events", len(items), len(ids))
	}
	want := newWanted()
	for _, item := range items {
		if item.owner != "" {
			_, _ = selectEventDestinations(item, want)
		}
	}
	found, err := loadLookups(ctx, deps.Store.Pool, want)
	if err != nil {
		return nil, err
	}
	resolved := resolveUnpinnedRoleMentions(ctx, deps, found.readings()...)
	if resolved == nil {
		resolved = map[string]roleResolution{}
	}
	result := make([]model.WriteEventDestinations, 0, len(items))
	var failures []error
	for _, item := range items {
		answer := model.WriteEventDestinations{Event: item.event}
		if item.owner == "" || item.event.Type == "message.withdrawn" {
			result = append(result, answer)
			continue
		}
		selected, selectErr := selectEventDestinations(item, found)
		if selectErr != nil {
			failures = append(failures, selectErr)
		}
		for _, dest := range selected.list {
			if dest.role == "" {
				routedTo(&answer, dest.subject)
				continue
			}
			resolution, ok := resolved[dest.role]
			if !ok {
				resolution.resolution, resolution.err = resolveRole(ctx, deps, dest.role)
				resolution.at = time.Now()
				resolved[dest.role] = resolution
			}
			forward := eventRoleForward(item.event.Type, dest.role, item.item, resolution)
			recipient := model.WriteRecipient{Kind: "role", ID: dest.role, State: "routed"}
			if forward.holder != "" {
				recipient.SessionID = new(forward.holder)
			}
			switch {
			case resolution.err != nil:
				recipient.State = "unknown"
				failures = append(failures, resolution.err)
			case forward.keptFor != "":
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
	id, ok := sessionOfSubject(subject)
	if ok {
		answer.Items = append(answer.Items, model.WriteRecipient{Kind: "session", ID: id, State: "routed"})
	}
}
