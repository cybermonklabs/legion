package graphcensus_test

import (
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// The terms that count what several drives here append: a block a version states afresh, with its
// two base attributes, its in_document and its part_of, which the term block counts; a session's
// node with its two base attributes, made by the first write that records the session, which the
// term session counts; a run's interaction node, with its base attributes, its words, ends_at and
// source values and its authored_by, which the term interaction counts, and the one frame value of
// the run's terminal frame, which the term frame counts; a lens of alice's with its verdict and a
// finding under it, which the terms lens and lens_finding count; who asked an ask, which the term
// ask_opened counts beside the ask's other facts its create states; and a session's follow of an
// ask, which the term ask_follower counts.
var (
	newBlockCounted = map[graphcensus.StoredKind][]string{
		{refs.BlockNodeKind, graphstore.AttributeVisibility}: {"block"},
		{refs.BlockNodeKind, graphstore.AttributeState}:      {"block"},
		{refs.BlockNodeKind, graphstore.AttributeProject}:    {"block"},
		{refs.BlockNodeKind, refs.TupleInDocument}:           {"block"},
		{refs.BlockNodeKind, graphstore.TuplePartOf}:         {"block"},
	}
	sessionNodeCounted = map[graphcensus.StoredKind][]string{
		{graphstore.KindSession, graphstore.AttributeVisibility}: {graphstore.KindSession},
		{graphstore.KindSession, graphstore.AttributeState}:      {graphstore.KindSession},
	}
	runNodeCounted = map[graphcensus.StoredKind][]string{
		{graphstore.KindInteraction, graphstore.AttributeVisibility}: {graphstore.KindInteraction},
		{graphstore.KindInteraction, graphstore.AttributeState}:      {graphstore.KindInteraction},
		{graphstore.KindInteraction, graphstore.AttributeProject}:    {graphstore.KindInteraction},
		{graphstore.KindInteraction, graphstore.AttributeWords}:      {graphstore.KindInteraction},
		{graphstore.KindInteraction, graphstore.AttributeEndsAt}:     {graphstore.KindInteraction},
		{graphstore.KindInteraction, graphstore.AttributeSource}:     {graphstore.KindInteraction},
		{graphstore.KindInteraction, graphstore.TupleAuthoredBy}:     {graphstore.KindInteraction},
		{graphstore.KindInteraction, graphstore.AttributeFrame}:      {graphstore.AttributeFrame},
	}
	lensCounted = map[graphcensus.StoredKind][]string{
		{graphstore.KindLens, graphstore.AttributeVisibility}: {graphstore.KindLens},
		{graphstore.KindLens, graphstore.AttributeState}:      {graphstore.KindLens},
		{graphstore.KindLens, graphstore.AttributeProject}:    {graphstore.KindLens},
		{graphstore.KindLens, graphstore.TuplePartOf}:         {graphstore.KindLens},
		{graphstore.KindLens, graphstore.TupleHasKind}:        {graphstore.KindLens},
		{graphstore.KindLens, graphstore.AttributeVerdict}:    {graphstore.KindLens},
		{graphstore.KindLens, graphstore.AttributeArtifactID}: {graphstore.KindLens},
		{graphstore.KindLens, graphstore.TupleAuthoredBy}:     {graphstore.KindLens},
	}
	findingCounted = map[graphcensus.StoredKind][]string{
		{refs.BlockNodeKind, graphstore.AttributeVisibility}: {"lens_finding"},
		{refs.BlockNodeKind, graphstore.AttributeState}:      {"lens_finding"},
		{refs.BlockNodeKind, graphstore.AttributeProject}:    {"lens_finding"},
		{refs.BlockNodeKind, graphstore.TuplePartOf}:         {"lens_finding"},
		{refs.BlockNodeKind, graphstore.AttributeText}:       {"lens_finding"},
		{refs.BlockNodeKind, graphstore.TupleAuthoredBy}:     {"lens_finding"},
	}
	askAuthorCounted = map[graphcensus.StoredKind][]string{
		{graphstore.KindAsk, graphstore.TupleAuthoredBy}: {"ask_opened"},
	}
	followCounted = map[graphcensus.StoredKind][]string{
		{graphstore.KindAsk, graphstore.TupleFollowedBy}: {"ask_follower"},
	}
	// What a person's answer of an ask states on its node, which the term answer counts, and what
	// a resolution states, which the term ask_resolved counts.
	answerCounted = map[graphcensus.StoredKind][]string{
		{graphstore.KindAsk, graphstore.TupleAnswerState}: {"answer"},
		{graphstore.KindAsk, graphstore.TupleAnswer}:      {"answer"},
		{graphstore.KindAsk, graphstore.TupleSelected}:    {"answer"},
		{graphstore.KindAsk, graphstore.TupleAnsweredAt}:  {"answer"},
		{graphstore.KindAsk, graphstore.TupleAnsweredBy}:  {"answer"},
		{graphstore.KindAsk, graphstore.TupleDecidedBy}:   {"answer"},
	}
	resolutionCounted = map[graphcensus.StoredKind][]string{
		{graphstore.KindAsk, graphstore.TupleAnswerState}: {"ask_resolved"},
		{graphstore.KindAsk, graphstore.TupleResolution}:  {"ask_resolved"},
	}
)

// changedByRunCounted is what a write made for a run appends of the node of kind it changed and
// moved nothing else of: the changed_by_run into the run's interaction, which the term interaction
// counts.
func changedByRunCounted(kind string) map[graphcensus.StoredKind][]string {
	return map[graphcensus.StoredKind][]string{{kind, graphstore.TupleChangedByRun}: {graphstore.KindInteraction}}
}

// objectNodeCounted is what a create of an issue, a document, an ask or a message of a project
// appends of the object's node: its visibility, its state and its project, which the term of its
// kind counts.
func objectNodeCounted(kind string) map[graphcensus.StoredKind][]string {
	return map[graphcensus.StoredKind][]string{
		{kind, graphstore.AttributeVisibility}: {kind},
		{kind, graphstore.AttributeState}:      {kind},
		{kind, graphstore.AttributeProject}:    {kind},
	}
}

// merged is every kind each of counts holds, its terms joined where two hold one kind.
func merged(counts ...map[graphcensus.StoredKind][]string) map[graphcensus.StoredKind][]string {
	joined := map[graphcensus.StoredKind][]string{}
	for _, count := range counts {
		for kind, terms := range count {
			for _, term := range terms {
				if !slices.Contains(joined[kind], term) {
					joined[kind] = append(joined[kind], term)
				}
			}
		}
	}
	return joined
}
