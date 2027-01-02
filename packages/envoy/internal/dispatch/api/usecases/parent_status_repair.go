package usecases

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	parentStatusRepairRoute    = "parent-status-repair"
	parentStatusRepairAttempts = 10
	parentStatusRepairPause    = time.Second
)

func RunParentStatusRepairAtBoot(ctx context.Context, deps core.Deps) error {
	if !deps.ParentStatusRule.On() {
		return nil
	}
	s := &Server{Server: &core.Server{Deps: deps}}
	defer s.Detached.Close()
	return s.repairParentStatuses(context.WithValue(ctx, core.MountKey{}, &core.Mount{Version: core.ApiV1, Name: parentStatusRepairRoute}))
}

type parentStatusRepair struct {
	key, project, open string
	distance           int
}

func readParentStatusRepairs(ctx context.Context, q core.Queryer, rule core.ParentStatusRule) ([]parentStatusRepair, error) {
	rows, err := q.Query(ctx, `
		with recursive up as (
			select o.key as open_key, o.parent_key as key, 1 as distance
			from issues o where o.status <> 'done' and o.parent_key is not null
			union all
			select up.open_key, i.parent_key, up.distance + 1
			from up join issues i on i.key = up.key
			where i.parent_key is not null and up.distance < $1
		)
		select distinct on (i.key) i.key, i.project_key, up.open_key, up.distance
		from up join issues i on i.key = up.key
		join issues o on o.key = up.open_key
		where i.status = 'done' and i.project_key = any($2)
		order by i.key, up.distance, o.project_key, o.number
	`, refs.IssueDepthCap, rule.Projects)
	if err != nil {
		return nil, fmt.Errorf("read the closed issues above open ones: %w", err)
	}
	repairs, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (parentStatusRepair, error) {
		var repair parentStatusRepair
		err := row.Scan(&repair.key, &repair.project, &repair.open, &repair.distance)
		return repair, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the closed issues above open ones: %w", err)
	}
	slices.SortFunc(repairs, func(a, b parentStatusRepair) int {
		return cmp.Or(cmp.Compare(a.distance, b.distance), cmp.Compare(a.key, b.key))
	})
	return repairs, nil
}

func (s *Server) repairParentStatuses(ctx context.Context) error {
	pool, err := s.ReadyPool()
	if err != nil {
		return err
	}
	repairs, err := readParentStatusRepairs(ctx, pool, s.Deps.ParentStatusRule)
	if err != nil {
		return err
	}
	ctx = store.WithBackgroundPass(ctx)
	reopened := 0
	var failed []string
	for _, repair := range repairs {
		written, err := s.repairParentStatus(ctx, repair)
		if err != nil {
			failed = append(failed, repair.key)
			s.Log().Error("dispatch: the parent status repair could not reopen an issue; the next run tries it again",
				"issue", repair.key, "open", repair.open, "error", err)
			continue
		}
		if written.Wrote {
			reopened++
		}
		reopened += len(written.ReopenedAbove)
	}
	s.Log().Info("dispatch: parent status repair finished", "reopened", reopened, "failed", len(failed))
	if len(failed) > 0 {
		return fmt.Errorf("parent status repair could not reopen %s; the release can run again, and then tries again", strings.Join(failed, ", "))
	}
	return nil
}

func (s *Server) repairParentStatus(ctx context.Context, repair parentStatusRepair) (issuekit.IssueWriteResult, error) {
	for number := 1; ; number++ {
		attemptCtx, attempt := store.WithAttempt(ctx)
		written, err := issuekit.Of(s.Server).WriteParentStatusRepair(attemptCtx, repair.project, repair.call(attemptCtx))
		if number == parentStatusRepairAttempts || !lostToAnotherWrite(attempt, err) {
			return written, err
		}
		if attempt.RefusedWith(err) {
			s.Log().Warn("dispatch: a write met another in the database", "issue", repair.key, "attempt", number, "error", docs.LoggedFault(err))
		}
		if err := s.Clock().Sleep(ctx, parentStatusRepairPause); err != nil {
			return written, err
		}
	}
}

func lostToAnotherWrite(attempt *store.Attempt, err error) bool {
	if _, stopped := errors.AsType[*store.HoldEndedError](err); stopped {
		return true
	}
	if refusal, refused := errors.AsType[*apicode.Refused](err); refused {
		return refusal.Code == apicode.WriteConflict
	}
	return attempt.RefusedWith(err) && len(attempt.Durable()) == 0
}

func (repair parentStatusRepair) call(ctx context.Context) core.IssueWriteCall {
	inProgress := "in_progress"
	open := repair.open
	call := core.IssueWriteCall{
		Writer:      parentStatusRuleWriter(),
		Key:         repair.key,
		Outliving:   ctx,
		AdviceRoute: parentStatusRepairRoute,
		Comment: &core.IssueComment{Author: core.ParentStatusRuleActor, Words: func(before model.Issue) string {
			return fmt.Sprintf("Dispatch moved this issue from `%s` to `in_progress` when it started, because %s below it is open. %s",
				before.Status, core.IssueBelowForComment(before.Project, open), issuekit.StatusChangeRuleSentence)
		}},
		Step: &core.IssueWriteCallStep{Leaves: func(ctx context.Context, q core.Queryer, before model.Issue) (bool, error) {
			if before.ClosedAt == nil {
				return true, nil
			}
			below, err := issuekit.ReadRuleSubtrees(ctx, q, []string{before.Key})
			if err != nil {
				return false, err
			}
			return len(issuekit.OpenBelow(before.Key, issuekit.ChildrenOf(below))) == 0, nil
		}},
	}
	call.Fields.Status = &inProgress
	return call
}
