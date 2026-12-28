package model

// DispatchLimits is what GET /api/v1/limits answers, and what GET /api/v2/limit-set answers beside
// an upload's file cap (DispatchLimitSet): the bounds the server holds a write to, each read from
// the constant that enforces it. Fields named Units count UTF-16 code units; fields named Bytes
// count UTF-8 bytes.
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

// DispatchLimitSet is what GET /api/v2/limit-set answers: every bound DispatchLimits names, and
// FileBytes, the largest file the server stores, with FileTooLarge, the words it refuses a larger
// upload with, which name the deployment's place for larger files where it has one. A client
// can read them to refuse such a file before it sends it.
type DispatchLimitSet struct {
	DispatchLimits
	FileBytes    int64  `json:"file_bytes"`
	FileTooLarge string `json:"file_too_large"`
}
