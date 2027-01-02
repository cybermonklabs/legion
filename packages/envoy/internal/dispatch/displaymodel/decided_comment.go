package displaymodel

// DecidedComment is a comment after the decision on its suggestion.
type DecidedComment struct {
	CommentItem
	Lost bool `json:"lost,omitempty" description:"True where the accepted text is gone again: a change made at the same time took it out of the live document after the version that holds it was written. The accept stands, and the caller reads the document again. Left out otherwise."`
}
