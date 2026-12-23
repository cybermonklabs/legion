package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/accessrule"
)

// sessionAudienceFrame filters a copy at the transport boundary, not the stored event.
// A role that can move to a different recipient has no bound session for this purpose.
func (s *server) sessionAudienceFrame(ctx context.Context, frame []byte, session string) ([]byte, error) {
	if !bytes.Contains(frame, []byte(`"thread_logins"`)) {
		return frame, nil
	}
	beginEvent, endEvent, ok := topLevelMember(frame, "event")
	if !ok {
		return frame, nil
	}
	event := frame[beginEvent:endEvent]
	beginPayload, endPayload, ok := topLevelMember(event, "payload")
	if !ok {
		return frame, nil
	}
	begin, end, ok := topLevelMember(event[beginPayload:endPayload], "thread_logins")
	if !ok {
		return frame, nil
	}
	begin, end = beginEvent+beginPayload+begin, beginEvent+beginPayload+end
	var people []string
	if err := json.Unmarshal(frame[begin:end], &people); err != nil {
		return nil, fmt.Errorf("decode delivery audience: %w", err)
	}
	if len(people) == 0 {
		return frame, nil
	}
	count := len(people)
	if session == "" {
		people = people[:0]
	} else {
		var owner struct {
			Project    string  `json:"project"`
			IssueKey   *string `json:"issue_key"`
			ArtifactID *string `json:"artifact_id"`
		}
		if err := json.Unmarshal(event, &owner); err != nil {
			return nil, fmt.Errorf("read the event owner from the delivery: %w", err)
		}
		project := owner.Project
		if project == "" && (owner.IssueKey != nil || owner.ArtifactID != nil) {
			var err error
			project, _, err = graphstore.ScopeOf(ctx, s.deps.Store.Pool, owner.IssueKey, owner.ArtifactID)
			if err != nil {
				return nil, err
			}
		}
		var err error
		people, err = s.sessionAudiencePeople(ctx, project, session, people)
		if err != nil {
			return nil, err
		}
	}
	if len(people) == count {
		return frame, nil
	}
	kept, err := json.Marshal(people)
	if err != nil {
		return nil, fmt.Errorf("encode delivery audience: %w", err)
	}
	return slices.Concat(frame[:begin], kept, frame[end:]), nil
}

func (s *server) sessionAudiencePeople(ctx context.Context, project, session string, people []string) ([]string, error) {
	if project == "" {
		return people[:0], nil
	}
	q := s.deps.Store.Pool
	rows, err := q.Query(ctx, `
		select tied.login, coalesce(person.member_kind, ''), coalesce(`+
		accessrule.PersonSeesProjectSQLIn("public.", "tied.login", "person.member_kind", "p")+`, false)
		from public.session_owners tied
		left join public.people person on person.email = tied.login
		join public.projects p on p.key = $1
		where tied.session_id = $2
	`, project, session)
	if err != nil {
		return nil, fmt.Errorf("read the receiving session's people: %w", err)
	}
	type recipient struct {
		login, kind string
		sees        bool
	}
	owners, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (recipient, error) {
		var owner recipient
		err := row.Scan(&owner.login, &owner.kind, &owner.sees)
		return owner, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the receiving session's people: %w", err)
	}
	if len(owners) == 0 {
		return people[:0], nil
	}
	for _, owner := range owners {
		if !owner.sees || owner.kind != "full" && owner.kind != "restricted" {
			return people[:0], nil
		}
		if owner.kind == "full" || len(people) == 0 {
			continue
		}
		viewer := model.Viewer{Person: owner.login, Restricted: true, Sees: []string{project}}
		names, err := projectNamedPeople(ctx, q, viewer, project, people)
		if err != nil {
			return nil, err
		}
		slices.Sort(names)
		people = slices.DeleteFunc(people, func(login string) bool {
			_, visible := slices.BinarySearch(names, login)
			return !visible
		})
	}
	return people, nil
}
