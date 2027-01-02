package mergebot

import (
	"cmp"
	"context"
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
	journal, pending := pendingMergeIn(merges, unit)
	if pending {
		journal.Layers = slices.Clone(journal.Layers)
	}
	pulls, layers := make([]PullRequestState, len(unit)), make([]MergeLayer, len(unit))
	merged := 0
	for i, m := range unit {
		var pull PullRequestState
		var err error
		reply := journal.directReply()
		if reply != "" {
			pull = PullRequestState{Head: m.Head, Closed: true, Merged: true, MergeCommit: cmp.Or(journal.Layers[0].Commit, reply)}
		} else {
			pull, err = l.reads.PullRequest(ctx, l.s.Repo, m.Number)
			if layer, recorded := recordedMerge(merges, m); err != nil && recorded {
				pull, err = PullRequestState{Head: m.Head, Closed: true, Merged: true, MergeCommit: layer.Commit, MergedAt: layer.LandedAt}, nil
			}
		}
		if err != nil {
			return unitOpen, "", nil, l.readFailed(m, factPullRequest, err)
		}
		if journal.ID != 0 && reply == "" {
			if err := recordLayerMerge(ctx, l.store, journal.ID, journal.Layers, &journal.Layers[i], pull); err != nil {
				return unitOpen, "", nil, err
			}
		}
		pulls[i] = pull
		layers[i] = MergeLayer{Number: m.Number, Head: m.Head, Commit: pull.MergeCommit, LandedAt: pull.MergedAt, ObservedMerged: pull.Merged}
		if pull.Merged {
			merged++
		}
	}
	if merged == 0 {
		return unitOpen, "", pulls, nil
	}
	parent, action := mergeParent(merges, unit, mainAt)
	if action.RefusedKind == RefusedMergedOutside {
		return unitStopped, "", nil, l.fail(ctx, action.Refused)
	}
	if branch, base := l.defaultBranch(), pulls[0].Base; pulls[0].Merged && branch != "" && base != "" && base != branch {
		reason := fmt.Sprintf("#%d merged into %s, outside the default branch %s", unit[0].Number, base, branch)
		if action.ID != 0 && !action.settled() {
			if err := l.store.RefuseMerge(ctx, action.ID, RefusedMergedOutside, "unconfirmed merge: "+reason); err != nil {
				return unitOpen, "", nil, err
			}
		}
		return unitStopped, "", nil, l.failFor(ctx, unit[0], pulls[0].Head, reason, nil, nil)
	}
	run, commits, reason, err := l.ownMerge(ctx, unit, pulls, layers)
	if err != nil {
		return unitOpen, "", nil, err
	}
	if reason != "" {
		named := make([]int, len(unit))
		for i, m := range unit {
			named[i] = m.Number
		}
		for i, m := range unit {
			if pulls[i].Merged {
				return unitStopped, "", nil, l.failFor(ctx, m, pulls[i].Head, reason, nil, slices.DeleteFunc(named, func(number int) bool { return number == m.Number }))
			}
		}
	}
	directTrailers := action.requiresDirectTrailers(merges)
	reason, err = recoveredLandTrailers(ctx, l.s, action, layers, commits, directTrailers)
	if err != nil {
		return unitOpen, "", nil, err
	}
	if reason != "" {
		switch {
		case l.s.Verdict == StagingLands && action.ID == 0:
			if err := l.store.IntendRefusedMerge(ctx, l.s.Repo, l.s.ID, unit, parent, "unconfirmed merge: "+reason); err != nil {
				return unitOpen, "", nil, err
			}
		case directTrailers && !action.settled() && action.Refused == "":
			if err := l.store.RefuseMerge(ctx, action.ID, RefusedMergedOutside, "unconfirmed merge: "+reason); err != nil {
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

func recordedMerge(merges []MergeAction, m Member) (MergeLayer, bool) {
	for _, a := range merges {
		for _, layer := range a.Layers {
			if layer.Number == m.Number && layer.Head == m.Head && layer.ObservedMerged && layer.Commit != "" {
				return layer, true
			}
		}
	}
	return MergeLayer{}, false
}

func confirmedIn(merges []MergeAction, unit []Member) (MergeAction, bool) {
	i := slices.IndexFunc(merges, func(a MergeAction) bool { return a.of(unit) && !a.ConfirmedAt.IsZero() })
	if i < 0 {
		return MergeAction{}, false
	}
	return merges[i], true
}

func pendingMergeIn(merges []MergeAction, unit []Member) (MergeAction, bool) {
	i := slices.IndexFunc(merges, func(a MergeAction) bool { return a.of(unit) && !a.settled() })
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
		if pulls[i].Merged && (i >= run || pulls[i].Head != m.Head || pulls[i].MergeCommit == "") {
			return 0, nil, fmt.Sprintf("#%d merged outside the landing, or at another head than %s", m.Number, m.Head), nil
		}
	}
	if branch := l.defaultBranch(); pulls[0].Base == "" || branch == "" {
		reason, err := recoveredOnBranch(ctx, l.reads, l.s.Repo, branch, layers[run-1])
		if err != nil || reason != "" {
			return 0, nil, reason, err
		}
	}
	commits, reason, err := readChain(ctx, l.reads, l.s.Repo, layers[:run])
	if err != nil || reason != "" {
		return 0, nil, reason, err
	}
	return run, commits, "", nil
}

func (l *landing) defaultBranch() string {
	return cmp.Or(l.b.latest[l.s.Repo].snapshot.DefaultBranch, l.s.HeldRulesRef)
}

func recoveredOnBranch(ctx context.Context, reads LandReads, repo, branch string, layer MergeLayer) (string, error) {
	if branch == "" {
		return "", &landWait{reason: "the default branch of the recovered squash is not known"}
	}
	tip, err := reads.BranchHead(ctx, repo, branch)
	if err != nil || tip == layer.Commit {
		return "", err
	}
	history, ok := reads.(interface {
		CommitOnBranch(context.Context, string, string, string) (bool, error)
	})
	if !ok {
		return "", fmt.Errorf("cannot read whether squash %s is in the history of %s", layer.Commit, branch)
	}
	onBranch, err := history.CommitOnBranch(ctx, repo, tip, layer.Commit)
	if err != nil || onBranch {
		return "", err
	}
	return fmt.Sprintf("#%d's squash %s is outside the default branch %s", layer.Number, layer.Commit, branch), nil
}

func bindLayerCommits(layers []MergeLayer, commits []Commit) {
	for i, commit := range commits {
		bindLayerCommit(&layers[i], commit)
	}
}

func bindLayerCommit(layer *MergeLayer, commit Commit) {
	layer.Tree = commit.Tree
	if layer.LandedAt.IsZero() {
		layer.LandedAt = commit.CommittedAt
	}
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
	if len(read.Parents) != 1 || read.Parents[0] == "" || parent != "" && read.Parents[0] != parent {
		return read, fmt.Sprintf("#%d's merge %s is not one commit on %s", number, commit, cmp.Or(parent, "one parent")), nil
	}
	if read.Tree == "" {
		return read, fmt.Sprintf("#%d's merge %s has no readable tree", number, commit), nil
	}
	return read, "", nil
}

func (l *landing) journalled(ctx context.Context, merges []MergeAction, unit []Member, parent string) (int64, bool, error) {
	if a, pending := pendingMergeIn(merges, unit); pending {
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
	for i, unit := range units {
		if _, confirmed := confirmedIn(merges, unit); confirmed {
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
		reason, err = recoveredLandTrailers(ctx, l.s, action, layers, commits, action.requiresDirectTrailers(merges))
		if err != nil {
			return false, err
		}
		if reason == "" {
			reason, err = recoveredOnBranch(ctx, l.reads, l.s.Repo, l.defaultBranch(), layers[len(layers)-1])
			if err != nil {
				return false, err
			}
		}
		if reason != "" {
			return true, l.fail(ctx, reason)
		}
		bindLayerCommits(layers, commits)
		if err := l.store.ConfirmMerge(ctx, action.ID, layers, action.directReply() == ""); err != nil {
			return false, err
		}
	}
	return l.store.FinishLanding(ctx, l.s.Repo, l.s.ID)
}
