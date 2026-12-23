// Package cleangroups splits ready pull requests into rounds whose members merge cleanly
// together, for a merge train that tests a group together and resolves no merge conflict.
//
// Round 1 is the best set of candidates that merge cleanly onto the base and with each other,
// checked as a chain of real merges onto the base in landing order; each later round is the same
// choice among the candidates left, an estimate of what merges cleanly once the rounds before it
// have landed. On a synthetic base a candidate rides only where its squash onto the default branch
// makes the tree the plan tests. The package reads git only through the Git it is given and holds
// no database, no GitHub and no clock, so the merge bot and the merge-groups command call it alike.
package cleangroups

import (
	"context"
	"fmt"
	"regexp"
	"strings"
)

// Candidate is an approved pull request. Required reserves a place in round 1 for this
// candidate and its prerequisites. Lower ranks win ties, then lower numbers. A candidate
// based on another candidate's head branch lands after it; After adds other prerequisites.
// Hold explains why a candidate cannot ride now.
type Candidate struct {
	Number     int    `json:"number"`
	Head       string `json:"head"`
	Rank       int    `json:"rank"`
	Required   bool   `json:"required,omitempty"`
	After      []int  `json:"after,omitempty"`
	Hold       string `json:"hold,omitempty"`
	BaseBranch string `json:"base_branch,omitempty"`
	HeadBranch string `json:"head_branch,omitempty"`
}

// Landed records the approved head and the squash commit that represents it in Base.
type Landed struct {
	Number     int    `json:"number"`
	Head       string `json:"head"`
	HeadBranch string `json:"head_branch"`
	Commit     string `json:"commit"`
}

// Input is what Plan groups.
type Input struct {
	// Main is the default branch's tip, even when Base is a synthetic chain.
	Main string
	// DefaultBranch is the default branch's name. A candidate whose base branch is empty or this
	// one is based on the default branch.
	DefaultBranch string
	// Base is the commit the rounds land on: Main, or Main with groups still in CI merged onto it.
	// A Base that lacks Main but holds a commit with Main's tree is bridged (Grouping.Bridge).
	Base string
	// Candidates are the ready pull requests.
	Candidates []Candidate
	// Landed lists the pull requests squashed into Base, in landing order.
	Landed []Landed
	// Open is the head of each open pull request by number. A candidate whose head holds a
	// non-candidate's open head not represented in Base cannot ride. Entries in Landed are
	// not treated as open.
	Open map[int]string
}

// Merge is the answer of one merge: the merged tree where it is clean, else the files that
// conflict, sorted, and the conflicted tree, which holds conflict markers, as Marked: a Git that
// does not write one leaves it empty, and no conflicted merge then rides on a main fork.
type Merge struct {
	Tree      string
	Conflicts []string
	Marked    string
}

// Clean reports whether the merge had no conflict.
func (m Merge) Clean() bool { return len(m.Conflicts) == 0 }

// Change is a path that differs between two trees, and whether the later tree adds it.
type Change struct {
	Path  string
	Added bool
}

// Git holds the probes Plan runs. It may be called from several goroutines at once.
type Git interface {
	// Merge merges the commit head onto the commit onto over mergeBase, a commit or a tree: a
	// stacked layer's merge base can be the layer below merged with the default branch. An empty
	// mergeBase merges as git does when it is given none, over a virtual base built from every
	// merge base of the two commits. Plan names the merge base wherever it can: a chain of merges
	// and a head that merged the default branch earlier can have several, from which git can
	// build a virtual base that conflicts in files the head never touched.
	Merge(ctx context.Context, onto, head, mergeBase string) (Merge, error)
	// MergeTrees merges the trees ours and theirs over the tree-ish base.
	MergeTrees(ctx context.Context, base, ours, theirs string) (Merge, error)
	// Changes lists every path that differs between the tree-ishes from and to, both paths of a
	// rename among them.
	Changes(ctx context.Context, from, to string) ([]Change, error)
	// Files lists the path of every file under the directory dir of the tree-ish treeish.
	Files(ctx context.Context, treeish, dir string) ([]string, error)
	// ForkPoints lists every merge base of the commits main and head.
	ForkPoints(ctx context.Context, main, head string) ([]string, error)
	// Unique lists the commits commit reaches that base does not.
	Unique(ctx context.Context, commit, base string) ([]string, error)
	// Contains reports whether ancestor is commit or one of its ancestors.
	Contains(ctx context.Context, commit, ancestor string) (bool, error)
	// Edited reports whether a commit that head reaches and none of bases reaches changes path:
	// a commit that differs from its parent there, or a merge that differs from every parent. A
	// merge that keeps one parent's version is no such commit, but the history behind it counts.
	Edited(ctx context.Context, head string, bases []string, path string) (bool, error)
	// Commit writes tree as a commit whose one parent is parent, for the candidate number at
	// head, and answers it.
	Commit(ctx context.Context, parent, tree string, number int, head string) (string, error)
	// SameTree answers a commit that base reaches and main does not whose tree is main's, none
	// where there is no such commit.
	SameTree(ctx context.Context, base, main string) (string, error)
	// Bridge writes the tree of base as a commit whose parents are base and main, and answers it.
	Bridge(ctx context.Context, base, main string) (string, error)
}

// DefaultMigrations is Options.Migrations where it is nil: a file whose name starts with a
// 14-digit stamp in a directory named migrations.
var DefaultMigrations = regexp.MustCompile(`^((?:.*/)?migrations)/([0-9]{14})[^/]*$`)

// Options bound Plan's work. A zero field takes its default.
type Options struct {
	// Workers is how many probes run at once; 8 by default.
	Workers int
	// ExactNodes is the node budget for exact search in each connected part, 1048576 by
	// default. A part that exhausts it uses the largest set found, at least the greedy seed.
	ExactNodes int
	// SwapSteps bounds the candidate checks of the swaps that improve a greedy set; 1<<24 by
	// default. The bounds count steps, not time, so the same input gives the same answer on any
	// machine.
	SwapSteps int
	// Migrations matches the path of a migration file: its first group is the migrations
	// directory, its second the stamp. The members of a round that add migrations to one
	// directory land in ascending order of their stamps, since the landing refuses an older stamp
	// after a newer one. Stamps compare as text, so a pattern's stamps must all be of one width.
	// DefaultMigrations where nil.
	Migrations *regexp.Regexp
}

func (o Options) withDefaults() (Options, error) {
	if o.Workers <= 0 {
		o.Workers = 8
	}
	if o.ExactNodes <= 0 {
		o.ExactNodes = 1 << 20
	}
	if o.SwapSteps <= 0 {
		o.SwapSteps = 1 << 24
	}
	if o.Migrations == nil {
		o.Migrations = DefaultMigrations
	}
	if o.Migrations.NumSubexp() < 2 {
		return o, refuse("cleangroups: the migrations pattern %q has %d groups, not the two of a directory and a stamp", o.Migrations, o.Migrations.NumSubexp())
	}
	return o, nil
}

// Grouping is Plan's answer. Every list is sorted by pull-request number, but a round's members
// and the chain's links, which are in landing order.
type Grouping struct {
	Main string `json:"main"`
	// Base is the commit the rounds land on: the base Plan was given, or the bridge it made.
	Base string `json:"base"`
	// Bridge is the commit Plan made because the base it was given lacks Main, else absent.
	Bridge *Bridge `json:"bridge,omitempty"`
	// Pairs counts the pairs of the candidates that can ride and the pairs a real merge checked.
	Pairs Pairs `json:"pairs"`
	// Edges are the conflict graph's edges: each checked pair that conflicts, with the files.
	Edges []Edge `json:"edges"`
	// Rounds are the rounds, round 1 first.
	Rounds []Round `json:"rounds"`
	// Moved are the candidates the chain check moved out of round 1 and that stayed out, with the
	// reason.
	Moved []Move `json:"moved"`
	// Repaired are the candidates added to round 1 after it was chosen because they merge cleanly
	// onto its chain, in the order they were added.
	Repaired []int `json:"repaired"`
	// Chain is round 1 as merged onto the base.
	Chain Chain `json:"chain"`
	// Candidates say, for every candidate, where it stands and what its owner must do.
	Candidates []Status `json:"candidates"`
}

// Bridge is the commit Plan lands the rounds on where the base it was given (From) lacks Main but
// a commit of From's history (Match) has Main's tree: From's tree on the parents From and Main.
// The default branch takes a landed group as a squash commit per member, the last with the tree
// the group's chain tested, and a chain that went on from that tested commit holds the default
// branch's content but not its commits. Main merged into From over Match changes nothing, so the
// bridge brings Main into the chain's history without changing what the chain holds. Round 1's
// chain stands on the bridge, so a push of its head pushes the bridge too. Over the bridge a
// candidate merges over a newer merge base than its fork from Main, over which its squash onto the
// default branch merges: a stacked layer's squash too, once the layers below it have landed and it
// targets the default branch. Such a candidate rides only where both merges give one tree.
type Bridge struct {
	Commit string `json:"commit"`
	From   string `json:"from"`
	Match  string `json:"match"`
}

// Pairs counts the pairs of the candidates that can ride (Total), and how many of them a real
// merge checked (Probed). A pair whose changed paths share no path, and in which no path of one is
// a directory of the other, is not checked.
type Pairs struct {
	Total  int `json:"total"`
	Probed int `json:"probed"`
}

// Edge is a pair of candidates that conflict, A the lower number.
type Edge struct {
	A     int      `json:"a"`
	B     int      `json:"b"`
	Files []string `json:"files"`
}

// Round is one round: its number, its members in landing order, how the solver chose them, and
// the members whose migrations need a new stamp to land in that order.
type Round struct {
	Round         int        `json:"round"`
	Members       []int      `json:"members"`
	Parts         []Part     `json:"parts"`
	Renumbers     []Renumber `json:"renumbers"`
	Approximate   string     `json:"approximate,omitempty"`
	UnmetRequired []int      `json:"unmet_required,omitempty"`
}

// Renumber is a member of a round that adds migrations to Directory whose stamps (Stamps) are not
// above Newest, the newest stamp there before it lands: the base's (NewestFrom 0) or that of the
// member NewestFrom, which lands before it in the round or in an earlier round. The landing would
// refuse it; a new stamp, a fix and no conflict, lets it land.
type Renumber struct {
	Number     int      `json:"number"`
	Directory  string   `json:"directory"`
	Stamps     []string `json:"stamps"`
	Newest     string   `json:"newest"`
	NewestFrom int      `json:"newest_from"`
}

// Move is a candidate the chain check moved out of round 1: why, the round 1 members it met, and
// the files that conflicted, none for one moved because it must land after a moved candidate.
type Move struct {
	Number  int      `json:"number"`
	Reason  string   `json:"reason"`
	Members []int    `json:"members"`
	Files   []string `json:"files"`
}

// Chain is round 1 merged onto the base in landing order, one commit for each member: the last
// commit (Head, the base when round 1 is empty) and its tree (none when round 1 is empty). Plan
// writes the commits and pushes nothing.
type Chain struct {
	Head  string `json:"head"`
	Tree  string `json:"tree,omitempty"`
	Links []Link `json:"links"`
}

// Link is a member of round 1 and the chain's commit that adds it.
type Link struct {
	Number     int    `json:"number"`
	Head       string `json:"head"`
	HeadBranch string `json:"head_branch"`
	Commit     string `json:"commit"`
}

// Class is where a candidate stands (Status.Class).
type Class string

const (
	ClassRound1 Class = "round-1"
	ClassHeld   Class = "held"
	// ClassOtherBase targets a branch not represented in this train.
	ClassOtherBase Class = "other-base"
	// ClassForkPoints has no unique merge base with a lower layer or the default branch.
	ClassForkPoints     Class = "fork-points"
	ClassBaseConflict   Class = "base-conflict"
	ClassHoldsUnlanded  Class = "holds-unlanded"
	ClassWaits          Class = "waits"
	ClassRound1Conflict Class = "round-1-conflict"
)

// Action is what a candidate's owner must do (Status.Do).
type Action string

const (
	DoNothing Action = "nothing"
	// DoMergeMain asks the owner to merge the default branch, not the synthetic chain.
	DoMergeMain Action = "merge-main"
	// DoMergeBaseBranch asks the owner of a layer to update it from the branch it targets.
	DoMergeBaseBranch Action = "merge-base-branch"
	DoMergeBase       Action = "merge-base"
	DoWait            Action = "wait"
)

// Status is where a candidate stands: its round (0 for none on this base), its class, what its
// owner must do, the pull requests it names (the round 1 members it conflicts with, or those it
// waits for or holds), the files, and the reason in words.
type Status struct {
	Number  int      `json:"number"`
	Round   int      `json:"round"`
	Class   Class    `json:"class"`
	Do      Action   `json:"do"`
	Members []int    `json:"members"`
	Files   []string `json:"files"`
	Reason  string   `json:"reason"`
}

// Plan groups the candidates:
//
//  1. Held candidates and candidates based on branches outside the train do not ride.
//     For a candidate on the default branch, start with its unique fork point from Main.
//     On a synthetic base, start at a newer shared fork that contains the main fork, if one
//     exists. A candidate with no lower layer that shares several forks with it merges as git
//     does over all of them. Where two forks conflict with each other git conflicts whatever
//     either side holds; the merge over the main fork stands in only where the candidate holds
//     one fork's version of each such file, that merge keeps the base's version of them, and it
//     equals git's merge in every other file. On a synthetic base, a candidate or stacked layer
//     whose merge base is not its main fork rides only where the merge over its main fork, as its
//     squash onto the default branch makes it, gives the same tree; else it waits for the base to
//     land on the default branch.
//     Fold in missing active lower layers from the bottom up, each over its own
//     measured merge base. If a landed lower layer has no squash in the shared history,
//     its upper layer must merge Base before it can ride.
//     Candidates with a base conflict or an unresolved dependency ride no round.
//  2. Use changed paths to filter pairs. Probe pairs sharing a file or a file/directory
//     prefix; use the stack merge base for immediate layers and omit more distant pairs in
//     the same stack. Other pairs are merged as trees over Base. An edge records a confirmed
//     pair conflict, but Git can infer directory renames that the path filter misses.
//     Round 1's chain check catches those; later rounds are estimates.
//  3. In round 1 reserve each eligible required candidate and its prerequisites. Fail if
//     those members conflict; report unavailable requirements on round 1. Choose the largest
//     set with no edges or unmet dependencies, breaking ties by rank then number. Search every
//     connected part exactly within ExactNodes; mark a round approximate if the budget runs
//     out. In round 2 force moved candidates and their remaining prerequisites where they fit,
//     in rank and number order.
//  4. Verify round 1 by merging its members onto the base in landing order: dependencies,
//     migration stamps, required members and their prerequisites, then rank and number. Fail
//     if the required chain conflicts. Move optional conflicts out and choose again without
//     them. Retry eligible leftovers in rank and number order, rebuilding in landing order
//     when needed. Round 1 can include a pair edge if the pair merges cleanly in the chain.
//  5. Check later candidates against the final chain head when their lower layers are available
//     and report which conflict with round 1: their owners merge the default branch once round 1
//     has landed on it.
//
// The answer is the same for the same input and the same git answers, whatever the order of the
// candidates. Base must contain Main, or hold a commit with Main's tree, which Plan bridges
// (Bridge). Plan refuses a repeated or non-positive number, an empty head, an After that names
// itself, no candidate or a cycle, a head branch that two candidates name or that is the
// candidate's own base branch, a cycle of base branches, and an open pull request whose head is
// empty or differs from the candidate's of its number.
func Plan(ctx context.Context, git Git, in Input, opts Options) (Grouping, error) {
	if in.Main == "" || in.Base == "" {
		return Grouping{}, refuse("cleangroups: the main commit and the base are both needed")
	}
	opts, err := opts.withDefaults()
	if err != nil {
		return Grouping{}, err
	}
	var bridge *Bridge
	if in.Base != in.Main {
		holds, err := git.Contains(ctx, in.Base, in.Main)
		if err != nil {
			return Grouping{}, fmt.Errorf("check whether --main %s is an ancestor of --base %s: %w", in.Main, in.Base, err)
		}
		if !holds {
			if bridge, err = bridgeMain(ctx, git, in.Base, in.Main); err != nil {
				return Grouping{}, err
			}
			in.Base = bridge.Commit
		}
	}
	p, err := newPlanner(git, in, opts)
	if err != nil {
		return Grouping{}, err
	}
	grouping, err := p.plan(ctx)
	if err != nil {
		return Grouping{}, err
	}
	grouping.Bridge = bridge
	return grouping, nil
}

// A base whose history has no commit with main's tree lacks a change of main's that the chain
// never tested, which a commit of the base's tree would drop.
func bridgeMain(ctx context.Context, git Git, base, main string) (*Bridge, error) {
	match, err := git.SameTree(ctx, base, main)
	if err != nil {
		return nil, fmt.Errorf("look in --base %s for the tree of --main %s: %w", base, main, err)
	}
	if match == "" {
		return nil, refuse("cleangroups: --main %s is not an ancestor of --base %s, and no commit of --base's history has its tree", main, base)
	}
	commit, err := git.Bridge(ctx, base, main)
	if err != nil {
		return nil, fmt.Errorf("bridge --main %s into --base %s: %w", main, base, err)
	}
	return &Bridge{Commit: commit, From: base, Match: match}, nil
}

// An InputError is Plan's refusal of an Input or Options it cannot plan; any other error of
// Plan's is a failure of git or the end of its context.
type InputError struct{ message string }

func (e *InputError) Error() string { return e.message }

func refuse(format string, args ...any) error {
	return &InputError{message: fmt.Sprintf(format, args...)}
}

func numberList(numbers []int) string {
	words := make([]string, len(numbers))
	for k, n := range numbers {
		words[k] = fmt.Sprintf("#%d", n)
	}
	return strings.Join(words, ", ")
}

func fileList(files []string) string {
	return strings.Join(files, ", ")
}
