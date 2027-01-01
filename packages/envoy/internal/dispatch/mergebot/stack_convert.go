package mergebot

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

type stackConversions struct {
	judgement int64
	chains    [][]Member
}

func (b *Bot) keepConversions(repo string, judgement int64, chains [][]Member) {
	if b.conversions == nil {
		b.conversions = map[string]stackConversions{}
	}
	b.conversions[repo] = stackConversions{judgement: judgement, chains: chains}
}

func (b *Bot) convertChains(ctx context.Context, repo string) (bool, error) {
	seen, judged := b.latest[repo]
	pending := b.conversions[repo]
	if b.Modes.Of(repo) != ModeLand || !judged || !seen.readinessCurrent() || len(pending.chains) == 0 ||
		pending.judgement != seen.evaluation.Judgement || !b.judgedLandingAllowed(repo) {
		return false, nil
	}
	store, reads, writes, err := b.landSurfaces()
	if err != nil {
		return false, err
	}
	snapshot := mergewindow.HandChains(seen.snapshot)
	prs := make(map[int]mergewindow.PullRequest, len(snapshot.PullRequests))
	for _, p := range snapshot.PullRequests {
		prs[p.Number] = p
	}
	wrote, stale := false, false
	took, err := b.WindowLease(ctx, func(ctx context.Context) error {
		input, err := b.Stagings.StagingWindowInput(ctx, repo)
		if err != nil {
			return err
		}
		if stale = input != seen.evaluation.InputFingerprint; stale {
			return nil
		}
		for _, chain := range pending.chains {
			made, err := b.convertChain(ctx, store, reads, writes, repo, prs[chain[0].Number].BaseRef, prs, chain)
			wrote = wrote || made
			if err != nil {
				return err
			}
		}
		return nil
	})
	if wrote {
		if b.converted == nil {
			b.converted = map[string]int64{}
		}
		b.converted[repo] = seen.evaluation.Judgement
	}
	return wrote || stale || !took, err
}

func (b *Bot) waitsForConvertedRead(repo string) bool {
	seen, judged := b.latest[repo]
	at, converted := b.converted[repo]
	return judged && converted && at == seen.evaluation.Judgement
}

func (b *Bot) convertChain(ctx context.Context, store LandStore, reads LandReads, writes LandWrites, repo, trunk string, prs map[int]mergewindow.PullRequest, chain []Member) (bool, error) {
	if !leaseLeft(ctx, landUnitBudget) {
		return false, nil
	}
	ctx, cancel := context.WithTimeout(ctx, landUnitBudget)
	defer cancel()
	log := b.log().With("repo", repo, "chain", chain)
	key := conversionKey(repo, chain)
	if b.refusedChains[key] {
		return false, nil
	}
	numbers := make([]int, len(chain))
	for i, m := range chain {
		numbers[i] = m.Number
	}
	send := githubrate.WithCaller(ctx, GitHubCaller)
	stack, err := writes.StackOf(send, repo, numbers[0])
	if err != nil {
		return false, fmt.Errorf("the merge bot could not read the GitHub stack of #%d: %w", numbers[0], err)
	}
	if stack.Number != 0 && (stack.Trunk != trunk || len(stack.Open) == 0 || !startsWith(numbers, stack.Open)) {
		log.Info("dispatch: merge bot: a GitHub stack holds other layers than the chain below its layers made by hand; the bot makes no stack of it",
			"stack", stack.Number, "trunk", stack.Trunk, "open", stack.Open)
		return false, nil
	}
	recorded, err := store.StackConversions(ctx, repo, chain[0])
	if err != nil {
		return false, err
	}
	if len(stack.Open) == len(numbers) {
		if slices.ContainsFunc(recorded, func(made []Member) bool { return slices.EqualFunc(made, chain, sameMember) }) {
			return false, nil
		}
		log.Info("dispatch: merge bot: GitHub holds the chain in a stack that the bot has no record of making, as after a stack call whose record was lost; the bot records it",
			"stack", stack.Number)
		return false, store.RecordStackConversion(ctx, repo, chain)
	}
	if false && unstackedChain(recorded, chain, stack.Open) {
		log.Info("dispatch: merge bot: the bot made a GitHub stack of this chain at these heads before, and GitHub no longer holds it: a person unstacked it, so the bot makes none again until a head of the chain changes",
			"stack", stack.Number, "open", stack.Open)
		return false, nil
	}
	head := ""
	for i, m := range chain {
		pull, err := reads.PullRequest(ctx, repo, m.Number)
		if err != nil {
			return false, err
		}
		base := trunk
		if i > 0 {
			base = prs[numbers[i-1]].HeadRef
		}
		if pull.Closed || pull.Merged || pull.Head != m.Head || pull.Base != base || i > 0 && pull.BaseSHA != head {
			log.Info("dispatch: merge bot: a layer of the chain changed on GitHub since the window read it; the bot makes no stack of it until the window reads it again",
				"number", m.Number, "head", pull.Head, "base", pull.Base)
			return false, nil
		}
		head = pull.Head
	}
	workflows, err := b.membersChangeWorkflows(ctx, repo, chain)
	if err != nil {
		return false, err
	}
	if err := store.LeaseStands(ctx); err != nil {
		return false, err
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if stack.Number == 0 {
		_, err = writes.CreateStack(send, repo, numbers, workflows)
	} else {
		err = writes.AddToStack(send, repo, stack.Number, numbers[len(stack.Open):], workflows)
	}
	var refusal *MergeRefusal
	var notSent *MergeNotSent
	switch {
	case err == nil:
	case errors.As(err, &refusal):
		if b.refusedChains == nil {
			b.refusedChains = map[string]bool{}
		}
		b.refusedChains[key] = true
		log.Warn("dispatch: merge bot: GitHub refused a GitHub stack of the chain; the bot asks again only at other heads", "reason", refusal.Reason)
		return false, nil
	case errors.As(err, &notSent):
		return false, err
	default:
		again, readErr := writes.StackOf(send, repo, numbers[0])
		if readErr != nil || !startsWith(again.Open, numbers) {
			return true, errors.Join(err, readErr)
		}
		log.Warn("dispatch: merge bot: the answer to a stack call was lost or incomplete, and GitHub holds the chain in a stack", "error", err)
	}
	if err := store.RecordStackConversion(ctx, repo, chain); err != nil {
		return true, fmt.Errorf("the merge bot made a GitHub stack of %v, and could not record it: %w", numbers, err)
	}
	log.Info("dispatch: merge bot: made a GitHub stack of a chain whose layers made by hand wait only for the review decision GitHub gives in a stack",
		"stack", stack.Number)
	return true, nil
}

func conversionKey(repo string, chain []Member) string {
	var key strings.Builder
	key.WriteString(strings.ToLower(repo))
	for _, m := range chain {
		fmt.Fprintf(&key, " %d@%s", m.Number, m.Head)
	}
	return key.String()
}

func sameMember(a, b Member) bool { return a.Number == b.Number && a.Head == b.Head }

func unstackedChain(recorded [][]Member, chain []Member, open []int) bool {
	for _, made := range recorded {
		if slices.ContainsFunc(recorded, func(longer []Member) bool {
			return len(longer) > len(made) && slices.EqualFunc(longer[:len(made)], made, sameMember)
		}) {
			continue
		}
		n := min(len(made), len(chain))
		if n < 2 || !slices.EqualFunc(made[:n], chain[:n], sameMember) {
			continue
		}
		held := make([]int, n)
		for i, m := range chain[:n] {
			held[i] = m.Number
		}
		if !startsWith(open, held) {
			return true
		}
	}
	return false
}
