package mergebot

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/weeklyred"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

const WeeklyRedCheck = checknames.WeeklyRedCheck
const weeklyReadInterval = time.Minute

type WeeklyRedStore interface {
	WeeklyState(context.Context, string) (weeklyred.State, error)
	SaveWeeklyState(context.Context, string, int64, weeklyred.State) (bool, error)
}

type WeeklyRedStatus struct {
	Repo                 string
	Version              int64
	Unresolved           int
	WouldHold, Enforcing bool
	Reason               string
}

type WeeklyRedGate struct {
	Store        WeeklyRedStore
	ReadRecords  func(context.Context, map[string]time.Time) ([]weeklyred.Record, error)
	ReadFix      weeklyred.ReadFix
	Enforce      bool
	MaxAge       time.Duration
	Report       func(WeeklyRedStatus)
	Publish      func(context.Context, string, githubapp.CheckRunPost) (int64, error)
	CheckBudget  func(context.Context, int) (bool, error)
	published    map[string]string
	observeAfter time.Time
}

type weeklyDecision struct {
	gate   *WeeklyRedGate
	state  weeklyred.State
	permit weeklyred.Permit
}

// Admission and receipt publication share the merge-window lease. A durable
// reservation keeps both ordered while a GitHub write can still take effect.
func (l *landing) weeklyAdmission(ctx context.Context, branch, base string, unit []Member, stack bool) (weeklyDecision, bool) {
	repo := l.s.Repo
	gate := l.b.WeeklyRed[repo]
	if gate == nil {
		return weeklyDecision{}, true
	}
	state, err := gate.Store.WeeklyState(ctx, repo)
	if err == nil {
		err = gate.resolve(ctx, l.store, l.reads, repo, &state, branch)
	}
	if err == nil && gate.Enforce {
		err = currentWeeklyBase(ctx, l.reads, repo, branch, base)
	}
	now := l.b.now()
	if err == nil {
		err = gate.refresh(ctx, repo, &state, now, true)
	}
	candidate := weeklyred.Candidate{Repo: repo, Base: base}
	if err == nil && len(state.Reds) != 0 && state.Current(now, gate.MaxAge) == nil {
		switch {
		case stack:
			err = errors.New("weekly failures require evidence for every independently mergeable stack prefix")
		case gate.ReadFix != nil:
			candidate.Tree, err = l.weeklyCandidateTree(ctx, unit[len(unit)-1])
		}
	}
	var permit weeklyred.Permit
	if err == nil {
		permit, err = weeklyred.Admit(ctx, state, candidate, now, gate.MaxAge, gate.ReadFix)
	}
	if err == nil && gate.Enforce && stack {
		posts := 2 * len(unit)
		room := posts <= mergewindow.PostsPerMinute
		if room && gate.CheckBudget != nil {
			room, err = gate.CheckBudget(ctx, posts)
		}
		if err == nil && !room {
			err = fmt.Errorf("stack needs %d success posts before submission and the shared check-write budget cannot fit them", posts)
		}
	}
	if err == nil && len(permit.Fixes) > 0 {
		err = currentWeeklyBase(ctx, l.reads, repo, branch, base)
		if err == nil {
			err = gate.refreshPermit(ctx, repo, &state, permit, l.b.now())
		}
	}
	gate.report(l.b, repo, state, err)
	if err != nil {
		return weeklyDecision{}, !gate.Enforce
	}
	return weeklyDecision{gate: gate, state: state, permit: permit}, true
}

func (g *WeeklyRedGate) report(b *Bot, repo string, state weeklyred.State, err error) {
	status := WeeklyRedStatus{Repo: repo, Version: state.Version, Unresolved: len(state.Reds), WouldHold: err != nil, Enforcing: g.Enforce}
	if err != nil {
		status.Reason = err.Error()
	}
	if g.Report != nil {
		g.Report(status)
	}
	b.log().Info("dispatch: merge bot: weekly red admission",
		"repo", status.Repo, "version", status.Version, "unresolved", status.Unresolved,
		"would_hold", status.WouldHold, "enforcing", status.Enforcing, "reason", status.Reason)
}

func (l *landing) weeklyCandidateTree(ctx context.Context, top Member) (string, error) {
	idx := slices.IndexFunc(l.s.Members, func(member Member) bool { return member.Number == top.Number && member.Head == top.Head })
	if idx < 0 || idx >= len(l.s.Commits) || l.s.Commits[idx] == "" {
		return "", errors.New("the unit has no staged commit")
	}
	sha := l.s.Commits[idx]
	if sha == l.s.SHA && l.s.Tree != "" {
		return l.s.Tree, nil
	}
	commit, err := l.reads.Commit(ctx, l.s.Repo, sha)
	return commit.Tree, err
}

func currentWeeklyBase(ctx context.Context, reads LandReads, repo, branch, base string) error {
	head, err := reads.BranchHead(ctx, repo, branch)
	if err == nil && head != base {
		err = errors.New("the base changed before weekly admission")
	}
	return err
}

func (g *WeeklyRedGate) refresh(ctx context.Context, repo string, state *weeklyred.State, now time.Time, finalAdmission bool) error {
	if g.ReadRecords == nil || !finalAdmission && now.Before(state.Checked.Add(weeklyReadInterval)) {
		return nil
	}
	oldVersion := state.Version
	seen := maps.Clone(state.Seen)
	if seen == nil {
		seen = make(map[string]time.Time)
	}
	for _, record := range state.Queued {
		seen[record.ID] = record.Created
	}
	records, err := g.ReadRecords(ctx, seen)
	problem := ""
	if err != nil {
		problem = err.Error()
	}
	if state.Pending != nil {
		state.Queued = append(state.Queued, records...)
		state.QueuedProblem = &problem
	} else {
		g.applyReceipts(state, records, problem)
	}
	state.Checked = now
	return saveWeekly(ctx, g.Store, repo, oldVersion, *state)
}

func (g *WeeklyRedGate) refreshPermit(ctx context.Context, repo string, state *weeklyred.State, permit weeklyred.Permit, now time.Time) error {
	// Recheck the source after the proof read. The lease orders accepted evidence
	// with the reservation. An upload after this scan belongs to the next decision.
	if err := g.refresh(ctx, repo, state, now, true); err != nil {
		return err
	}
	if state.Version != permit.Version {
		return errors.New("weekly evidence changed before reservation")
	}
	return state.Current(now, g.MaxAge)
}

func (g *WeeklyRedGate) applyReceipts(state *weeklyred.State, records []weeklyred.Record, problem string) {
	for _, record := range records {
		state.Apply(record)
	}
	if state.Problem != problem {
		state.Problem = problem
		state.Version++
	}
}

func (l *landing) reserveWeekly(ctx context.Context, decision weeklyDecision, id int64, unit []Member, stack bool) error {
	gate := decision.gate
	if gate == nil || !gate.Enforce && len(decision.permit.Fixes) == 0 {
		return nil
	}
	state := decision.state
	pending := weeklyred.Submission{Permit: decision.permit, MergeID: id, Staging: l.s.ID.String(), Stack: stack}
	if gate.Enforce {
		for _, member := range unit {
			pending.Heads = append(pending.Heads, member.Head)
		}
	}
	if err := gate.reserve(ctx, l.s.Repo, &state, pending); err != nil {
		gate.report(l.b, l.s.Repo, state, err)
		if gate.Enforce {
			return err
		}
	}
	return nil
}

func (g *WeeklyRedGate) reserve(ctx context.Context, repo string, state *weeklyred.State, pending weeklyred.Submission) error {
	pending.StatusID = uuid.NewString()
	state.Pending = &pending
	if err := saveWeekly(ctx, g.Store, repo, state.Version, *state); err != nil {
		return err
	}
	if g.Publish == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, landUnitBudget)
	defer cancel()
	for _, head := range pending.Heads {
		pending.Posting = head
		pending.PostingAt = time.Now()
		if err := saveWeekly(ctx, g.Store, repo, state.Version, *state); err != nil {
			return err
		}
		post := weeklyCheck(head, pending.StatusID, "success", "This head has the current weekly admission reservation")
		if _, err := g.Publish(githubrate.WithCaller(ctx, GitHubCaller), repo, post); err != nil {
			var notSent *CheckPostNotSent
			if errors.Is(err, ErrCheckWriteBudget) || errors.As(err, &notSent) {
				pending.Posting = ""
				return errors.Join(err, saveWeekly(ctx, g.Store, repo, state.Version, *state))
			}
			return err
		}
		pending.Posting = ""
		if err := saveWeekly(ctx, g.Store, repo, state.Version, *state); err != nil {
			return err
		}
	}
	return nil
}

func (g *WeeklyRedGate) publish(ctx context.Context, repo string, heads []string, summary string) error {
	if g.Publish == nil {
		return nil
	}
	for _, head := range heads {
		post := weeklyCheck(head, "", "failure", summary)
		if _, err := g.Publish(githubrate.WithCaller(ctx, GitHubCaller), repo, post); err != nil {
			return err
		}
	}
	return nil
}

func weeklyCheck(head, id, conclusion, summary string) githubapp.CheckRunPost {
	return githubapp.CheckRunPost{Name: WeeklyRedCheck, HeadSHA: head, ExternalID: id, Conclusion: conclusion, Title: "Weekly test failures", Summary: summary}
}

func saveWeekly(ctx context.Context, store WeeklyRedStore, repo string, version int64, state weeklyred.State) error {
	saved, err := store.SaveWeeklyState(ctx, repo, version, state)
	if err != nil {
		return err
	}
	if !saved {
		return errors.New("the unresolved weekly version changed before the write")
	}
	return nil
}

func (g *WeeklyRedGate) release(ctx context.Context, repo string, state *weeklyred.State, version int64) error {
	for state.Pending.Revoked < len(state.Pending.Heads) {
		head := state.Pending.Heads[state.Pending.Revoked]
		if err := g.publish(ctx, repo, []string{head}, "This head has no current weekly admission reservation"); err != nil {
			return err
		}
		state.Pending.Revoked++
		if err := saveWeekly(ctx, g.Store, repo, version, *state); err != nil {
			return err
		}
		version = state.Version
	}
	state.Pending = nil
	if state.QueuedProblem != nil {
		g.applyReceipts(state, state.Queued, *state.QueuedProblem)
		state.Queued, state.QueuedProblem = nil, nil
	}
	return saveWeekly(ctx, g.Store, repo, version, *state)
}

func (g *WeeklyRedGate) resolve(ctx context.Context, store LandStore, reads LandReads, repo string, state *weeklyred.State, branch string) error {
	pending := state.Pending
	if pending == nil {
		return nil
	}
	if pending.Posting != "" {
		post := weeklyCheck(pending.Posting, pending.StatusID, "success", "")
		id, err := reads.CheckRunForPost(githubrate.WithCaller(ctx, GitHubCaller), repo, post)
		if err != nil {
			return err
		}
		if id == 0 && (pending.PostingAt.IsZero() || time.Now().Before(pending.PostingAt.Add(mergewindow.CheckCreateSettledAfter))) {
			return errors.New("the weekly success post may still reach GitHub")
		}
	}
	if pending.External != nil {
		return g.resolveExternal(ctx, store, reads, repo, state)
	}
	staging, err := uuid.Parse(pending.Staging)
	if err != nil {
		return fmt.Errorf("unreadable weekly merge journal reference: %w", err)
	}
	merges, err := store.Merges(ctx, repo, staging)
	if err != nil {
		return err
	}
	mergeIndex := slices.IndexFunc(merges, func(a MergeAction) bool { return a.ID == pending.MergeID })
	if mergeIndex < 0 {
		return errors.New("weekly submission is missing its merge journal")
	}
	a := merges[mergeIndex]
	if !a.settled() {
		return fmt.Errorf("weekly submission %d may still write the base", a.ID)
	}
	if !pending.Stack && a.ConfirmedAt.IsZero() && !a.PostedAt.IsZero() && a.RefusedKind == "" {
		if len(a.Layers) != 1 {
			return errors.New("the weekly squash journal does not identify one pull request")
		}
		member := a.Layers[0]
		return g.resolveSquash(ctx, store, reads, repo, state, weeklyred.ExternalWrite{
			Number: member.Number, Head: member.Head, Branch: branch, SentUntil: a.PostedAt.Add(landUnitBudget),
		})
	}
	version := state.Version
	if !a.ConfirmedAt.IsZero() && len(pending.Permit.Fixes) != 0 {
		if err := clearVerifiedWeekly(ctx, reads, state, branch, a.Layers); err != nil {
			return err
		}
	}
	if a.StackCall || a.Request != "" {
		state.Checked = time.Time{}
	}
	return g.release(ctx, repo, state, version)
}

func clearVerifiedWeekly(ctx context.Context, reads LandReads, state *weeklyred.State, branch string, layers []MergeLayer) error {
	permit := state.Pending.Permit
	commits, reason, err := readChain(ctx, reads, permit.Repo, permit.Base, layers)
	if err != nil {
		return err
	}
	head, err := reads.BranchHead(ctx, permit.Repo, branch)
	if err != nil {
		return err
	}
	if reason == "" && len(commits) > 0 && commits[len(commits)-1].Tree == permit.Tree && head == layers[len(layers)-1].Commit {
		state.Clear(permit.Version, permit.Fixes)
	}
	return nil
}

func (l *landing) weeklyConfirmed(ctx context.Context, branch string) {
	gate := l.b.WeeklyRed[l.s.Repo]
	if gate == nil {
		return
	}
	state, err := gate.Store.WeeklyState(ctx, l.s.Repo)
	if err == nil {
		err = gate.resolve(ctx, l.store, l.reads, l.s.Repo, &state, branch)
	}
	if err != nil {
		gate.report(l.b, l.s.Repo, state, err)
	}
}
