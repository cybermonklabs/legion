package asof_test

// commentCreatedTypes and commentCreatedList are asof/shadows_asks.go's, frozen once for the asks,
// ask_followers, comments and comment_deliveries oracles, which each read them.
var commentCreatedTypes = []string{"comment.created", "comment.answered"}

var commentCreatedList = sqlList(commentCreatedTypes)
