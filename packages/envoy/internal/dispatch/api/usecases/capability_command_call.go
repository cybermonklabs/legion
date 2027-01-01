package usecases

import (
	"context"

	"errors"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/requestkit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues/issuekit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

// findNamedTargets fills in the stand-ins that name a row, each once its caller is known to read
// the row's owner. A row that is hidden, one that is missing and a name that two rows hold leave
// the stand-in, and say nothing of which it was.
func (s *Server) findNamedTargets(ctx context.Context, q core.Queryer, viewer model.Viewer, step *core.RuleStep) error {
	found := map[string]string{}
	for _, held := range step.StandIns {
		if held.Names == nil {
			continue
		}
		target := *held.Names
		if key := target.Owner.IssueKey; key != nil && found[*key] != "" {
			target.Owner.IssueKey = new(found[*key])
		}
		id, err := s.namedRow(ctx, q, viewer, target)
		if errors.Is(err, requestkit.ErrStepReadsStandIn) {
			continue
		}
		if err != nil {
			return err
		}
		if id != "" {
			found[held.Id] = id
			step.Send(held.Id, id)
		}
	}
	return nil
}

func (s *Server) namedRow(ctx context.Context, q core.Queryer, viewer model.Viewer, target core.NamedTarget) (string, error) {
	if target.IssueRef != "" {
		return issueNamed(ctx, q, viewer, target.IssueRef)
	}
	if target.Comment != "" {
		return requestkit.HolderOfComment(ctx, q, viewer, target.Comment, target.Holder)
	}
	owner := target.Owner.RefPrefix()
	if owner == "" {
		return requestkit.DocumentOfNoIssue(ctx, q, viewer, target.Document)
	}
	of := core.ProjectPathProjectForAPI
	if target.Owner.IssueKey != nil {
		of = core.ProjectPathIssueForAPI
	}
	if _, sees, err := core.ReadCallerRow(ctx, q, of, core.StepPath{"key": owner}, viewer); err != nil || !sees {
		return "", err
	}
	return requestkit.Of(s.Server).DocumentNamed(ctx, q, target)
}

func issueNamed(ctx context.Context, q core.Queryer, viewer model.Viewer, ref string) (string, error) {
	keys, err := issuekit.IssueRefKeysOn(ctx, q, ref)
	if err != nil {
		return "", requestkit.NoneFor(err)
	}
	var read []string
	for _, key := range keys {
		_, sees, err := core.ReadCallerRow(ctx, q, core.ProjectPathIssueForAPI, core.StepPath{"key": key}, viewer)
		if err != nil {
			return "", err
		}
		if sees {
			read = append(read, key)
		}
	}
	if len(read) != 1 {
		return "", nil
	}
	return read[0], nil
}
