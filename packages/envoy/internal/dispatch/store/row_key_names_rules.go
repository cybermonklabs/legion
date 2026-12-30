package store

import "regexp"

// keyNamesException is a place whose names may lack their project among the row's keys, and the rule that allows it. Table
// and Place are patterns for the whole name.
type keyNamesException struct{ Table, Place, Kind, Rule string }

var keyNamesExceptions = []keyNamesException{}

func keyNamesRule(table, place, kind string) string {
	for _, exception := range keyNamesExceptions {
		if matchesWhole(exception.Table, table) && matchesWhole(exception.Place, place) && (exception.Kind == "" || exception.Kind == kind) {
			return exception.Rule
		}
	}
	return ""
}

func matchesWhole(pattern, text string) bool {
	return regexp.MustCompile(`^(?:` + pattern + `)$`).MatchString(text)
}
