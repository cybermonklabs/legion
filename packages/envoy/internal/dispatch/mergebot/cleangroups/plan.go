package cleangroups

import (
	"context"
	"fmt"
	"regexp"
	"strings"
)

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

type Landed struct {
	Number     int    `json:"number"`
	Head       string `json:"head"`
	HeadBranch string `json:"head_branch"`
	Commit     string `json:"commit"`
}

type Input struct {
	Main          string
	DefaultBranch string
	Base          string
	Candidates    []Candidate
	Landed        []Landed
	Open          map[int]string
}

type Merge struct {
	Tree      string
	Conflicts []string
	Marked    string
}

func (m Merge) Clean() bool { return len(m.Conflicts) == 0 }

type Change struct {
	Path  string
	Added bool
}

type Git interface {
	Merge(ctx context.Context, onto, head, mergeBase string) (Merge, error)
	MergeTrees(ctx context.Context, base, ours, theirs string) (Merge, error)
	Changes(ctx context.Context, from, to string) ([]Change, error)
	Files(ctx context.Context, treeish, dir string) ([]string, error)
	ForkPoints(ctx context.Context, main, head string) ([]string, error)
	Unique(ctx context.Context, commit, base string) ([]string, error)
	Contains(ctx context.Context, commit, ancestor string) (bool, error)
	Edited(ctx context.Context, head string, bases []string, path string) (bool, error)
	Commit(ctx context.Context, parent, tree string, number int, head string) (string, error)
	// SameTree answers a commit that base reaches and main does not whose tree is main's, none
	// where there is no such commit.
	SameTree(ctx context.Context, base, main string) (string, error)
	// Bridge writes the tree of base as a commit whose parents are base and main, and answers it.
	Bridge(ctx context.Context, base, main string) (string, error)
}

var DefaultMigrations = regexp.MustCompile(`^((?:.*/)?migrations)/([0-9]{14})[^/]*$`)

type Options struct {
	Workers    int
	ExactNodes int
	SwapSteps  int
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

type Grouping struct {
	Main       string   `json:"main"`
	Base       string   `json:"base"`
	Bridge     *Bridge  `json:"bridge,omitempty"`
	Pairs      Pairs    `json:"pairs"`
	Edges      []Edge   `json:"edges"`
	Rounds     []Round  `json:"rounds"`
	Moved      []Move   `json:"moved"`
	Repaired   []int    `json:"repaired"`
	Chain      Chain    `json:"chain"`
	Candidates []Status `json:"candidates"`
}

type Bridge struct {
	Commit string `json:"commit"`
	From   string `json:"from"`
	Match  string `json:"match"`
}

type Pairs struct {
	Total  int `json:"total"`
	Probed int `json:"probed"`
}

type Edge struct {
	A     int      `json:"a"`
	B     int      `json:"b"`
	Files []string `json:"files"`
}

type Round struct {
	Round         int        `json:"round"`
	Members       []int      `json:"members"`
	Parts         []Part     `json:"parts"`
	Renumbers     []Renumber `json:"renumbers"`
	Approximate   string     `json:"approximate,omitempty"`
	UnmetRequired []int      `json:"unmet_required,omitempty"`
}

type Renumber struct {
	Number     int      `json:"number"`
	Directory  string   `json:"directory"`
	Stamps     []string `json:"stamps"`
	Newest     string   `json:"newest"`
	NewestFrom int      `json:"newest_from"`
}

type Move struct {
	Number  int      `json:"number"`
	Reason  string   `json:"reason"`
	Members []int    `json:"members"`
	Files   []string `json:"files"`
}

type Chain struct {
	Head  string `json:"head"`
	Tree  string `json:"tree,omitempty"`
	Links []Link `json:"links"`
}

type Link struct {
	Number     int    `json:"number"`
	Head       string `json:"head"`
	HeadBranch string `json:"head_branch"`
	Commit     string `json:"commit"`
}

type Class string

const (
	ClassRound1         Class = "round-1"
	ClassHeld           Class = "held"
	ClassOtherBase      Class = "other-base"
	ClassForkPoints     Class = "fork-points"
	ClassBaseConflict   Class = "base-conflict"
	ClassHoldsUnlanded  Class = "holds-unlanded"
	ClassWaits          Class = "waits"
	ClassRound1Conflict Class = "round-1-conflict"
)

type Action string

const (
	DoNothing         Action = "nothing"
	DoMergeMain       Action = "merge-main"
	DoMergeBaseBranch Action = "merge-base-branch"
	DoMergeBase       Action = "merge-base"
	DoWait            Action = "wait"
)

type Status struct {
	Number  int      `json:"number"`
	Round   int      `json:"round"`
	Class   Class    `json:"class"`
	Do      Action   `json:"do"`
	Members []int    `json:"members"`
	Files   []string `json:"files"`
	Reason  string   `json:"reason"`
}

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
