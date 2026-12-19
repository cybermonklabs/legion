package docs

// seedBlocks writes a projected table directly, as a test does on purpose.
func seedBlocks(exec func(string, ...any)) {
	exec(`insert into document_blocks (artifact_id) values ($1)`) // allowed: a test file
}
