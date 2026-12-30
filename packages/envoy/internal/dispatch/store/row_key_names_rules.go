package store

import "regexp"

// keyNamesException is a place whose names may lack their project among the row's keys, and the rule that allows it. Table
// and Place are patterns for the whole name, and an empty one means any.
type keyNamesException struct {
	Table, Place, Kind, Rule string
}

const (
	hiddenAgentRule  = "an answer names an agent only to a reader who sees the agent's projects"
	hiddenParentRule = "a reader gets an issue's parent only by the parent's own row"
	hiddenTeamRule   = "an answer leaves out an attempt whose team is of a project that the reader does not see"
	agentFileRule    = "an agent's file has the project of its newest version, and each version that of its own writer"
	typedTextRule    = "a text that somebody typed shows each reader of its item what was typed"
	pullWordsRule    = "an answer takes a hidden issue's name out of a pull request's title"
)

var keyNamesExceptions = []keyNamesException{
	{Kind: "actor", Rule: hiddenAgentRule},
	{Kind: "session", Rule: hiddenAgentRule},
	{Table: "artifact_versions|document_indexed_versions|document_block_texts|definitions", Place: "artifact_id", Kind: "agent file", Rule: agentFileRule},
	{Table: "issue_external_links", Place: `(\[.*\]\.)?url`, Kind: "pull request", Rule: typedTextRule},
	{Table: "issues", Place: `title|title_lexemes\[\]|labels\[\]`, Rule: typedTextRule},
	{Table: "issue_folds", Place: "title_folded", Rule: typedTextRule},
	{Table: "comments|messages|broadcasts|post_body_history|handoffs|search_text_versions", Place: "body", Rule: typedTextRule},
	{Table: "comments|asks", Place: `anchor\.quote`, Rule: typedTextRule},
	{Table: "comments", Place: `suggestion\..*`, Rule: typedTextRule},
	{Table: "asks", Place: `(\[.*\]\.)?(question|(options\[\]|answer|resolution)(\..*)?)`, Rule: typedTextRule},
	{Table: "artifact_versions", Place: "markdown|summary", Rule: typedTextRule},
	{Table: "artifacts", Place: `(\[.*\]\.)?(name|slug|ref_key)`, Rule: typedTextRule},
	{Table: "file_text|(ask|comment|document)_block_texts", Place: "text", Rule: typedTextRule},
	{Table: "(ask|comment|document|message)_blocks", Place: `(\[.*\]\.)?excerpt`, Rule: typedTextRule},
	{Table: "search_items", Place: `(\[.*\]\.)?(name|text)`, Rule: typedTextRule},
	{Table: "embeddings", Place: `(\[.*\]\.)?text_snapshot`, Rule: typedTextRule},
	{Table: "refs", Place: `(\[.*\]\.)?excerpt_text`, Rule: typedTextRule},
	{Table: "components", Place: "title|prose", Rule: typedTextRule},
	{Table: "issue_components|check_result_retractions|near_copy_checks|artifact_reviews", Place: `(\[.*\]\.)?(reason|title|spec)`, Rule: typedTextRule},
	{Table: "check_results", Place: "run|observed|negative_control", Rule: typedTextRule},
	{Table: "workflow_run_reports", Place: "summary|rating_reason|historical_body", Rule: typedTextRule},
	{Table: "going_requests|going_runs", Place: `(\[.*\]\.)?(words|line)`, Rule: typedTextRule},
	{Table: "session_titles", Place: "title", Rule: typedTextRule},
	{Table: "events", Place: `(\[.*\]\.)?payload\.(.*\.)?(title|body|text|question|reason|summary|markdown|spec|quote|excerpt|name|words)(\[\])?`, Rule: typedTextRule},
	{Table: "pull_request_heads|delivery_pull_requests", Place: "title", Rule: pullWordsRule},
	{Table: "issues", Place: "parent_key", Kind: "issue", Rule: hiddenParentRule},
	{Table: "workflow_task_(attempts|take_requests)", Place: "team_project", Kind: "project", Rule: hiddenTeamRule},
}

var keyNamesPatterns = func() (patterns [][2]*regexp.Regexp) {
	for _, exception := range keyNamesExceptions {
		patterns = append(patterns, [2]*regexp.Regexp{wholeName(exception.Table), wholeName(exception.Place)})
	}
	return patterns
}()

func wholeName(pattern string) *regexp.Regexp {
	if pattern == "" {
		pattern = ".*"
	}
	return regexp.MustCompile(`^(?:` + pattern + `)$`)
}

func keyNamesRule(table, place, kind string) string {
	for index, exception := range keyNamesExceptions {
		if (exception.Kind == "" || exception.Kind == kind) && keyNamesPatterns[index][0].MatchString(table) && keyNamesPatterns[index][1].MatchString(place) {
			return exception.Rule
		}
	}
	return ""
}
