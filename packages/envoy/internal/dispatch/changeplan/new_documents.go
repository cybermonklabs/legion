package changeplan

const newDocumentQuestion = "Does `request` ask to write a whole new document, such as a plan, a design, a runbook, a proposal or notes, from what it describes? Answer no when it asks to change a document that exists, to file an issue, or to comment."

func (p *planner) newDocument(intent) error {
	return p.missing("I cannot write a new document yet. I can suggest changes to a document that exists.")
}
