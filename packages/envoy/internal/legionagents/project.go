package legionagents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/listenerwire"
)

type Project = listenerwire.LegionProject

func projectKey(project string) string { return "project." + project }

func ValidateProject(project string) error {
	if len(project) > maxProjectBytes {
		return invalid("legion_project is %d bytes, past %d", len(project), maxProjectBytes)
	}
	if !projectTokenPattern.MatchString(project) {
		return invalid("legion_project %q is not a Legion project token (lower-case letters and digits)", project)
	}
	return nil
}

func (s *Store) PutProject(ctx context.Context, project string, record Project) (Project, error) {
	if err := ValidateProject(project); err != nil {
		return Project{}, err
	}
	if !isUTCTimestamp(record.UpdatedAt) {
		return Project{}, invalid("updated_at %q is not an RFC 3339 UTC time (2026-10-26T03:15:00Z)", record.UpdatedAt)
	}
	value, err := json.Marshal(record)
	if err != nil {
		return Project{}, fmt.Errorf("encode legion project %s: %w", project, err)
	}
	if err := ctx.Err(); err != nil {
		return Project{}, fmt.Errorf("write legion project %s: %w", project, err)
	}
	callCtx, cancel := context.WithTimeout(ctx, s.readWait)
	defer cancel()
	if _, err := s.bucket().PutWithin(callCtx, projectKey(project), value); err != nil {
		return Project{}, fmt.Errorf("write legion project key %s: %w", projectKey(project), err)
	}
	return record, nil
}

func (s *Store) Project(ctx context.Context, project string) (record Project, found bool, err error) {
	if err := ValidateProject(project); err != nil {
		return Project{}, false, err
	}
	if err := ctx.Err(); err != nil {
		return Project{}, false, err
	}
	callCtx, cancel := context.WithTimeout(ctx, s.readWait)
	defer cancel()
	stored, err := s.bucket().GetWithin(callCtx, projectKey(project))
	eventline.APIError("Store.Project", "DIRECT.GET", err)
	if errors.Is(err, nats.ErrKeyNotFound) {
		return Project{}, false, nil
	}
	if err != nil {
		return Project{}, false, fmt.Errorf("read legion project %s: %w", project, err)
	}
	if err := json.Unmarshal(stored.Value(), &record); err != nil {
		return Project{}, false, fmt.Errorf("%w: legion project %s: %w", ErrMalformedRecord, project, err)
	}
	return record, true, nil
}
