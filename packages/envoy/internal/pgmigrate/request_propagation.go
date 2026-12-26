package pgmigrate

import "slices"

var timeoutConditions = [][]string{
	{"lock_not_available", "55P03", "object_not_in_prerequisite_state", "55000", "others"},
	{"query_canceled", "57014", "operator_intervention", "57000"},
}

func bodyNode(value any, name string) map[string]any {
	node, _ := value.(map[string]any)
	inner, _ := node[name].(map[string]any)
	return inner
}

func timeoutsEscape(exceptions any) bool {
	if exceptions == nil {
		return true
	}
	handlers, ok := bodyNode(exceptions, "PLpgSQL_exception_block")["exc_list"].([]any)
	if !ok || len(handlers) == 0 {
		return false
	}
	for _, conditions := range timeoutConditions {
		for _, item := range handlers {
			handler := bodyNode(item, "PLpgSQL_exception")
			matched, resolved := handlerMatches(handler["conditions"], conditions)
			if !resolved || matched && !bareRaise(handler["action"]) {
				return false
			}
			if matched {
				break
			}
		}
	}
	return true
}

func handlerMatches(value any, conditions []string) (matched, resolved bool) {
	items, _ := value.([]any)
	resolved = len(items) != 0
	for _, item := range items {
		name, _ := bodyNode(item, "PLpgSQL_condition")["condname"].(string)
		matched = matched || slices.Contains(conditions, name)
		resolved = resolved && name != "" && name != "00000"
	}
	return matched, matched || resolved
}

func bareRaise(value any) bool {
	action, _ := value.([]any)
	if len(action) != 1 {
		return false
	}
	raise := bodyNode(action[0], "PLpgSQL_stmt_raise")
	for key := range raise {
		if key != "lineno" && key != "elog_level" {
			return false
		}
	}
	return raise != nil
}

func (r *lockBodyReader) underHandlers(catches bool, visit func() error) error {
	outer := r.catches
	r.catches = outer || catches
	defer func() { r.catches = outer }()
	return visit()
}
