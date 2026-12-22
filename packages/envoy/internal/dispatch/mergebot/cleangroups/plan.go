// Package cleangroups splits ready pull requests into rounds whose members merge cleanly
// together, for a merge train that tests a group together and resolves no merge conflict.
//
// Round 1 is the best set of candidates that merge cleanly onto the base and with each other,
// checked as a chain of real merges onto the base in landing order; each later round is the same
// choice among the candidates left, an estimate of what merges cleanly once the rounds before it
// have landed and their owners have merged round 1's chain head. The package reads git only
// through the Git it is given and holds no database, no GitHub and no clock, so the merge bot and
// the merge-groups command call it alike.
package cleangroups

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// Candidate is one ready pull request: its number, the approved head, its rank and priority, the
// candidates it must land after (such as an order its owner asked for), Hold, a reason it must not
// ride now (empty for none), and its base and head branches. A lower priority is a higher class: 0
// is P0. A lower rank lands first and wins a tie; of two candidates of one rank, the lower number
// does. A candidate whose base branch is another candidate's head branch is a layer of a GitHub
// stack on it: it lands after that candidate, and its change is measured from that candidate's
// head.
type Candidate struct {
	Number     int    `json:"number"`
	Head       string `json:"head"`
	Rank       int    `json:"rank"`
	Priority   int    `json:"priority"`
	After      []int  `json:"after,omitempty"`
	Hold       string `json:"hold,omitempty"`
	BaseBranch string `json:"base_branch,omitempty"`
	HeadBranch string `json:"head_branch,omitempty"`
}

// Input is what Plan groups.
type Input struct {
	// Main is the default branch's tip. The fork point of a candidate based on the default branch
	// is its merge base with Main, and each merge of its head onto the base or a chain names it as
	// the merge base.
	Main string
	// DefaultBranch is the default branch's name. A candidate whose base branch is empty or this
	// one is based on the default branch.
	DefaultBranch string
	// Base is the commit the rounds land on: Main, or Main with groups still in CI merged onto it.
	Base string
	// Candidates are the ready pull requests.
	Candidates []Candidate
	// Open is the head of every open pull request not yet in Base, by number, the candidates'
	// own among them or not. A candidate whose head holds another open pull request's head (the
	// other head is in git rev-list <head> ^<base>) is stacked on it and lands after it; where
	// that pull request is no candidate, the candidate cannot ride.
	Open map[int]string
}

// Merge is the answer of one merge: the merged tree where it is clean, else the files that
// conflict, sorted. A conflicted merge's tree, which holds conflict markers, is not kept.
type Merge struct {
	Tree      string
	Conflicts []string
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
	// Merge merges the commit head onto the commit onto over the commit mergeBase. Plan always
	// names the merge base: a chain of merges and a head that merged the default branch earlier
	// can have several, from which git builds a virtual base that conflicts in files the head
	// never touched.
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
	// Commit writes tree as a commit whose one parent is parent, for the candidate number at
	// head, and answers it.
	Commit(ctx context.Context, parent, tree string, number int, head string) (string, error)
}

// DefaultMigrations is Options.Migrations where it is nil: a file whose name starts with a
// 14-digit stamp in a directory named migrations.
var DefaultMigrations = regexp.MustCompile(`^((?:.*/)?migrations)/([0-9]{14})[^/]*$`)

// Options bound Plan's work. A zero field takes its default.
type Options struct {
	// Workers is how many probes run at once; 8 by default.
	Workers int
	// ExactSize is the largest connected part of a round's conflict graph that is searched
	// exactly; 64 by default.
	ExactSize int
	// ExactNodes is how many nodes an exact search visits before it is cut short and the better
	// of its best set and the greedy set is taken; 1<<20 by default.
	ExactNodes int
	// SwapSteps bounds the candidate checks of the swaps that improve a greedy set; 1<<24 by
	// default. The bounds count steps, not time, so the same input gives the same answer on any
	// machine.
	SwapSteps int
	// Migrations matches the path of a migration file: its first group is the migrations
	// directory, its second the stamp. The members of a round that add migrations to one
	// directory land in ascending order of their stamps, since the landing refuses an older stamp
	// after a newer one. DefaultMigrations where nil.
	Migrations *regexp.Regexp
}

func (o Options) withDefaults() (Options, error) {
	if o.Workers <= 0 {
		o.Workers = 8
	}
	if o.ExactSize <= 0 {
		o.ExactSize = 64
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
		return o, fmt.Errorf("cleangroups: the migrations pattern %q has %d groups, not the two of a directory and a stamp", o.Migrations, o.Migrations.NumSubexp())
	}
	return o, nil
}

// Grouping is Plan's answer. Every list is sorted by pull-request number, but a round's members
// and the chain's links, which are in landing order.
type Grouping struct {
	Main string `json:"main"`
	Base string `json:"base"`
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
	Round     int        `json:"round"`
	Members   []int      `json:"members"`
	Parts     []Part     `json:"parts"`
	Renumbers []Renumber `json:"renumbers"`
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
	Number int    `json:"number"`
	Commit string `json:"commit"`
}

// Where a candidate stands (Status.Class).
const (
	// ClassRound1 rides round 1.
	ClassRound1 = "round-1"
	// ClassHeld is held by its Hold.
	ClassHeld = "held"
	// ClassOtherBase is based on a branch that is neither the default branch nor a candidate's
	// head branch: it merges into that branch, not through a round.
	ClassOtherBase = "other-base"
	// ClassForkPoints has more than one merge base with what it is based on (the default branch,
	// or the head of the candidate below it): no merge base names what it changes, so it needs a
	// merge of its base branch.
	ClassForkPoints = "fork-points"
	// ClassBaseConflict conflicts with the base, or with the candidate below it merged onto the
	// base.
	ClassBaseConflict = "base-conflict"
	// ClassHoldsUnlanded holds the head of an open pull request that is no candidate.
	ClassHoldsUnlanded = "holds-unlanded"
	// ClassWaits waits for a candidate it must land after.
	ClassWaits = "waits"
	// ClassRound1Conflict conflicts with round 1's chain head.
	ClassRound1Conflict = "round-1-conflict"
)

// What a candidate's owner must do (Status.Do).
const (
	// DoNothing is a member of round 1.
	DoNothing = "nothing"
	// DoMergeBaseBranch is a candidate with several fork points: its owner merges its base branch
	// in.
	DoMergeBaseBranch = "merge-base-branch"
	// DoMergeBase is a candidate that conflicts with the base: its owner merges the base in.
	DoMergeBase = "merge-base"
	// DoMergeChainHead is a candidate that conflicts with round 1's chain head: its owner merges
	// the chain head in, so it merges cleanly onto what round 1 leaves.
	DoMergeChainHead = "merge-chain-head"
	// DoWait is a candidate with nothing to merge now: it waits for its hold, or for the pull
	// requests named.
	DoWait = "wait"
)

// Status is where a candidate stands: its round (0 for none on this base), its class, what its
// owner must do, the pull requests it names (the round 1 members it conflicts with, or those it
// waits for or holds), the files, and the reason in words.
type Status struct {
	Number  int      `json:"number"`
	Round   int      `json:"round"`
	Class   string   `json:"class"`
	Do      string   `json:"do"`
	Members []int    `json:"members"`
	Files   []string `json:"files"`
	Reason  string   `json:"reason"`
}

// Plan groups the candidates:
//
//  1. A held candidate rides no round, nor does one based on a branch that is neither the default
//     branch nor a candidate's head branch. A candidate based on the default branch has its one
//     merge base with Main as its fork point, and is merged onto the base over it; one based on
//     another candidate's head branch has its one merge base with that candidate's head as its
//     fork point, and is merged over it onto that candidate's merge onto the base. One with
//     several fork points needs a merge of its base branch, and one whose merge conflicts rides no
//     round on this base. One whose head holds an open pull request's head lands after it, and
//     rides no round where that pull request is no candidate; nor does one that must land after a
//     candidate that rides none.
//  2. A candidate's changed paths are those that differ between the base and its merged tree.
//     Every pair whose paths share a path, or in which a path of one is a directory of the other,
//     is merged for real; the rest cannot conflict and are not merged. A pair where one must land
//     after the other is merged as the later onto the earlier's merged commit: over the later's
//     stack merge base where the earlier is the layer below it (its fork point from the earlier's
//     head when based on the earlier's branch, else the earlier's head, which its head holds),
//     over the earlier's head where the later's head holds it, and over the later's fork point
//     where the later is based on the default branch; two layers of a stack conflict as trees over
//     the base wherever the upper layer edits the lower's lines. A layer based on another
//     candidate's branch is not merged with a candidate further below; the chain merges them in
//     order. Any other pair is a merge of the two merged trees over the base. Each conflict is an
//     edge of the conflict graph.
//  3. Round 1 is the best set without an edge whose members' After are in it too: the most
//     candidates of the highest priority class, then of each lower class, ties broken by rank.
//     Each later round is the same choice among the candidates left.
//  4. Round 1 is merged onto the base as a chain in landing order: what a member must land after
//     first, then migration stamps, then rank, then number; each member over its stack merge base
//     where the layer below it is in the chain, else over its fork point, as the merge bot stages a
//     group. A member that conflicts there, as three candidates can that merge cleanly in pairs,
//     moves out of round 1 with what must land after it, and round 1 is chosen again without them
//     until its chain merges cleanly. Then every candidate left out whose After are in round 1 is
//     merged onto the chain, in tie order, and joins it where that is clean, until none does;
//     where that leaves the chain out of landing order, it is merged again in landing order and
//     kept so where that is clean.
//  5. Each candidate of a later round is merged onto the chain head, to say whether its owner
//     must merge the chain head in.
//
// The answer is the same for the same input and the same git answers, whatever the order of the
// candidates. Plan refuses a repeated or non-positive number, an empty head, a negative priority,
// an After that names itself, no candidate or a cycle, a head branch that two candidates name or
// that is the candidate's own base branch, a cycle of base branches, and an open pull request
// whose head is empty or differs from the candidate's of its number.
func Plan(ctx context.Context, git Git, in Input, opts Options) (Grouping, error) {
	if in.Main == "" || in.Base == "" {
		return Grouping{}, errors.New("cleangroups: the main commit and the base are both needed")
	}
	opts, err := opts.withDefaults()
	if err != nil {
		return Grouping{}, err
	}
	p, err := newPlanner(git, in, opts)
	if err != nil {
		return Grouping{}, err
	}
	return p.plan(ctx)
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
