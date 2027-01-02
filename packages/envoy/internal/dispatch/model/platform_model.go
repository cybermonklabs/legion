package model

// DispatchLimits is what GET /api/v1/limits answers: the bounds the server holds a write to, each
// read from the constant that enforces it. Fields named Units count UTF-16 code units; fields named
// Bytes count UTF-8 bytes.
type DispatchLimits struct {
	BlockUnits           int   `json:"block_units" description:"Maximum length in UTF-16 code units of one block of a body."`
	ItemBlocks           int   `json:"item_blocks" description:"Maximum number of blocks in a body."`
	AskOptions           int   `json:"ask_options" description:"Maximum number of options of an ask."`
	AskUnits             int   `json:"ask_units" description:"Maximum length in UTF-16 code units of an ask's question and its options' labels and descriptions together."`
	AskQuestionUnits     int   `json:"ask_question_units" description:"Maximum length in UTF-16 code units of a question submitted to an ask creation endpoint."`
	ApprovalSummaryUnits int   `json:"approval_summary_units" description:"Maximum length in UTF-16 code units of a summary submitted to an approval request endpoint."`
	EventBodyUnits       int   `json:"event_body_units" description:"Maximum length in UTF-16 code units of a body that an event carries whole."`
	RequestBytes         int64 `json:"request_bytes" description:"Maximum size in bytes of a JSON request body, where the route sets no limit of its own."`
	DocumentBytes        int   `json:"document_bytes" description:"Maximum size in bytes of a Markdown document."`
	HandoffBytes         int   `json:"handoff_bytes" description:"Maximum size in bytes of the decoded body of a handoff."`
}

// DispatchLimitSet is what GET /api/v2/limit-set answers: every bound DispatchLimits names, and
// FileBytes, the largest file the server stores, with FileTooLarge, the words it refuses a larger
// upload with, which name the deployment's place for larger files where it has one. A client
// can read them to refuse such a file before it sends it.
type DispatchLimitSet struct {
	DispatchLimits
	FileBytes    int64  `json:"file_bytes" description:"Maximum size in bytes of a file that an upload may hold."`
	FileTooLarge string `json:"file_too_large" description:"The words this server refuses a larger upload with. They name the deployment's place for larger files where it has one."`
}
