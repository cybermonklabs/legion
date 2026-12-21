package pmdoc // want package:`kept restoresApprovedText, rollWindowAskAttributes\}$`

// Node is a block of a document.
type Node struct{}

func rollWindowAskAttributes(twoBuilds bool) func(*Node) bool { // allowed: it opens with its fleet guard, in pmdoc
	if !twoBuilds {
		return nil
	}
	return func(*Node) bool { return true }
}

func restoresApprovedText(markdown string) bool { return markdown != "" } // allowed: a kept function in pmdoc
