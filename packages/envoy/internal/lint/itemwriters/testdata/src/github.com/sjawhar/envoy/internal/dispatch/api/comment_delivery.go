package api

func answerCommentDelivery(exec func(string, ...any)) {
	exec(`update comments set answered = true where id = $1`)
}
