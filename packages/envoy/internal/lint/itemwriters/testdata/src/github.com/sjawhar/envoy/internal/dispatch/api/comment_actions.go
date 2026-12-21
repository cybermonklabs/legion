package api

func commentActionInTry(exec func(string, ...any)) {
	exec(`update comments set resolved = true where id = $1`)
}

func editCommentInTry(exec func(string, ...any)) {
	exec(`update comments set body = $2 where id = $1`)
}

func recordOrphanedCommentAnchor(exec func(string, ...any)) {
	exec(`update comment_block_state set owed_at = now() where comment_id = $1`)
}

func reopenCommentInTry(exec func(string, ...any)) {
	exec(`update comments set resolved = false where id = $1`)
}
