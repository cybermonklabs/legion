package mergebot

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

type unitState int

const (
	unitOpen unitState = iota
	unitLanded
	unitStopped
	unitPartial
)

func (l *landing) landed(ctx context.Context, merges []MergeAction, unit []Member, mainAt string) (unitState, string, []PullRequestState, error) {
	if a, confirmed := confirmedIn(merges, unit); confirmed {
		return unitLanded, a.top().Commit, nil, nil
	}
	var journal MergeAction
	if i := slices.IndexFunc(merges, func(a MergeAction) bool { return a.of(unit) && !a.settled() }); i >= 0 {
		journal = merges[i]
		journal.Layers = slices.Clone(journal.Layers)
	}
	pulls, layers := make([]PullRequestState, len(unit)), make([]MergeLayer, len(unit))
	for i, m := range unit {
		pull, err := l.reads.PullRequest(ctx, l.s.Repo, m.Number)
		if err != nil {
			return unitOpen, "", nil, err
		}
		if journal.ID != 0 {
			if err := recordLayerMerge(ctx, l.store, journal.ID, journal.Layers, &journal.Layers[i], pull); err != nil {
				return unitOpen, "", nil, err
			}
		}
		pulls[i] = pull
		layers[i] = MergeLayer{Number: m.Number, Head: m.Head, Commit: pull.MergeCommit, LandedAt: pull.MergedAt}
	}
	firstMerged := slices.IndexFunc(pulls, func(p PullRequestState) bool { return p.Merged })
	if firstMerged < 0 {
		return unitOpen, "", pulls, nil
	}
	parent, action := mergeParent(merges, unit, mainAt)
	if action.mergedOutside() {
		return unitStopped, "", nil, l.fail(ctx, action.Refused)
	}
	for i, m := range unit {
		if pulls[i].Merged && (pulls[i].Head != m.Head || pulls[i].MergeCommit == "") {
			return unitStopped, "", nil, memberLeft(l.leaveNotReady(ctx, m, pulls[i].Head, fmt.Sprintf("#%d merged outside the landing, or at another head than %s", m.Number, m.Head), []int{}))
		}
	}
	run, commits, reason, err := l.ownMerge(ctx, unit, pulls, layers)
	if err != nil {
		return unitOpen, "", nil, err
	}
	if reason != "" {
		named := []int{}
		for _, m := range unit {
			if m.Number != unit[firstMerged].Number {
				named = append(named, m.Number)
			}
		}
		if err := l.leaveNotReady(ctx, unit[firstMerged], pulls[firstMerged].Head, reason, named); err != nil {
			return unitOpen, "", nil, err
		}
		return unitStopped, "", nil, l.fail(ctx, reason)
	}
	directTrailers := action.requiresDirectTrailers(merges)
	kind, reason, err := foreignMerge(ctx, l.s, action, layers, commits, directTrailers, func(context.Context) (PullRequestState, string, error) {
		return pulls[0], l.branch, nil
	})
	if err != nil {
		return unitOpen, "", nil, err
	}
	if reason != "" {
		switch {
		case l.s.Verdict == StagingLands && action.ID == 0:
			if err := l.store.IntendRefusedMerge(ctx, l.s.Repo, l.s.ID, unit, parent, kind, "unconfirmed merge: "+reason); err != nil {
				return unitOpen, "", nil, err
			}
		case directTrailers && !action.settled() && action.Refused == "":
			if err := l.store.RefuseMerge(ctx, action.ID, kind, "unconfirmed merge: "+reason); err != nil {
				return unitOpen, "", nil, err
			}
		}
		return unitStopped, "", nil, l.fail(ctx, reason)
	}
	if run < len(unit) {
		return unitPartial, layers[run-1].Commit, nil, nil
	}
	id, found, err := l.journalled(ctx, merges, unit, parent)
	if err != nil {
		return unitOpen, "", nil, err
	}
	bindLayerCommits(layers, commits)
	if err := l.store.ConfirmMerge(ctx, id, layers, found); err != nil {
		return unitOpen, "", nil, err
	}
	return unitLanded, layers[len(layers)-1].Commit, nil, nil
}

func (a MergeAction) directReply() string {
	if len(a.Layers) == 1 {
		return a.Layers[0].DirectReply
	}
	return ""
}

func (a MergeAction) directPending() bool {
	return len(a.Layers) == 1 && a.Layers[0].DirectPending
}

func (a MergeAction) requiresDirectTrailers(history []MergeAction) bool {
	if a.directReply() != "" || a.directPending() {
		return true
	}
	if len(a.Layers) != 1 {
		return false
	}
	layer := a.Layers[0]
	return slices.ContainsFunc(history, func(other MergeAction) bool {
		return other.Staging == a.Staging && other.ConfirmedAt.IsZero() && len(other.Layers) == 1 &&
			other.Layers[0].Number == layer.Number && other.Layers[0].Head == layer.Head &&
			(other.directReply() != "" || other.directPending())
	})
}

func recoveredLandTrailers(ctx context.Context, s Staging, action MergeAction, layers []MergeLayer, commits []Commit, directTrailers bool) (string, error) {
	reply := action.directReply()
	if reply != "" && layers[0].Commit != reply {
		return fmt.Sprintf("#%d's observed squash %s does not match the direct merge reply %s", layers[0].Number, layers[0].Commit, reply), nil
	}
	return invalidLandTrailers(ctx, s, layers, commits, action.ID != 0 && !directTrailers)
}

func confirmedIn(merges []MergeAction, unit []Member) (MergeAction, bool) {
	i := slices.IndexFunc(merges, func(a MergeAction) bool { return a.of(unit) && !a.ConfirmedAt.IsZero() })
	if i < 0 {
		return MergeAction{}, false
	}
	return merges[i], true
}

func invalidLandTrailers(ctx context.Context, s Staging, layers []MergeLayer, commits []Commit, allowMissing bool) (string, error) {
	run := landRun(s)
	members := make([]Member, len(layers))
	for i, layer := range layers {
		members[i] = Member{Number: layer.Number, Head: layer.Head}
	}
	for i, commit := range commits {
		layer := layers[i]
		ok, err := hasLandTrailers(ctx, commit.Message, run, allowMissing, members...)
		if err != nil {
			return "", fmt.Errorf("read Train trailers from #%d's squash %s: %w", layer.Number, layer.Commit, err)
		}
		if !ok {
			return fmt.Sprintf("#%d's squash %s has invalid Train-Run or Train-Member trailers for run %s", layer.Number, layer.Commit, run), nil
		}
	}
	return "", nil
}

func (l *landing) ownMerge(ctx context.Context, unit []Member, pulls []PullRequestState, layers []MergeLayer) (int, []Commit, string, error) {
	run := 0
	for run < len(unit) && pulls[run].Merged {
		run++
	}
	for i, m := range unit {
		if pulls[i].Merged && i >= run {
			return 0, nil, fmt.Sprintf("#%d merged above a layer of its stack that did not merge", m.Number), nil
		}
	}
	commits, reason, err := readChain(ctx, l.reads, l.s.Repo, layers[:run])
	if err != nil || reason != "" {
		return 0, nil, reason, err
	}
	return run, commits, "", nil
}

func bindLayerCommits(layers []MergeLayer, commits []Commit) {
	for i, commit := range commits {
		bindLayerCommit(&layers[i], commit)
	}
}

func bindLayerCommit(layer *MergeLayer, commit Commit) {
	layer.Tree = commit.Tree
	if len(commit.Parents) == 1 {
		layer.Parent = commit.Parents[0]
	}
}

func mergeParent(merges []MergeAction, unit []Member, mainAt string) (string, MergeAction) {
	for i := len(merges) - 1; i >= 0; i-- {
		if a := merges[i]; a.of(unit) && a.Main != "" {
			return a.Main, a
		}
	}
	return mainAt, MergeAction{}
}

func readChain(ctx context.Context, reads LandReads, repo string, layers []MergeLayer) ([]Commit, string, error) {
	commits := make([]Commit, 0, len(layers))
	parent := ""
	for _, layer := range layers {
		read, reason, err := squashOn(ctx, reads, repo, parent, layer.Number, layer.Commit)
		if err != nil || reason != "" {
			return nil, reason, err
		}
		commits = append(commits, read)
		parent = layer.Commit
	}
	return commits, "", nil
}

func squashOn(ctx context.Context, reads LandReads, repo, parent string, number int, commit string) (Commit, string, error) {
	read, err := reads.Commit(ctx, repo, commit)
	if err != nil {
		return Commit{}, "", err
	}
	if len(read.Parents) != 1 || parent != "" && read.Parents[0] != parent {
		return read, fmt.Sprintf("#%d's merge %s is not one commit on %s", number, commit, cmp.Or(parent, "one parent")), nil
	}
	if read.Tree == "" {
		return read, fmt.Sprintf("#%d's merge %s has no readable tree", number, commit), nil
	}
	return read, "", nil
}

func mergedElsewhere(number int, pull PullRequestState, branch string) string {
	if pull.Base == branch {
		return ""
	}
	return fmt.Sprintf("#%d merged into %s, not %s", number, cmp.Or(pull.Base, "an unread branch"), branch)
}

type mergeBase func(context.Context) (PullRequestState, string, error)

var errBranchUnread = errors.New("the merge bot has not read the default branch")

type trailersUnread struct{ err error }

func (e trailersUnread) Error() string { return e.err.Error() }

func (e trailersUnread) Unwrap() error { return e.err }

func foreignMerge(ctx context.Context, s Staging, action MergeAction, layers []MergeLayer, commits []Commit, directTrailers bool, base mergeBase) (string, string, error) {
	pull, branch, err := base(ctx)
	if err != nil {
		return "", "", err
	}
	if reason := mergedElsewhere(layers[0].Number, pull, branch); reason != "" {
		return RefusedAnotherBranch, reason, nil
	}
	reason, err := recoveredLandTrailers(ctx, s, action, layers, commits, directTrailers)
	if err != nil {
		return "", "", trailersUnread{err}
	}
	if reason != "" {
		return RefusedMergedOutside, reason, nil
	}
	return "", "", nil
}

func (l *landing) pullBase(number int) mergeBase {
	return func(ctx context.Context) (PullRequestState, string, error) {
		pull, err := l.reads.PullRequest(ctx, l.s.Repo, number)
		return pull, l.branch, err
	}
}

func (b *Bot) defaultBranchBase(reads LandReads, repo string, number int) mergeBase {
	return func(ctx context.Context) (PullRequestState, string, error) {
		seen, judged := b.latest[repo]
		if !judged || seen.snapshot.DefaultBranch == "" {
			return PullRequestState{}, "", errBranchUnread
		}
		pull, err := reads.PullRequest(ctx, repo, number)
		return pull, seen.snapshot.DefaultBranch, err
	}
}

func (l *landing) journalled(ctx context.Context, merges []MergeAction, unit []Member, parent string) (int64, bool, error) {
	if i := slices.IndexFunc(merges, func(a MergeAction) bool { return a.of(unit) && !a.settled() }); i >= 0 {
		a := merges[i]
		return a.ID, a.directReply() == "" && (a.Request == "" || !l.merged[a.Request]), nil
	}
	id, err := l.store.IntendMerge(ctx, l.s.Repo, l.s.ID, unit, parent)
	return id, true, err
}

func hasLandTrailers(ctx context.Context, message, run string, allowMissing bool, members ...Member) (bool, error) {
	out, err := conflicts.GitCommand{
		Env:    []string{"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "LC_ALL=C"},
		Config: []string{"--git-dir=/dev/null"},
		Stdin:  []byte(message),
	}.Run(ctx, "interpret-trailers", "--parse", "--no-divider")
	if err != nil {
		return false, err
	}
	var train []string
	for line := range strings.SplitSeq(string(out), "\n") {
		key, value, _ := strings.Cut(line, ":")
		switch key := strings.ToLower(key); key {
		case "train-run":
			train = append(train, "Train-Run:"+value)
		case "train-member":
			train = append(train, "Train-Member:"+value)
		default:
			if strings.HasPrefix(key, "train-") {
				return false, nil
			}
		}
	}
	if len(train) == 0 {
		return allowMissing, nil
	}
	return strings.Join(train, "\n") == landTrailers(run, members), nil
}

func (l *landing) recoverFinishedLanding(ctx context.Context) (bool, error) {
	merges, err := l.store.Merges(ctx, l.s.Repo, l.s.ID)
	if err != nil {
		return false, err
	}
	members, err := l.landingMembers(ctx)
	if err != nil {
		return false, err
	}
	units := StagingUnits(members)
	if len(units) == 0 {
		return false, nil
	}
	landed := ""
	for i, unit := range units {
		if action, confirmed := confirmedIn(merges, unit); confirmed {
			landed = action.top().Tree
			continue
		}
		if i != len(units)-1 {
			return false, nil
		}
		at := slices.IndexFunc(merges, func(a MergeAction) bool {
			return a.of(unit) && a.Action == MergeSuccessPosted && a.Refused == ""
		})
		if at < 0 {
			return false, nil
		}
		action := merges[at]
		layers, unmerged, err := layerMerges(ctx, l.store, l.reads, l.s.Repo, action)
		if err != nil || len(unmerged) != 0 {
			return false, err
		}
		commits, reason, err := readChain(ctx, l.reads, l.s.Repo, layers)
		if err != nil || reason != "" {
			return false, err
		}
		_, reason, err = foreignMerge(ctx, l.s, action, layers, commits, action.requiresDirectTrailers(merges), l.pullBase(layers[0].Number))
		if err != nil {
			return false, err
		}
		if reason != "" {
			return true, l.fail(ctx, reason)
		}
		bindLayerCommits(layers, commits)
		if err := l.store.ConfirmMerge(ctx, action.ID, layers, action.directReply() == ""); err != nil {
			return false, err
		}
		landed = layers[len(layers)-1].Tree
	}
	finished, err := l.store.FinishLanding(ctx, l.s.Repo, l.s.ID)
	if err == nil && finished && landed != l.s.Tree {
		l.b.log().Info("dispatch: merge bot: main's tree after the group's last merge is not the tested tree",
			"repo", l.s.Repo, "staging", l.s.ID, "tree", landed, "tested_tree", l.s.Tree)
	}
	return finished, err
}
