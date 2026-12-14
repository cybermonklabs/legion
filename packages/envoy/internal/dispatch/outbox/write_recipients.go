package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// SelectWriteDestinations reads stored events against current routing. It shares selection with
// the publisher but does not settle mention attempts, keep fallback copies, or publish anything.
// Its store must be the system store: routing and recipient sight need the complete record.
//
// It never asks the listener again, whatever deps.RefreshListenerRecord holds: it runs on the
// write's request path, and publication refreshes an expired listener record after the commit. So
// it judges every sight it reads, a receiver's (readLookups) and a role holder's
// (withholdFromUnseenHolder), with a refresh that asks nothing (settle), and a pair whose verdict
// rests on a list of an expired record stays unread (access.SightListUnread). That receiver is left
// out, a holder so judged reads pending, and the selection fails (errListenerRecordExpired), which
// the API answers as an unknown audience, never as a smaller known one.
func SelectWriteDestinations(ctx context.Context, deps Deps, ids []int64) ([]model.WriteEventDestinations, error) {
	deps.RefreshListenerRecord = func(context.Context) bool { return false }
	rows, err := deps.Store.Pool.Query(ctx, `
		select e.id, e.issue_key, e.artifact_id::text, e.project_key,
		       coalesce(e.project_key, i.project_key, ar.project_key, ''),
		       e.seq, e.type, e.actor, e.notify, e.created_at, e.payload,
		       coalesce(ar.slug, ''), coalesce(i.route, ai.route),
		       coalesce(case when i.claimed_by->>'kind' = 'session' then i.claimed_by->>'id' end, ''),
		       `+access.AnySightMayWithholdSQL()+`, coalesce(source_message.source_project, '')
		from events e
		left join issues i on i.key = e.issue_key
		left join artifacts ar on ar.id = e.artifact_id
		left join issues ai on ai.key = ar.issue_key
		left join `+eventProjectJoinSQL+`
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
			&item.event.CreatedAt, &payload, &item.slug, &item.routing.route, &item.routing.claimant,
			&item.maskIssueNames, &item.sourceProject)
		if err == nil {
			err = json.Unmarshal(actor, &item.event.Actor)
		}
		if err == nil {
			err = json.Unmarshal(payload, &item.event.Payload)
		}
		if err != nil {
			break
		}
		if item.event.IssueKey != nil || item.event.ArtifactID != nil || item.event.ProjectKey != nil {
			item.owner = "owned"
			item.item, err = envelope(item.event, item.slug)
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
	found, err := readLookups(ctx, deps, want)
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
			if destinationKey(dest.subject) == ownerTopicKey {
				answer.Subjects = append(answer.Subjects, dest.subject)
				continue
			}
			if dest.role == "" {
				if id, ok := strings.CutPrefix(dest.subject, contracts.AgentTopicPrefix); ok {
					answer.Items = append(answer.Items, model.WriteRecipient{Kind: "session", ID: id, State: "routed"})
				}
				continue
			}
			resolution, ok := resolved[dest.role]
			if !ok {
				resolution.resolution, resolution.err = resolveRole(ctx, deps, dest.role)
				resolution.at = time.Now()
				resolved[dest.role] = resolution
			}
			forward := forwardOf(dest.role, item.item, resolution.resolution, resolution.err, resolution.at)
			// Read the same holder-admission rule as publication, without sending or keeping.
			withholdFromUnseenHolder(ctx, deps, dest.role, item.item, forward)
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
				failures = append(failures, forward.err)
			}
			answer.Items = append(answer.Items, recipient)
		}
		result = append(result, answer)
	}
	return result, errors.Join(failures...)
}
