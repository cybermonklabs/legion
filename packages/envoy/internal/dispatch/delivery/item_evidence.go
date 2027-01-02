package delivery

import (
	"slices"

	"github.com/sjawhar/envoy/attributiontext"
)

type itemHeadEvidence struct {
	itemEvidenceSource
	inputs      AttributionInputs
	commitsRead bool
	whole       bool
}

func (e *itemHeadEvidence) ownInputs(head PullRequestHead) itemOwnInputs {
	inputs := e.inputs
	inputs.TitleOnlyKeys, inputs.TitleKeys = nonNil(inputs.TitleOnlyKeys), nonNil(inputs.TitleKeys)
	inputs.CitedIssues, inputs.BranchKeys = nonNil(inputs.CitedIssues), nonNil(inputs.BranchKeys)
	inputs.BodyTrailerKeys = nonNil(inputs.BodyTrailerKeys)
	if e.commitsRead {
		inputs.CommitKeys, inputs.CommitTrailerKeys = nonNil(inputs.CommitKeys), nonNil(inputs.CommitTrailerKeys)
	}
	return itemOwnInputs{
		Version: attributiontext.Version, Head: head.HeadSHA, Base: head.BaseRef, Branch: head.HeadRef,
		Title: head.Title, URL: head.URL, EventAt: head.EventAt, Inputs: inputs,
	}
}

func itemEvidenceOf(facts, own attributionFacts, headRepo string, attributor *Attributor, whole bool) *itemHeadEvidence {
	source := itemEvidenceSourceOf(facts, own, headRepo, attributor)
	own.CommitMessages, own.commits = facts.CommitMessages, facts.commits
	inputs := attributionInputsFrom(own)
	inputs.CommitKeys, inputs.CommitTrailerKeys = slices.Clone(inputs.CommitKeys), slices.Clone(inputs.CommitTrailerKeys)
	inputs.HeadRepo = &headRepo
	commitsRead := facts.CommitMessages != nil || facts.commits != nil
	return &itemHeadEvidence{itemEvidenceSource: source, inputs: inputs, commitsRead: commitsRead, whole: whole}
}
