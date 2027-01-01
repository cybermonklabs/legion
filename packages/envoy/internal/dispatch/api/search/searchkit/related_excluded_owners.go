package searchkit

import (
	"fmt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
)

func relatedExcludedOwners(owners int) string {
	return fmt.Sprintf(`coalesce(case when owner_artifact_id is null then 'issue:' || issue_key
                     else 'document:' || owner_artifact_id end, '') = any($%[1]d::text[])
      or (kind = 'document' and 'document:' || id = any($%[1]d::text[]))
      or (kind = 'ask' and 'ask:' || id = any($%[1]d::text[]))`, owners)
}

func (source SuggestionSource) owns(result displaymodel.SearchResult) bool {
	if source.AskID != "" && result.Kind == "ask" && result.ID == source.AskID {
		return true
	}
	if source.IssueKey != "" {
		return ownedByIssue(result, source.IssueKey)
	}
	if source.ArtifactID != "" {
		return (result.Kind == "document" && result.ID == source.ArtifactID) ||
			(result.Owner.Kind == "document" && result.Owner.ArtifactID == source.ArtifactID)
	}
	return false
}

func ownedByIssue(result displaymodel.SearchResult, key string) bool {
	return (result.Kind == "issue" && result.ID == key) || (result.Owner.Kind == "issue" && result.Owner.Key == key)
}

func (input RelatedInput) excludes(result displaymodel.SearchResult) bool {
	if input.Source.owns(result) {
		return true
	}
	if input.ExcludeIssue != "" && ownedByIssue(result, input.ExcludeIssue) {
		return true
	}
	for _, key := range input.ExcludeIssues {
		if ownedByIssue(result, key) {
			return true
		}
	}
	return false
}

func (input RelatedInput) excluded() []string {
	owners := make([]string, 0, len(input.ExcludeIssues)+3)
	if input.Source.AskID != "" {
		owners = append(owners, "ask:"+input.Source.AskID)
	}
	if input.Source.IssueKey != "" {
		owners = append(owners, "issue:"+input.Source.IssueKey)
	}
	if input.Source.ArtifactID != "" {
		owners = append(owners, "document:"+input.Source.ArtifactID)
	}
	if input.ExcludeIssue != "" {
		owners = append(owners, "issue:"+input.ExcludeIssue)
	}
	for _, key := range input.ExcludeIssues {
		owners = append(owners, "issue:"+key)
	}
	if len(owners) == 0 {
		return nil
	}
	return owners
}
