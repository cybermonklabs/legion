package docs

var contracts struct{ ExpectsReplyNone bool }

func falseReplies() (bool, bool) {
	named := contracts.ExpectsReplyNone //nolint:expectsreply
	bare := contracts.ExpectsReplyNone  //nolint
	return named, bare
}
