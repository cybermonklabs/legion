package api

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"unicode"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

const statusChangeRoute = "POST /api/v1/issues/{key}/status-change"

const (
	optionIncludeChildren = "include_children"
	optionUnlinkChildren  = "unlink_children"
)

const statusChangeRuleSentence = "Dispatch keeps a parent's status in line with its children's: a closed issue has no open " +
	"issue below it."

type statusChangeInput struct {
	Status          string       `json:"status" required:"true"`
	IncludeChildren bool         `json:"include_children,omitempty"`
	UnlinkChildren  bool         `json:"unlink_children,omitempty"`
	IncludeParent   bool         `json:"include_parent,omitempty"`
	DryRun          bool         `json:"dry_run,omitempty"`
	ExpectedSeq     *int64       `json:"expected_sequence"`
	Actor           *model.Actor `json:"actor"`
}

type statusChangeAnswer struct {
	Issue   model.Issue         `json:"issue"`
	Changed []statusChangeEntry `json:"changed"`
}

type statusChangeEntry struct {
	Key             string       `json:"key"`
	Status          string       `json:"status"`
	Parent          *string      `json:"parent"`
	PreviousLastSeq int          `json:"previous_last_seq"`
	Issue           *model.Issue `json:"issue,omitempty"`
}

func answeredStatusChangeEntry(issue model.Issue, previousLastSeq int) statusChangeEntry {
	return statusChangeEntry{Key: issue.Key, Status: issue.Status, Parent: issue.Parent, PreviousLastSeq: previousLastSeq, Issue: &issue}
}

// and its request key's (refuseStatusChangeKey): its code and its message, and the entries of the
type statusChangeRefusal struct {
	Code    string              `json:"code"`
	Error   string              `json:"error"`
	Changed []statusChangeEntry `json:"changed"`
}

type statusChangeConflict struct {
	Code    string                      `json:"code"`
	Error   string                      `json:"error"`
	Issues  []parentStatusConflictIssue `json:"issues"`
	Changed []statusChangeEntry         `json:"changed"`
}

type statusChange struct {
	status string
	statusChangeOptions
	dryRun      bool
	expectedSeq *int64
}

func parseStatusChange(input statusChangeInput) (statusChange, error) {
	status := strings.TrimSpace(input.Status)
	if status == "" {
		return statusChange{}, errorf(apicode.StatusChangeInput, "status is required")
	}
	if !model.IsIssueStatus(status) {
		return statusChange{}, errorf(apicode.InvalidStatus, "status is not in the Legion lifecycle")
	}
	if input.IncludeChildren && input.UnlinkChildren {
		return statusChange{}, errorf(apicode.StatusChangeInput,
			"include_children and unlink_children cannot both be set: pick what happens to the open issues under the issue")
	}
	return statusChange{
		status: status,
		statusChangeOptions: statusChangeOptions{
			includeChildren: input.IncludeChildren,
			unlinkChildren:  input.UnlinkChildren,
		},
		dryRun:      input.DryRun,
		expectedSeq: input.ExpectedSeq,
	}, nil
}

func (s *server) changeIssueStatus(w http.ResponseWriter, r *http.Request) {
	var input statusChangeInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeStatusChangeRefusal(w, r, err, []statusChangeEntry{})
		return
	}
	s.changeIssueStatusFrom(w, r, input)
}

func (s *server) changeIssueStatusFrom(w http.ResponseWriter, r *http.Request, input statusChangeInput) {
	none := []statusChangeEntry{}
	writer, err := s.requestWriter(r, input.Actor)
	if err != nil {
		s.writeStatusChangeRefusal(w, r, err, none)
		return
	}
	change, err := parseStatusChange(input)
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
		partialWriteRecipients(ctx)
	}
	run := &statusChangeRun{
		server: s, key: key, change: change, writer: writer, callerName: statusChangeCallerName(writer.actor),
		outliving: outlivingTheClient(r), resumed: resumed, pointed: resumed != nil,
		adviceRoute: routeName(r.Context()),
	}
	plan, err := s.planStatusChange(ctx, key, change, writer, resumed)
	if err == nil && plan.conflict != nil {
		err = plan.conflict
	}
	if err == nil && change.dryRun {
		WriteJSON(w, http.StatusOK, plan.dryRunAnswer())
		return
	}
	var ran []statusChangeEntry
	if err == nil {
		ran, err = run.steps(ctx, plan.steps)
	}
	run.answer(w, r, ran, err)
}

type statusChangeStep struct {
	issueWriteStep
	option  string
	lastSeq int
}

type statusChangePlan struct {
	named    model.Issue
	steps    []statusChangeStep
	reopens  []statusChangeEntry
	conflict *parentStatusConflict
}

func (plan statusChangePlan) dryRunAnswer() statusChangeAnswer {
	changed := make([]statusChangeEntry, 0, len(plan.steps)+len(plan.reopens))
	for _, step := range plan.steps {
		entry := statusChangeEntry{Key: step.key, Status: step.statusBefore, Parent: step.parentBefore, PreviousLastSeq: step.lastSeq}
		if step.statusAfter != nil {
			entry.Status = *step.statusAfter
		}
		if step.reparent {
			entry.Parent = step.parentAfter
		}
		changed = append(changed, entry)
	}
	changed = append(changed, plan.reopens...)
	return statusChangeAnswer{Issue: plan.named, Changed: changed}
}

type statusChangeRead struct {
	named       ruleIssue
	descendants []refs.IssueDescendant
}

func readStatusChange(ctx context.Context, q queryer, key string, change statusChange) (statusChangeRead, error) {
	read := statusChangeRead{named: ruleIssue{key: key}}
	if err := q.QueryRow(ctx, `select status, parent_key from issues where key = $1`, key).Scan(&read.named.status, &read.named.parent); err != nil {
		return statusChangeRead{}, err
	}
	if change.includeChildren || change.unlinkChildren {
		descendants, err := refs.IssueDescendantRows(ctx, q, key)
		if err != nil {
			return statusChangeRead{}, err
		}
		read.descendants = descendants
	}
	return read, nil
}

func (read statusChangeRead) steps(change statusChange) []statusChangeStep {
	var steps []statusChangeStep
	named := read.named.key
	if change.unlinkChildren {
		for _, child := range read.descendants {
			if child.Depth != 1 || statusGroup(child.Status) == groupDone {
				continue
			}
			steps = append(steps, statusChangeStep{option: optionUnlinkChildren, issueWriteStep: issueWriteStep{
				key: child.Key, statusBefore: child.Status, parentBefore: &named, reparent: true,
			}})
		}
	}
	var moved []statusChangeStep
	if change.includeChildren {
		for _, descendant := range read.descendants {
			if statusGroup(descendant.Status) == groupDone || statusGroup(descendant.Status) == statusGroup(change.status) {
				continue
			}
			parent := descendant.Parent
			moved = append(moved, statusChangeStep{option: optionIncludeChildren, issueWriteStep: issueWriteStep{
				key: descendant.Key, statusBefore: descendant.Status, statusAfter: &change.status, parentBefore: &parent,
			}})
		}
	}
	intoWork := statusGroup(change.status) == groupInWork
	if !intoWork {
		depths := make(map[string]int, len(read.descendants))
		for _, descendant := range read.descendants {
			depths[descendant.Key] = descendant.Depth
		}
		slices.SortStableFunc(moved, func(a, b statusChangeStep) int { return cmp.Compare(depths[b.key], depths[a.key]) })
		steps = append(steps, moved...)
	}
	steps = append(steps, statusChangeStep{issueWriteStep: issueWriteStep{
		key: named, statusBefore: read.named.status, statusAfter: &change.status, parentBefore: read.named.parent,
	}})
	if intoWork {
		steps = append(steps, moved...)
	}
	return steps
}

func (read statusChangeRead) walked() []string {
	keys := make([]string, 0, 1+len(read.descendants))
	keys = append(keys, read.named.key)
	for _, descendant := range read.descendants {
		keys = append(keys, descendant.Key)
	}
	return keys
}

func (read statusChangeRead) leftOut(hidden func(key string) bool) map[string]bool {
	out := map[string]bool{}
	for _, descendant := range read.descendants {
		if out[descendant.Parent] || hidden(descendant.Key) {
			out[descendant.Key] = true
		}
	}
	return out
}

func (s *server) planStatusChange(
	ctx context.Context, key string, change statusChange, writer issueWriter, resumed *statusChangeRecovery,
) (statusChangePlan, error) {
	pool, err := s.readyPool()
	if err != nil {
		return statusChangePlan{}, err
	}
	read, err := readStatusChange(ctx, pool, key, change)
	if err != nil {
		return statusChangePlan{}, err
	}
	for range parentLockAttempts {
		plan, moved, err := s.planStatusChangeUnderLocks(ctx, key, change, writer, read, resumed)
		if err != nil || moved == nil {
			return plan, err
		}
		read = *moved
	}
	return statusChangePlan{}, errorf(apicode.ParentContended,
		"the issues that the status change of %s writes changed at each of %d attempts while this request waited to lock them, so nothing was applied: read the issue and retry",
		key, parentLockAttempts)
}

func (s *server) planStatusChangeUnderLocks(
	ctx context.Context, key string, change statusChange, writer issueWriter, read statusChangeRead, resumed *statusChangeRecovery,
) (statusChangePlan, *statusChangeRead, error) {
	tx, err := s.begin(ctx)
	if err != nil {
		return statusChangePlan{}, nil, err
	}
	defer tx.Rollback(ctx)
	held := issueWriteLocks(read.steps(change))
	if err := lockIssueWriteOwners(ctx, tx, held); err != nil {
		return statusChangePlan{}, nil, err
	}
	// The route's pre-handler check (withinProjectScope) read the project of the issue the path
	callerProject := writer.callerProject
	var credential access.Credential
	if callerProject != "" {
		credential = listedCredential(ctx, callerProject)
		project, private, err := issueProject(ctx, tx, key)
		if err != nil {
			return statusChangePlan{}, nil, err
		}
		if project == "" || !access.CredentialCovers(credential, project, private) {
			return statusChangePlan{}, nil, outsideProjectScopeError(callerProject)
		}
	}
	named, err := s.loadIssue(ctx, tx, key)
	if err != nil {
		return statusChangePlan{}, nil, err
	}
	if change.expectedSeq != nil {
		if resumed != nil {
			if err := resumed.fence(*change.expectedSeq).refuseForeignEvents(ctx, tx, key); err != nil {
				return statusChangePlan{}, nil, err
			}
		} else if *change.expectedSeq != int64(named.LastSeq) {
			return statusChangePlan{}, nil, errIssueChanged()
		}
	}
	if named.ClosedAt != nil && change.status == "done" && !resumed.holds(key) {
		return statusChangePlan{}, nil, errorf(apicode.IssueClosed, "issue is closed")
	}
	again, err := readStatusChange(ctx, tx, key, change)
	if err != nil {
		return statusChangePlan{}, nil, err
	}
	steps := slices.DeleteFunc(again.steps(change), func(step statusChangeStep) bool { return resumed.holds(step.key) })
	if !locksHeld(held, steps) {
		return statusChangePlan{}, &again, nil
	}
	viewer, _ := viewerFrom(ctx)
	hides := viewerHidesRows(ctx)
	var keys []string
	if callerProject != "" || hides {
		keys = again.walked()
	} else {
		keys = make([]string, 0, len(steps))
		for _, step := range steps {
			keys = append(keys, step.key)
		}
	}
	rows, err := readIssueWriteRows(ctx, tx, keys)
	if err != nil {
		return statusChangePlan{}, nil, err
	}
	var leftOut map[string]bool
	if callerProject != "" || hides {
		leftOut = again.leftOut(func(key string) bool {
			row := rows[key]
			return callerProject != "" && !access.CredentialCovers(credential, row.project, row.private) ||
				hides && !slices.Contains(viewer.Sees, row.project)
		})
	}
	writes := issueWritePlan{steps: make([]issueWriteStep, 0, len(steps))}
	planned := steps[:0]
	for _, step := range steps {
		if leftOut[step.key] {
			continue
		}
		row := rows[step.key]
		step.title, step.project, step.lastSeq = row.title, row.project, row.lastSeq
		planned = append(planned, step)
		writes.steps = append(writes.steps, step.issueWriteStep)
	}
	steps = planned
	for _, write := range writes.steps {
		if _, err := s.authorizeChildStatus(ctx, tx, writer, write, nil, false); err != nil {
			return statusChangePlan{}, nil, err
		}
	}
	var holds func(string) bool
	if change.dryRun {
		holds = func(string) bool { return true }
	} else if rule := s.deps.ParentStatusRule; rule.On() {
		holds = rule.holds
	}
	conflict, err := parentStatusConflictOf(ctx, tx, writes, holds, writer.callerProject)
	if err != nil {
		return statusChangePlan{}, nil, err
	}
	var reopens []statusChangeEntry
	if rule := s.deps.ParentStatusRule; named.ClosedAt != nil && change.status != "done" && rule.On() && !resumed.holds(key) {
		var above []string
		if above, err = refs.IssueAncestors(ctx, tx, named.Key); err != nil {
			return statusChangePlan{}, nil, err
		}
		if err = rule.requireChildReopenAuthority(ctx, tx, writer, named, above); err != nil {
			return statusChangePlan{}, nil, err
		}
		if change.dryRun {
			if reopens, err = previewReopenAbove(ctx, tx, writer, rule, above); err != nil {
				return statusChangePlan{}, nil, err
			}
		}
	}
	return statusChangePlan{named: named, steps: steps, reopens: reopens, conflict: conflict}, nil, nil
}

type statusChangeRun struct {
	server      *server
	key         string
	adviceRoute string
	change      statusChange
	writer      issueWriter
	callerName  string
	outliving   context.Context
	resumed     *statusChangeRecovery
	pointed     bool
	named       issueWriteResult
	namedRan    bool
	moved       []statusChangeMove
}

func (run *statusChangeRun) steps(ctx context.Context, steps []statusChangeStep) ([]statusChangeEntry, error) {
	s := run.server
	ran := []statusChangeEntry{}
	var fence *issueWriteFence
	if run.change.expectedSeq != nil {
		fence = run.resumed.fence(*run.change.expectedSeq)
	}
	var claim *requestKeyClaim
	if held, keyed := ctx.Value(requestKeyClaimKey{}).(requestKeyClaim); keyed {
		claim = &held
	}
	for index, step := range steps {
		written, err := s.writeIssue(ctx, run.call(step, fence, claim))
		if err != nil {
			return ran, err
		}
		if step.key == run.key {
			run.named, run.namedRan = written, true
		}
		if !written.wrote {
			continue
		}
		if fence != nil {
			for _, id := range written.namedEvents {
				fence.own[id] = true
			}
		}
		ran = append(ran, answeredStatusChangeEntry(written.issue, written.previousLastSeq))
		ran = written.reopenedAbove.appendEntries(ctx, ran, run.writer.callerProject, nil)
		if written.moved != nil {
			run.moved = append(run.moved, *written.moved)
		}
		run.pointed = run.pointed || claim != nil
		if s.statusChangeAfterStep != nil {
			s.statusChangeAfterStep(ctx, index)
		}
	}
	return ran, nil
}

func (run *statusChangeRun) answer(w http.ResponseWriter, r *http.Request, ran []statusChangeEntry, err error) {
	s := run.server
	var issue model.Issue
	if err == nil {
		issue, err = run.namedIssue()
	}
	if err == nil {
		err = run.finish(issue)
	}
	if !errors.Is(err, errRequestKeyTakenOver) {
		run.sweep()
	}
	changed := []statusChangeEntry{}
	if run.resumed != nil {
		changed = append(changed, run.resumed.Changed...)
	}
	changed = append(changed, ran...)
	if err != nil {
		s.writeStatusChangeRefusal(w, r, err, changed)
		return
	}
	WriteJSON(w, http.StatusOK, statusChangeAnswer{Issue: issue, Changed: changed})
}

func (run *statusChangeRun) namedIssue() (model.Issue, error) {
	if run.namedRan {
		return run.named.issue, nil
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
	case run.named.closed:
		s.sweepClosedIssueAsks(run.outliving, run.key, run.named.withdrawn, run.writer.actor)
	case run.resumed.closes(run.key):
		withdrawn := make([]model.Ask, 0, len(run.resumed.Withdrawn))
		for _, id := range run.resumed.Withdrawn {
			withdrawn = append(withdrawn, model.Ask{ID: id})
		}
		s.sweepClosedIssueAsks(run.outliving, run.key, withdrawn, run.writer.actor)
	}
}

type statusChangeMove struct {
	Key    string `json:"key"`
	Option string `json:"option"`
	From   string `json:"from,omitempty"`
	To     string `json:"to,omitempty"`
}

func (move statusChangeMove) line(named string) string {
	key := issueBelowForComment(legionProjectOf(named), move.Key)
	if move.Option == optionUnlinkChildren {
		return fmt.Sprintf("- %s removed from %s (`%s`)", key, named, move.Option)
	}
	if key != move.Key {
		// The comment is shared by readers of the parent, not necessarily of the child.
		return fmt.Sprintf("- %s moved (`%s`)", key, move.Option)
	}
	return fmt.Sprintf("- %s moved from `%s` to `%s` (`%s`)", move.Key, move.From, move.To, move.Option)
}

func movesLeftOutLine(count int) string {
	return fmt.Sprintf("- and %d more, each with a comment of its own", count)
}

<<<<<<< d00d0711341df8d9c0551ca3261a506646c8ac75
func (run *statusChangeRun) because(options ...string) string {
||||||| 31582146
// because is the reason that each comment of a status change gives for its change: the caller, the
// issue the call names, each of options in a code span of its own, and the rule sentence. The
// comment of each step of an option gives its one option, and the comment on the named issue gives
// each option that changed an issue (namedComment).
func (run *statusChangeRun) because(options ...string) string {
=======
// because is the reason that each comment of a status change gives for its change: the caller, the
// issue the call names, each of options in a code span of its own, and the rule sentence. The
// comment of each step of an option gives its one option, and the comment on the named issue gives
// each option that changed an issue (namedComment).
func (run *statusChangeRun) because(named string, options ...string) string {
>>>>>>> f18118e6
	return fmt.Sprintf("because %s's status change of %s passed `%s`. %s",
		run.callerName, named, strings.Join(options, "` and `"), statusChangeRuleSentence)
}

func (run *statusChangeRun) namedComment() string {
	var moves []statusChangeMove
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
		line := "\n" + move.line(run.key)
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
	s, ctx := run.server, run.outliving
	body := run.namedComment()
	if body == "" && !run.pointed {
		return nil
	}
	tx, err := s.begin(ctx)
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
	_, ledger := s.deps.Docs.Join(ctx, tx)
	defer ledger.Discard()
	if err := lockPatchOwners(ctx, tx, run.key); err != nil {
		return err
	}
	commented, stored, err := s.queueIssueComment(ctx, tx, ledger, run.key, parentStatusRuleActor, body)
	if err != nil {
		return err
	}
	if run.pointed {
		if err := markStatusChangeFinished(ctx, tx, issue); err != nil {
			return err
		}
	}
	if err := ledger.Commit(ctx); err != nil {
		return err
	}
	s.publish(ctx, appendedEvents(commented)...)
	s.storeBodyDisplayTrees(ctx, run.key, stored)
	return nil
}

func (run *statusChangeRun) call(step statusChangeStep, fence *issueWriteFence, claim *requestKeyClaim) issueWriteCall {
	call := issueWriteCall{
		writer:      run.writer,
		key:         step.key,
		outliving:   run.outliving,
		adviceRoute: run.adviceRoute,
		step: &issueWriteCallStep{
			named: run.key, fence: fence, claim: claim, sweepsLater: step.key == run.key,
		},
	}
	if step.reparent {
		call.unlinkFrom(run.key)
	} else {
		status := *step.statusAfter
		call.fields.Status = &status
	}
	if step.option == "" {
		return call
	}
	call.comment = &issueComment{author: parentStatusRuleActor}
	named := issueBelowForComment(legionProjectOf(step.key), run.key)
	status := run.change.status
	because := run.because(named, step.option)
	call.step.moved = func(before model.Issue) statusChangeMove {
		move := statusChangeMove{Key: step.key, Option: step.option}
		if !step.reparent {
			move.From, move.To = before.Status, *step.statusAfter
		}
		return move
	}
	switch step.option {
	case optionIncludeChildren:
		call.step.leaves = func(_ context.Context, _ pgx.Tx, before model.Issue) (bool, error) {
			return statusGroup(before.Status) == groupDone || statusGroup(before.Status) == statusGroup(status), nil
		}
		call.comment.words = func(before model.Issue) string {
			return fmt.Sprintf("Dispatch moved this issue from `%s` to `%s` with %s, %s", before.Status, status, named, because)
		}
	case optionUnlinkChildren:
		call.comment.words = func(model.Issue) string {
			return fmt.Sprintf("Dispatch removed this issue from %s, %s", named, because)
		}
	}
	return call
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

// It shapes the handler's refusals and the keyed layer's (refuseStatusChangeKey); every other
func (s *server) writeStatusChangeRefusal(w http.ResponseWriter, r *http.Request, err error, changed []statusChangeEntry) {
	if changed == nil {
		changed = []statusChangeEntry{}
	}
	var conflict *parentStatusConflict
	if errors.As(err, &conflict) {
		code, status := refusalPair(r, apicode.ParentStatusConflict)
		body := conflict.body(code)
		WriteJSON(w, status, statusChangeConflict{Code: body.Code, Error: body.Error, Issues: body.Issues, Changed: changed})
		return
	}
	refused := &errorAnswer{outer: w, header: http.Header{}, status: http.StatusOK}
	s.writeAuthenticationError(refused, r, err)
	var body errorBody
	if decodeErr := json.Unmarshal(refused.body.Bytes(), &body); decodeErr != nil {
		s.writeStatusChangeRefusal(w, r, fmt.Errorf("read the refusal of a status change: %w", decodeErr), changed)
		return
	}
	maps.Copy(w.Header(), refused.header)
	WriteJSON(w, refused.status, statusChangeRefusal{Code: body.Code, Error: body.Error, Changed: changed})
}

// refuseStatusChangeKey is the route's keyedRoute.refuse: a refusal the request-key layer decides
func (s *server) refuseStatusChangeKey(w http.ResponseWriter, r *http.Request, err error, recovery json.RawMessage) {
	var point statusChangeRecovery
	if recovery != nil {
		if decodeErr := json.Unmarshal(recovery, &point); decodeErr != nil {
			s.writeStatusChangeRefusal(w, r, fmt.Errorf("read the recovery point of a status change: %w", decodeErr), nil)
			return
		}
	}
	s.writeStatusChangeRefusal(w, r, err, point.Changed)
}
