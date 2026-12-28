package model

// DispatchLimits is what GET /api/v1/limits and GET /api/v2/limit-set answer: the bounds the server
// holds a write to, each read from the constant that enforces it. Fields named Units count
// UTF-16 code units; fields named Bytes count UTF-8 bytes.
type DispatchLimits struct {
	BlockUnits           int   `json:"block_units"`
	ItemBlocks           int   `json:"item_blocks"`
	AskOptions           int   `json:"ask_options"`
	AskUnits             int   `json:"ask_units"`
	AskQuestionUnits     int   `json:"ask_question_units" description:"Maximum length in UTF-16 code units of a question submitted to an ask creation endpoint."`
	ApprovalSummaryUnits int   `json:"approval_summary_units" description:"Maximum length in UTF-16 code units of a summary submitted to an approval request endpoint."`
	EventBodyUnits       int   `json:"event_body_units"`
	RequestBytes         int64 `json:"request_bytes"`
	DocumentBytes        int   `json:"document_bytes"`
	HandoffBytes         int   `json:"handoff_bytes"`
}
