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
)

var keyNamesExceptions = []keyNamesException{
	{Kind: "actor", Rule: hiddenAgentRule},
	{Kind: "session", Rule: hiddenAgentRule},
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
