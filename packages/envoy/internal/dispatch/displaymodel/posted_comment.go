package displaymodel

// PostedComment is the comment that a request wrote, with what its writer hears beside it.
type PostedComment struct {
	CommentItem
	WriterHears
}

// WriterHears is what the answer to a comment's post says beside the comment.
type WriterHears struct {
	AskWaitingOn string       `json:"ask_waiting_on,omitempty" doc:"Whom the question waits on since this comment, human or agent. Left out of a comment that stands under no open question."`
	People       []string     `json:"people,omitempty" doc:"The people whom the comment names and who hear of it."`
	JoinedThread string       `json:"joined_thread,omitempty" doc:"The first comment of the thread that the calling session follows since this comment. Left out where it followed the thread before, under a question and for a person."`
	Under        string       `json:"under,omitempty" doc:"The dispatch:// address of the node that the comment stands under. Left out where the request names none, and where that node is a question or a comment, which the comment then answers."`
	Advice       *WriteAdvice `json:"advice,omitempty"`
}
