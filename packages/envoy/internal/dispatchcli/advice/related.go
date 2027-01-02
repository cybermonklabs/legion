package advice

// DecisionSupportLine is the line before asking a person.
const DecisionSupportLine = ""

// Check is the context of a related-item check.
type Check struct {
	Project string
	Text    string
	Link    func(string) string
	Answers map[string][]string
}

// RelatedCheckLines renders one related-item check.
func RelatedCheckLines(s *Suggestions, c Check) []string { return nil }

// DecisionBlockLines renders the checks of the new ask blocks.
func DecisionBlockLines(a *Advice, c Check) []string { return nil }

// DeclinedAskLines names the declined questions of issue.
func DeclinedAskLines(a *Advice, issue string, link func(string) string) []string { return nil }
