package advice

import (
	"context"
	"strings"
	"time"

	wire "github.com/sjawhar/envoy/dispatchwire/advice"
	"github.com/sjawhar/envoy/dispatchwire/search"
	"github.com/sjawhar/envoy/internal/dispatchcli"
)

const (
	meaningTimedOutNote = "meaning search did not answer within "
	meaningCheckBound   = 5 * time.Second
)

// Written is a write whose related-item check may have run by keywords alone. Step is the declared
// step of the caller's tool that sends the related search; Project the project searched; Issue the
// issue that the search leaves out, empty for none; Document the artifact ID of the written
// document, whose own match is dropped. Title and Text are the checked text of an ordinary write;
// AskBlocks says that the check is of each new ask block, whose question is its text.
type Written struct {
	Step      string
	Project   string
	Issue     string
	Document  string
	Title     string
	Text      string
	AskBlocks bool
}

// ComparedByMeaning searches again, once and within 5 s in all, each check of the write whose
// meaning search did not answer in time, and returns the advice with each check that the second
// search improved. The second search keeps the first check's likely duplicate, near-copy check
// and near copies. A second search that fails, is not made, or again runs without meaning leaves
// the first check; so does one that found only the written document, which takes only its other
// projects. It never changes a; with nothing to compare it returns a itself.
func ComparedByMeaning(ctx context.Context, x dispatchcli.Exec, w Written, a *Advice) *Advice {
	if a == nil {
		return nil
	}
	type check struct {
		suggestions *Suggestions
		text        search.RelatedRequest
	}
	var checks []check
	if !w.AskBlocks {
		checks = []check{{a.Suggestions, search.RelatedRequest{Title: w.Title, Text: w.Text}}}
	} else if a.EditBlocks != nil {
		for _, block := range a.DecisionBlockChecks {
			checks = append(checks, check{block.Suggestions, search.RelatedRequest{Text: block.Question}})
		}
	}
	timedOut := false
	for _, c := range checks {
		timedOut = timedOut || meaningTimedOut(c.suggestions)
	}
	if !timedOut {
		return a
	}
	bounded, cancel := context.WithTimeout(ctx, meaningCheckBound)
	defer cancel()
	compared := make([]*Suggestions, len(checks))
	for i, c := range checks {
		compared[i] = c.suggestions
		if meaningTimedOut(c.suggestions) {
			request := c.text
			request.ExcludeIssue = w.Issue
			compared[i] = askedByMeaning(bounded, x, w, c.suggestions, request)
		}
	}
	out := *a
	if !w.AskBlocks {
		if compared[0] != nil {
			out.Suggestions = compared[0]
		}
		return &out
	}
	blocks := *a.EditBlocks
	blocks.DecisionBlockChecks = make([]wire.DecisionBlockCheck[Hit], len(a.DecisionBlockChecks))
	for i, block := range a.DecisionBlockChecks {
		if compared[i] != nil {
			block.Suggestions = compared[i]
		}
		blocks.DecisionBlockChecks[i] = block
	}
	out.EditBlocks = &blocks
	return &out
}

func meaningTimedOut(s *Suggestions) bool {
	return s != nil && s.Search == "keywords_only" && strings.HasPrefix(s.SearchNote, meaningTimedOutNote)
}

func askedByMeaning(ctx context.Context, x dispatchcli.Exec, w Written, first *Suggestions, request search.RelatedRequest) *Suggestions {
	var second Suggestions
	in := dispatchcli.StepInput{Path: map[string]string{"key": w.Project}, Query: search.RelatedQuery{Include: []string{"other_projects"}}.Values(), Body: request}
	if _, err := x.Step(ctx, w.Step, in, &second); err != nil {
		return first
	}
	if second.Outcome == "not_made" || second.Search != "meaning_and_keywords" {
		return first
	}
	related := make([]Hit, 0, len(second.Related))
	for _, hit := range second.Related {
		if hit.Owner.Kind != "document" || hit.Owner.ArtifactID != w.Document {
			related = append(related, hit)
		}
	}
	if len(related) == 0 && len(second.Related) > 0 {
		if first == nil {
			return nil
		}
		kept := *first
		if second.OtherProjects != nil {
			kept.OtherProjects = second.OtherProjects
		}
		return &kept
	}
	second.Related = related
	if first != nil {
		if first.LikelyDuplicate != nil {
			second.LikelyDuplicate = first.LikelyDuplicate
		}
		if first.NearCopyCheck != "" {
			second.NearCopyCheck = first.NearCopyCheck
		}
		if first.TitleMatches != nil {
			second.TitleMatches = first.TitleMatches
		}
	}
	return &second
}
