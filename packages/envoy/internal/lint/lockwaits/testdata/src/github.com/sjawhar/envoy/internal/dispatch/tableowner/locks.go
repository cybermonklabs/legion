package tableowner

func distinctAnswers() (string, string) {
	return `select body from messages where id = $1 for update`, `select target from messages where id = $1 for update`
}

func duplicateAnswer() string {
	return `select body from messages where id = $1 for update`
}

func unknownReason() string {
	return `select body from messages where id = $1 for update`
}
