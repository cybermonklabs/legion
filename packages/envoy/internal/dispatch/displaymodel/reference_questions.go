package displaymodel

// ReferenceQuestions are the questions in the blocks of a document.
type ReferenceQuestions struct {
	Document  string              `json:"document"`
	Questions []ReferenceQuestion `json:"questions"`
}

// ReferenceQuestion is a block that asks something, with its ask and the ask's reference.
type ReferenceQuestion struct {
	BlockID   string `json:"block_id"`
	Ask       string `json:"ask"`
	Reference string `json:"reference"`
}
