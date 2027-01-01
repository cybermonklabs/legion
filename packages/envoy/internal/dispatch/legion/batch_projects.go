package legion

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
)

func batchProjects(ctx context.Context, tx pgx.Tx, project string, events []stateEvent) ([]string, error) {
	var admission json.RawMessage
	if slices.ContainsFunc(events, func(event stateEvent) bool { return event.Kind == eventAdmission }) {
		err := tx.QueryRow(ctx, `select value from legion_current where project = $1 and issue_key = $2 and field = $3`,
			project, AdmissionKey, FieldAdmission).Scan(&admission)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return nil, fmt.Errorf("read the admission block of %s before its state events: %w", project, err)
		}
	}
	return eventProjects(project, events, admission), nil
}

func eventProjects(project string, events []stateEvent, admission json.RawMessage) []string {
	projects := map[string]bool{}
	for _, event := range events {
		named := map[string]bool{}
		switch event.Kind {
		case eventBoot:
		case eventAdmission:
			addIssueProjects(named, event.raw)
			addIssueProjects(named, admission)
		case eventChange:
			if _, known := contracts.IssueProject(event.Issue); !known {
				return nil
			}
			addIssueProjects(named, event.raw)
		default:
			return nil
		}
		if len(named) == 0 {
			named[project] = true
		}
		maps.Copy(projects, named)
	}
	return slices.Sorted(maps.Keys(projects))
}

func addIssueProjects(projects map[string]bool, raw json.RawMessage) {
	var value any
	_ = json.Unmarshal(raw, &value)
	var add func(any)
	add = func(value any) {
		switch value := value.(type) {
		case string:
			if project, issue := contracts.IssueProject(value); issue {
				projects[project] = true
			}
		case []any:
			for _, item := range value {
				add(item)
			}
		case map[string]any:
			for name, member := range value {
				add(name)
				add(member)
			}
		}
	}
	add(value)
}
