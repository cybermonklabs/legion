package legionagents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/listenerwire"
)

// Project is a Legion project's answering record, the key project.<legion_project>, which the
// listener's wire package declares (listenerwire.LegionProject): whether the project's daemon
// answers for its stopped agents, and when it last said so (RFC 3339 UTC). The daemon writes it at
// boot and every minute while its loop is configured (PUT /v1/legion/projects/<project>), and the
// listener hands the project's messages to the daemon while Answering is true, whether or not the
// daemon runs now: only the flag it last stated counts, never the record's age, so a daemon that
// stated true and stopped still gets its agents' messages, which JetStream holds until it reads
// them (cmd/listener, legion_handoff.go; spec v21, section 2.12 of dispatch://INFRA-204's plan).
// UpdatedAt is for an operator's reading. No agent read reaches the key: those read a session key
// or an issue or role prefix.
type Project = listenerwire.LegionProject

func projectKey(project string) string { return "project." + project }

// ValidateProject refuses a name that is not a Legion project token (claim.ProjectToken): lower-case
// letters and digits, at most 64 bytes.
func ValidateProject(project string) error {
	if len(project) > maxProjectBytes {
		return invalid("legion_project is %d bytes, past %d", len(project), maxProjectBytes)
	}
	if !projectTokenPattern.MatchString(project) {
		return invalid("legion_project %q is not a Legion project token (lower-case letters and digits)", project)
	}
	return nil
}

// PutProject records project's answering record and answers it as stored. A project token or an
// updated_at that is not an RFC 3339 UTC time is refused with ErrInvalid and nothing written. The
// write is one call under the store's bound (bound).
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
	callCtx, cancel := s.bound(ctx)
	defer cancel()
	if _, err := s.bucket().PutWithin(callCtx, projectKey(project), value); err != nil {
		return Project{}, fmt.Errorf("write legion project key %s: %w", projectKey(project), err)
	}
	return record, nil
}

// Project reads project's answering record; found is false when the bucket holds none. A record
// that does not decode is ErrMalformedRecord naming the project. The read is one call under the
// store's bound (bound).
func (s *Store) Project(ctx context.Context, project string) (record Project, found bool, err error) {
	if err := ValidateProject(project); err != nil {
		return Project{}, false, err
	}
	if err := ctx.Err(); err != nil {
		return Project{}, false, err
	}
	callCtx, cancel := s.bound(ctx)
	defer cancel()
	stored, err := s.bucket().GetWithin(callCtx, projectKey(project))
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
