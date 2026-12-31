package api

import (
	"context"

	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"unicode"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/writequeue"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func (s *server) changeIssueStatus(w http.ResponseWriter, r *http.Request) {
	var input core.StatusChangeInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.writeStatusChangeRefusal(w, r, err, []core.StatusChangeEntry{})
		return
	}
	s.changeIssueStatusFrom(w, r, input)
}

func (s *server) changeIssueStatusFrom(w http.ResponseWriter, r *http.Request, input core.StatusChangeInput) {
	none := []core.StatusChangeEntry{}
	writer, err := s.RequestWriter(r, input.Actor)
	if err != nil {
		s.writeStatusChangeRefusal(w, r, err, none)
		return
	}
	change, err := core.ParseStatusChange(input)
	if err != nil {
		s.writeStatusChangeRefusal(w, r, err, none)
		return
	}
	ctx, key := r.Context(), r.PathValue("key")
	resumed, err := s.resumedStatusChange(ctx)
	if err != nil {
		s.writeStatusChangeRefusal(w, r, err, none)
		return
	}
	if resumed != nil {
		core.PartialWriteRecipients(ctx)
	}
	run := &statusChangeRun{
		server: s, key: key, change: change, writer: writer, callerName: statusChangeCallerName(writer.Actor),
		outliving: core.OutlivingTheClient(r), resumed: resumed, pointed: resumed != nil,
		adviceRoute: core.RouteName(r.Context()),
	}
	plan, err := s.planStatusChange(ctx, key, change, writer, resumed)
	if err == nil && change.Status == "done" {
		if !change.DryRun {
			ctx = core.WithCloseRequest(ctx)
		}
		err = run.readClosingChecks(ctx, plan.steps)
	}
	if err == nil && plan.conflict != nil {
		err = plan.conflict
	}
	if err == nil && !change.DryRun && change.Status == "done" && slices.ContainsFunc(plan.steps, core.StatusChangeStep.Closes) {
		err = run.settleClosingChecks(ctx, plan.steps)
	}
	if err == nil && change.DryRun {
		s.writeStatusChangeAnswer(w, r, plan.dryRunAnswer())
		return
	}
	var ran []core.StatusChangeEntry
	if err == nil {
		ran, err = run.steps(ctx, plan.steps)
	}
	run.answer(w, r, ran, err)
}

type statusChangePlan struct {
	named    model.Issue
	steps    []core.StatusChangeStep
	reopens  []core.StatusChangeEntry
	conflict *core.ParentStatusConflict
}

func (plan statusChangePlan) dryRunAnswer() core.StatusChangeAnswer {
	changed := make([]core.StatusChangeEntry, 0, len(plan.steps)+len(plan.reopens))
	for _, step := range plan.steps {
		entry := core.StatusChangeEntry{Key: step.Key, Status: step.StatusBefore, Parent: step.ParentBefore, PreviousLastSeq: step.LastSeq}
		if step.StatusAfter != nil {
			entry.Status = *step.StatusAfter
		}
		if step.Reparent {
			entry.Parent = step.ParentAfter
		}
		changed = append(changed, entry)
	}
	changed = append(changed, plan.reopens...)
	return core.StatusChangeAnswer{Issue: plan.named, Changed: changed}
}

func (s *server) planStatusChange(
	ctx context.Context, key string, change core.StatusChange, writer core.IssueWriter, resumed *core.StatusChangeRecovery,
) (statusChangePlan, error) {
	core.MarkDependencyWrite(ctx)
	pool, err := s.ReadyPool()
	if err != nil {
		return statusChangePlan{}, err
	}
	read, err := core.ReadStatusChange(ctx, pool, key, change)
	if err != nil {
		return statusChangePlan{}, err
	}
	for range core.ParentLockAttempts {
		plan, moved, err := s.planStatusChangeUnderLocks(ctx, key, change, writer, read, resumed)
		if err != nil || moved == nil {
			return plan, err
		}
		read = *moved
	}
	return statusChangePlan{}, core.Errorf(apicode.ParentContended,
		"the issues that the status change of %s writes changed at each of %d attempts while this request waited to lock them, so nothing was applied: read the issue and retry",
		key, core.ParentLockAttempts)
}

func (s *server) planStatusChangeUnderLocks(
	ctx context.Context, key string, change core.StatusChange, writer core.IssueWriter, read core.StatusChangeRead, resumed *core.StatusChangeRecovery,
) (statusChangePlan, *core.StatusChangeRead, error) {
	tx, err := s.Begin(ctx)
	if err != nil {
		return statusChangePlan{}, nil, err
	}
	defer tx.Rollback(ctx)
	held := issueWriteLocks(read.Steps(change))
	if err := lockIssueWriteOwners(ctx, tx, held); err != nil {
		return statusChangePlan{}, nil, err
	}
	return s.planStatusChangeOn(ctx, tx, key, change, writer, held, resumed, nil)
}

func (s *server) planStatusChangeOn(
	ctx context.Context, q core.Queryer, key string, change core.StatusChange, writer core.IssueWriter, held []string, resumed *core.StatusChangeRecovery, readViewer *model.Viewer,
) (statusChangePlan, *core.StatusChangeRead, error) {
	named, err := s.loadStatusChangeIssue(ctx, q, key, change, writer, resumed)
	if err != nil {
		return statusChangePlan{}, nil, err
	}
	if named.ClosedAt != nil && change.Status == "done" && !resumed.Holds(key) {
		return statusChangePlan{}, nil, core.Errorf(apicode.IssueClosed, "issue is closed")
	}
	again, err := core.ReadStatusChange(ctx, q, key, change)
	if err != nil {
		return statusChangePlan{}, nil, err
	}
	steps := slices.DeleteFunc(again.Steps(change), func(step core.StatusChangeStep) bool { return resumed.Holds(step.Key) })
	if !locksHeld(held, steps) {
		return statusChangePlan{}, &again, nil
	}
	steps, writes, err := visibleStatusChangeSteps(ctx, q, writer, again, steps)
	if err != nil {
		return statusChangePlan{}, nil, err
	}
	if readViewer != nil && !access.SeesEveryRow(*readViewer) {
		for _, step := range steps {
			if step.Key != key && !readViewer.Reads(step.Project) {
				return statusChangePlan{}, nil, core.ErrStepTargetUnreadable
			}
		}
	}
	plan, err := s.judgeStatusChangePlan(ctx, q, named, change, writer, steps, writes, resumed)
	return plan, nil, err
}

func (s *server) loadStatusChangeIssue(
	ctx context.Context, q core.Queryer, key string, change core.StatusChange, writer core.IssueWriter, resumed *core.StatusChangeRecovery,
) (model.Issue, error) {
	if writer.CallerProject != "" {
		project, private, err := core.IssueProject(ctx, q, key)
		if err != nil {
			return model.Issue{}, err
		}
		if project == "" || !access.CredentialCovers(core.ListedCredential(ctx, writer.CallerProject), project, private) {
			return model.Issue{}, core.OutsideProjectScopeError(writer.CallerProject)
		}
	}
	named, err := s.LoadIssue(ctx, q, key)
	if err != nil || change.ExpectedSeq == nil {
		return named, err
	}
	if resumed != nil {
		return named, resumed.Fence(*change.ExpectedSeq).RefuseForeignEvents(ctx, q, key)
	}
	if *change.ExpectedSeq != int64(named.LastSeq) {
		return model.Issue{}, core.ErrIssueChanged()
	}
	return named, nil
}

func visibleStatusChangeSteps(
	ctx context.Context, q core.Queryer, writer core.IssueWriter, read core.StatusChangeRead, steps []core.StatusChangeStep,
) ([]core.StatusChangeStep, core.IssueWritePlan, error) {
	callerProject := writer.CallerProject
	credential := core.ListedCredential(ctx, callerProject)
	viewer, _ := core.ViewerFrom(ctx)
	hides := core.ViewerHidesRows(ctx)
	var keys []string
	if callerProject != "" || hides {
		keys = read.Walked()
	} else {
		keys = make([]string, 0, len(steps))
		for _, step := range steps {
			keys = append(keys, step.Key)
		}
	}
	rows, err := core.ReadIssueWriteRows(ctx, q, keys)
	if err != nil {
		return nil, core.IssueWritePlan{}, err
	}
	var leftOut map[string]bool
	if callerProject != "" || hides {
		leftOut = read.LeftOut(func(key string) bool {
			row := rows[key]
			return callerProject != "" && !access.CredentialCovers(credential, row.Project, row.Private) ||
				hides && !slices.Contains(viewer.Sees, row.Project)
		})
	}
	writes := core.IssueWritePlan{Steps: make([]core.IssueWriteStep, 0, len(steps))}
	planned := make([]core.StatusChangeStep, 0, len(steps))
	for _, step := range steps {
		if leftOut[step.Key] {
			continue
		}
		row := rows[step.Key]
		step.Title, step.Project, step.LastSeq, step.ProvenSessions = row.Title, row.Project, row.LastSeq, row.ProvenSessions
		planned = append(planned, step)
		writes.Steps = append(writes.Steps, step.IssueWriteStep)
	}
	return planned, writes, nil
}

func (s *server) judgeStatusChangePlan(
	ctx context.Context, q core.Queryer, named model.Issue, change core.StatusChange, writer core.IssueWriter,
	steps []core.StatusChangeStep, writes core.IssueWritePlan, resumed *core.StatusChangeRecovery,
) (statusChangePlan, error) {
	for _, step := range steps {
		if _, err := s.AuthorizeManagementWrite(ctx, q, writer, step.IssueWriteStep, step.ProvenSessions, nil, false); err != nil {
			return statusChangePlan{}, err
		}
	}
	var holds func(string) bool
	if change.DryRun {
		holds = func(string) bool { return true }
	} else if rule := s.Deps.ParentStatusRule; rule.On() {
		holds = rule.Holds
	}
	conflict, err := core.ParentStatusConflictOf(ctx, q, writes, holds, writer.CallerProject)
	if err != nil {
		return statusChangePlan{}, err
	}
	var reopens []core.StatusChangeEntry
	if rule := s.Deps.ParentStatusRule; named.ClosedAt != nil && change.Status != "done" && rule.On() && !resumed.Holds(named.Key) {
		var above []string
		if above, err = refs.IssueAncestors(ctx, q, named.Key); err != nil {
			return statusChangePlan{}, err
		}
		if err = rule.RequireChildReopenAuthority(ctx, q, writer, named, above); err != nil {
			return statusChangePlan{}, err
		}
		if change.DryRun {
			if reopens, err = previewReopenAbove(ctx, q, writer, rule, above); err != nil {
				return statusChangePlan{}, err
			}
		}
	}
	return statusChangePlan{named: named, steps: steps, reopens: reopens, conflict: conflict}, nil
}

type statusChangeRun struct {
	server      *server
	key         string
	adviceRoute string
	change      core.StatusChange
	writer      core.IssueWriter
	callerName  string
	outliving   context.Context
	resumed     *core.StatusChangeRecovery
	pointed     bool
	named       core.IssueWriteResult
	namedRan    bool
	moved       []core.StatusChangeMove
	closeReads  map[string]*core.CloseCheckRead
	closing     []string
	settled     map[string]bool
	counts      *core.CloseWindowCounts
}

func (run *statusChangeRun) steps(ctx context.Context, steps []core.StatusChangeStep) ([]core.StatusChangeEntry, error) {
	s := run.server
	ran := []core.StatusChangeEntry{}
	var fence *core.IssueWriteFence
	if run.change.ExpectedSeq != nil {
		fence = run.resumed.Fence(*run.change.ExpectedSeq)
	}
	var claim *core.RequestKeyClaim
	if held, keyed := ctx.Value(core.RequestKeyClaimKey{}).(core.RequestKeyClaim); keyed {
		claim = &held
	}
	for index, step := range steps {
		group := len(ran) == 0 && len(run.closing) > 1
		if group {
			if err := run.confirmAgain(ctx); err != nil {
				return ran, err
			}
		}
		call := run.call(step, fence, claim)
		if group && step.Closes() {
			call.Step.ReadClose = run.readAgainInGroup(step.Key)
		}
		written, err := s.WriteIssue(ctx, call)
		if err != nil {
			return ran, err
		}
		if step.Key == run.key {
			run.named, run.namedRan = written, true
		}
		if !written.Wrote {
			continue
		}
		if fence != nil {
			for _, id := range written.NamedEvents {
				fence.Own[id] = true
			}
		}
		ran = append(ran, core.AnsweredStatusChangeEntry(written.Issue, written.PreviousLastSeq))
		ran = written.ReopenedAbove.AppendEntries(ctx, ran, run.writer.CallerProject, nil)
		if written.Moved != nil {
			run.moved = append(run.moved, *written.Moved)
		}
		run.pointed = run.pointed || claim != nil
		if s.StatusChangeAfterStep != nil {
			s.StatusChangeAfterStep(ctx, index)
		}
	}
	return ran, nil
}

func (run *statusChangeRun) answer(w http.ResponseWriter, r *http.Request, ran []core.StatusChangeEntry, err error) {
	s := run.server
	var issue model.Issue
	if err == nil {
		issue, err = run.namedIssue()
	}
	if err == nil {
		err = run.finish(issue)
	}
	if !errors.Is(err, core.ErrRequestKeyTakenOver) {
		run.sweep()
	}
	changed := []core.StatusChangeEntry{}
	if run.resumed != nil {
		changed = append(changed, run.resumed.Changed...)
	}
	changed = append(changed, ran...)
	if err != nil {
		s.writeStatusChangeRefusal(w, r, err, changed)
		return
	}
	s.writeStatusChangeAnswer(w, r, core.StatusChangeAnswer{Issue: issue, Changed: changed})
}

func (run *statusChangeRun) namedIssue() (model.Issue, error) {
	if run.namedRan {
		return run.named.Issue, nil
	}
	if run.resumed != nil {
		for _, entry := range run.resumed.Changed {
			if entry.Key == run.key && entry.Issue != nil {
				return *entry.Issue, nil
			}
		}
	}
	return model.Issue{}, fmt.Errorf("the status change of %s ran no step of it, and its recovery point holds no entry of that step with its issue", run.key)
}

func (run *statusChangeRun) sweep() {
	s := run.server
	switch {
	case run.named.Closed:
		s.SweepClosedIssueAsks(run.outliving, run.key, run.named.Withdrawn, run.writer.Actor)
	case run.resumed.Closes(run.key):
		withdrawn := make([]asks.Ask, 0, len(run.resumed.Withdrawn))
		for _, id := range run.resumed.Withdrawn {
			withdrawn = append(withdrawn, asks.Ask{ID: id})
		}
		s.SweepClosedIssueAsks(run.outliving, run.key, withdrawn, run.writer.Actor)
	}
}

func movesLeftOutLine(count int) string {
	return fmt.Sprintf("- and %d more, each with a comment of its own", count)
}

func (run *statusChangeRun) because(named string, options ...string) string {
	return fmt.Sprintf("because %s's status change of %s passed `%s`. %s",
		run.callerName, named, strings.Join(options, "` and `"), core.StatusChangeRuleSentence)
}

func (run *statusChangeRun) namedComment() string {
	var moves []core.StatusChangeMove
	if run.resumed != nil {
		moves = append(moves, run.resumed.Moved...)
	}
	moves = append(moves, run.moved...)
	if len(moves) == 0 {
		return ""
	}
	var options []string
	for _, move := range moves {
		if !slices.Contains(options, move.Option) {
			options = append(options, move.Option)
		}
	}
	room := text.Units16("\n" + movesLeftOutLine(len(moves)))
	var lines strings.Builder
	units, left := 0, 0
	for index, move := range moves {
		line := "\n" + move.Line(run.key)
		bound := contracts.DispatchBlockUnits
		if index < len(moves)-1 {
			bound -= room
		}
		if units += text.Units16(line); units > bound {
			left = len(moves) - index
			break
		}
		lines.WriteString(line)
	}
	if left > 0 {
		lines.WriteString("\n" + movesLeftOutLine(left))
	}
	return "Dispatch changed the issues below, " + run.because(run.key, options...) + "\n" + lines.String()
}

func (run *statusChangeRun) finish(issue model.Issue) error {
	_, err := docs.UnderTransactionSchema(run.outliving, func(ctx context.Context) (struct{}, error) {
		return struct{}{}, run.finishUnderSchema(ctx, issue)
	})
	return err
}

func (run *statusChangeRun) finishUnderSchema(ctx context.Context, issue model.Issue) error {
	s := run.server
	body := run.namedComment()
	if body == "" && !run.pointed {
		return nil
	}
	tx, err := s.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if body == "" {
		if err := markStatusChangeFinished(ctx, tx, issue); err != nil {
			return err
		}
		return tx.Commit(ctx)
	}
	writes := writequeue.New(tx, writequeue.Hooks{})
	if err := core.LockPatchOwners(ctx, tx, run.key); err != nil {
		return err
	}
	commented, stored, err := s.QueueIssueComment(ctx, tx, writes, core.IssueOwner(run.key), core.ParentStatusRuleActor, body)
	if err != nil {
		return err
	}
	if run.pointed {
		if err := markStatusChangeFinished(ctx, tx, issue); err != nil {
			return err
		}
	}
	if err := writes.Commit(ctx); err != nil {
		return err
	}
	s.Publish(ctx, core.AppendedEvents(commented)...)
	s.StoreBodyDisplayTrees(ctx, run.key, stored)
	return nil
}

func (run *statusChangeRun) call(step core.StatusChangeStep, fence *core.IssueWriteFence, claim *core.RequestKeyClaim) core.IssueWriteCall {
	call := core.IssueWriteCall{
		Writer:      run.writer,
		Key:         step.Key,
		CloseRead:   run.settledRead(step.Key),
		Outliving:   run.outliving,
		AdviceRoute: run.adviceRoute,
		Step: &core.IssueWriteCallStep{
			Named: run.key, Fence: fence, Claim: claim, SweepsLater: step.Key == run.key,
		},
	}
	if step.Reparent {
		call.UnlinkFrom(run.key)
	} else {
		status := *step.StatusAfter
		call.Fields.Status = &status
	}
	if step.Option == "" {
		return call
	}
	call.Comment = &core.IssueComment{Author: core.ParentStatusRuleActor}
	named := core.IssueBelowForComment(core.LegionProjectOf(step.Key), run.key)
	status := run.change.Status
	because := run.because(named, step.Option)
	call.Step.Moved = func(before model.Issue) core.StatusChangeMove {
		move := core.StatusChangeMove{Key: step.Key, Option: step.Option}
		if !step.Reparent {
			move.From, move.To = before.Status, *step.StatusAfter
		}
		return move
	}
	switch step.Option {
	case core.OptionIncludeChildren:
		call.Step.Leaves = func(_ context.Context, _ core.Queryer, before model.Issue) (bool, error) {
			return core.StatusGroup(before.Status) == core.GroupDone || core.StatusGroup(before.Status) == core.StatusGroup(status), nil
		}
		call.Comment.Words = func(before model.Issue) string {
			return fmt.Sprintf("Dispatch moved this issue from `%s` to `%s` with %s, %s", before.Status, status, named, because)
		}
	case core.OptionUnlinkChildren:
		call.Comment.Words = func(model.Issue) string {
			return fmt.Sprintf("Dispatch removed this issue from %s, %s", named, because)
		}
	}
	return call
}

func (run *statusChangeRun) settledRead(key string) *core.CloseCheckRead {
	if !run.settled[key] {
		return nil
	}
	return run.closeReads[key]
}

func statusChangeCallerName(actor model.Actor) string {
	switch {
	case actor.Kind == "user":
		return actor.ID
	case actor.Owner != nil:
		return *actor.Owner
	case actor.Service != nil:
		return *actor.Service
	case actor.Proven:
		return actor.ID
	}
	return claimedSessionName(actor.ID)
}

const claimedSessionNameMax = 64

func claimedSessionName(id string) string {
	quoted := strings.TrimSpace(strings.Map(func(r rune) rune {
		if r == '`' || unicode.In(r, unicode.Cc, unicode.Cf, unicode.Zl, unicode.Zp, unicode.Variation_Selector, unicode.Other_Default_Ignorable_Code_Point) {
			return -1
		}
		return r
	}, id))
	quoted = strings.TrimSpace(text.HeadRunes(quoted, claimedSessionNameMax))
	if quoted == "" {
		return "a session"
	}
	return "`" + quoted + "`"
}
