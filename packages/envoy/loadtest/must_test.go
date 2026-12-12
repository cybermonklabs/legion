package main

import "testing"

// The helpers below are the planners' readers of a document's syntax, failing t where the Markdown
// engine reads none: a test of what a planner decides is no test of the engine's failures.

func mustChooseAnchor(t testing.TB, text string, bm *replayBlockMap, blockID, quote string, orphaned, skipLogged bool, rngSeed uint64, docID, itemID string) anchorChoice {
	t.Helper()
	choice, err := chooseAnchor(text, bm, blockID, quote, orphaned, skipLogged, rngSeed, docID, itemID)
	if err != nil {
		t.Fatalf("chooseAnchor(%s): %v", itemID, err)
	}
	return choice
}

func mustFallbackCandidates(t testing.TB, text string) []string {
	t.Helper()
	candidates, err := fallbackCandidates(text)
	if err != nil {
		t.Fatalf("fallbackCandidates: %v", err)
	}
	return candidates
}

func mustStripAnswers(t testing.TB, text string, ids map[string]bool) string {
	t.Helper()
	stripped, err := stripAnswers(text, ids)
	if err != nil {
		t.Fatalf("stripAnswers: %v", err)
	}
	return stripped
}

func mustMaskAnsweredAt(t testing.TB, markdown string) string {
	t.Helper()
	masked, err := maskAnsweredAt(markdown)
	if err != nil {
		t.Fatalf("maskAnsweredAt: %v", err)
	}
	return masked
}

func mustFirstVersionText(t testing.TB, is *replayIssue, a *replayArtifact, text string, p historyPlan) string {
	t.Helper()
	first, err := firstVersionText(is, a, text, p)
	if err != nil {
		t.Fatalf("firstVersionText: %v", err)
	}
	return first
}

func mustScanMarkdown(t testing.TB, text string) *mdDoc {
	t.Helper()
	d, err := scanMarkdown(text)
	if err != nil {
		t.Fatalf("scanMarkdown: %v", err)
	}
	return d
}

func mustRenderedText(t testing.TB, markdown string) string {
	t.Helper()
	rendered, err := renderedText(markdown)
	if err != nil {
		t.Fatalf("renderedText(%q): %v", markdown, err)
	}
	return rendered
}

func mustPlanEdit(t testing.TB, text, diff string, delta int, rngSeed uint64, docID, itemID string) ([]replayEditOp, string, bool, bool) {
	t.Helper()
	ops, next, fromDiff, ok, err := planEdit(text, diff, delta, rngSeed, docID, itemID)
	if err != nil {
		t.Fatalf("planEdit(%s): %v", itemID, err)
	}
	return ops, next, fromDiff, ok
}
