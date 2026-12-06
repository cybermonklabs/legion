package prtitle

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"time"
)

// The kinds of the cutover's two documents, which a file read back must carry.
const (
	inventoryKind = "pr-title-repair cutover inventory"
	appliedKind   = "pr-title-repair cutover outcomes"
)

// Inventory is the cutover's frozen selection over every open pull request, whatever its base:
// one outcome for each, the would-repair ones being the tuples (pull request, head, run, attempt)
// that ApplyInventory may re-run. It is complete only when every pull request was read and no
// pr-title.yaml attempt that started before the merge was still running.
type Inventory struct {
	Kind         string    `json:"kind"`
	Repository   string    `json:"repository"`
	MergedAt     time.Time `json:"merged_at"`
	TakenAt      time.Time `json:"taken_at"`
	Complete     bool      `json:"complete"`
	Incomplete   []string  `json:"incomplete,omitempty"`
	PullRequests int       `json:"pull_requests"`
	Outcomes     []Outcome `json:"outcomes"`
}

// Applied is what ApplyInventory did with each frozen tuple.
type Applied struct {
	Kind       string    `json:"kind"`
	Repository string    `json:"repository"`
	MergedAt   time.Time `json:"merged_at"`
	TakenAt    time.Time `json:"inventory_taken_at"`
	AppliedAt  time.Time `json:"applied_at"`
	Complete   bool      `json:"complete"`
	Incomplete []string  `json:"incomplete,omitempty"`
	Outcomes   []Outcome `json:"outcomes"`
}

// Inventory freezes the cutover's selection: it lists every open pull request and selects as the
// automatic repairs do, but for a cancelled newest row, which it selects with no newer edit. It
// re-runs nothing.
func (r *Repairer) Inventory(ctx context.Context, mergedAt time.Time) Inventory {
	inventory := Inventory{Kind: inventoryKind, Repository: r.Repository, MergedAt: mergedAt.UTC(), TakenAt: time.Now().UTC(), Outcomes: []Outcome{}}
	pulls, err := r.openPulls(ctx)
	if err != nil {
		inventory.Incomplete = append(inventory.Incomplete, "the open pull requests could not be listed: "+err.Error())
		return inventory
	}
	inventory.PullRequests = len(pulls)
	for i := range pulls {
		out := r.repair(ctx, selection{number: pulls[i].Number, head: pulls[i].Head, pr: &pulls[i], policy: cutover}, Outcome{Mode: "cutover"})
		inventory.Outcomes = append(inventory.Outcomes, out)
		if why, ok := unanswered(out); ok {
			inventory.Incomplete = append(inventory.Incomplete, why)
		} else if out.Result == Deferred && out.AttemptStartedAt != nil && out.AttemptStartedAt.Before(inventory.MergedAt) {
			inventory.Incomplete = append(inventory.Incomplete, fmt.Sprintf("#%d: run %d's attempt %d started before the merge and has not completed",
				out.PullRequest, out.Run, out.Attempt))
		}
	}
	inventory.Complete = len(inventory.Incomplete) == 0
	return inventory
}

func (r *Repairer) openPulls(ctx context.Context) ([]pullRequest, error) {
	owner, name, _ := strings.Cut(r.Repository, "/")
	var pulls []pullRequest
	var after any
	for {
		var page openPage
		if err := r.Client.graphql(ctx, openQuery, map[string]any{"owner": owner, "name": name, "after": after}, &page); err != nil {
			return nil, err
		}
		list := page.Repository.PullRequests
		for _, node := range list.Nodes {
			pulls = append(pulls, pullRequest{Number: node.Number, Open: node.State == "OPEN", Head: node.HeadRefOid, Base: node.BaseRefName})
		}
		if !list.PageInfo.HasNextPage {
			return pulls, nil
		}
		after = list.PageInfo.EndCursor
	}
}

// unanswered names, for an Incomplete line, an outcome whose request GitHub did not answer: an
// error, or a stop at the budget's floor.
func unanswered(out Outcome) (string, bool) {
	if out.Result != Error && out.Result != Budget {
		return "", false
	}
	return fmt.Sprintf("#%d: %s: %s", out.PullRequest, out.Result, out.Reason), true
}

var shaPattern = regexp.MustCompile(`^[0-9a-f]{40}$`)

// IsSHA reports whether a text is a commit's 40 lowercase hexadecimal digits.
func IsSHA(text string) bool { return shaPattern.MatchString(text) }

// ReadInventory reads an inventory file back, refusing any field the inventory does not have.
func ReadInventory(reader io.Reader) (Inventory, error) {
	var inventory Inventory
	decoder := json.NewDecoder(reader)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&inventory); err != nil {
		return Inventory{}, fmt.Errorf("the inventory is not one this helper wrote: %w", err)
	}
	return inventory, nil
}

// ApplyInventory applies a complete inventory's frozen tuples, and only those. Before each re-run
// it reads the pull request again and selects again: a tuple whose run is past the frozen attempt
// is already handled, so an apply run again makes no second request for one tuple.
func (r *Repairer) ApplyInventory(ctx context.Context, inventory Inventory) (Applied, error) {
	switch {
	case inventory.Kind != inventoryKind:
		return Applied{}, fmt.Errorf("the inventory's kind is %q, not %q", inventory.Kind, inventoryKind)
	case inventory.Repository != r.Repository:
		return Applied{}, fmt.Errorf("the inventory is of %s, not %s", inventory.Repository, r.Repository)
	case !inventory.Complete:
		return Applied{}, fmt.Errorf("the inventory is incomplete (%s): take it again once every pr-title.yaml run that started before the merge has completed",
			strings.Join(inventory.Incomplete, "; "))
	}
	var tuples []Outcome
	for _, out := range inventory.Outcomes {
		if out.Result != WouldRepair {
			continue
		}
		if out.PullRequest <= 0 || !IsSHA(out.Head) || out.Run <= 0 || out.Attempt <= 0 {
			return Applied{}, errors.New("the inventory holds a would-repair outcome without its pull request, head, run and attempt")
		}
		tuples = append(tuples, out)
	}
	applied := Applied{Kind: appliedKind, Repository: r.Repository, MergedAt: inventory.MergedAt, TakenAt: inventory.TakenAt,
		AppliedAt: time.Now().UTC(), Outcomes: []Outcome{}}
	for _, tuple := range tuples {
		out := r.repair(ctx, selection{number: tuple.PullRequest, head: tuple.Head, frozen: &frozen{Run: tuple.Run, Attempt: tuple.Attempt},
			policy: cutover, apply: r.Apply}, Outcome{Mode: "cutover"})
		applied.Outcomes = append(applied.Outcomes, out)
		if why, ok := unanswered(out); ok {
			applied.Incomplete = append(applied.Incomplete, why)
		}
	}
	applied.Complete = len(applied.Incomplete) == 0
	return applied, nil
}
