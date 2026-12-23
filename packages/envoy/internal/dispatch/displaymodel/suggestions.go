package displaymodel

import "github.com/sjawhar/envoy/internal/dispatch/model"

// WriteSuggestion is one item the related-item check judges like what was just filed: a search
// hit of the asking project in Suggestions.Related, and of another project in
// Suggestions.OtherProjects. An ask suggestion shows its state. Its answer stays on the ask.
//
// SnippetTree is the ProseMirror tree Snippet is shown as, with the match marked, as a search
// hit carries it (SearchResult.SnippetTree): present only for a caller that sent
// `Dispatch-Trees: 1`, which of the reads that run this check is the dashboard's alone.
type WriteSuggestion struct {
	Kind        string                `json:"kind"`
	Owner       model.SearchOwner     `json:"owner"`
	Artifact    *model.SearchArtifact `json:"artifact,omitempty"`
	ID          string                `json:"id"`
	Snippet     string                `json:"snippet"`
	SnippetTree DisplayTree           `json:"snippet_tree,omitempty"`
	Href        string                `json:"href"`
	Ask         *model.RelatedAsk     `json:"ask,omitempty"`
}

// Suggestions is the related-item check's result on a newly created issue or ask: the
// three items most like it (Related, one per owner). The check never refuses the write; it waits
// at most five seconds, and says what it did.
//
// Outcome is "found" (Related holds at least one item), "none" (it searched and found nothing) or
// "not_made" (it did not search to the end). Search is how it searched, "meaning_and_keywords" or
// "keywords_only", empty when not made; SearchNote says why it searched by keywords alone, or, with
// meaning_and_keywords, that the moved posts of a large project were left out of its meaning half.
// Missing is set, to the reason the check was not made, exactly when Outcome is "not_made", so a
// client built before Outcome still says the check was skipped. SearchQuery is two or three of
// the words the keyword search used, spelled as the text spells them, for a reader to search with
// by hand. TitleMatches is the issues the near-copy refusal named when the create was forced past
// it. LikelyDuplicate is the closest open issue of an unforced create whose near-copy score
// reached the nudge bar but not the refusal's: a field of its own, because every released client
// prints each TitleMatches entry as something the filer forced past. NearCopyCheck is set, to
// why, exactly when the near-copy check before the create made no check that could stop it: its
// read did not answer, or it found a near copy whose refusal could not be recorded, which it then
// names; so a filer knows the create went in unchecked. It is absent on every other write, which
// runs no such check.
// Related is always an array, never null.
//
// OtherProjects rides beside Related, never inside it: a write that asks a person a question -
// an ask create, a new ask block, and `dispatch related` - also carries the answered
// questions of the other projects that stand closest to it in meaning. Each item is one such
// answered question, and its Owner.Project names the project that holds it. Every other write
// leaves it empty.
type Suggestions struct {
	Outcome         string                     `json:"outcome"`
	Search          string                     `json:"search,omitempty"`
	SearchNote      string                     `json:"search_note,omitempty"`
	SearchQuery     string                     `json:"search_query,omitempty"`
	Related         []WriteSuggestion          `json:"related"`
	OtherProjects   []WriteSuggestion          `json:"other_projects,omitempty"`
	Missing         string                     `json:"missing,omitempty"`
	TitleMatches    []model.DuplicateCandidate `json:"title_matches,omitempty"`
	LikelyDuplicate *model.DuplicateCandidate  `json:"likely_duplicate,omitempty"`
	NearCopyCheck   string                     `json:"near_copy_check,omitempty"`
}
