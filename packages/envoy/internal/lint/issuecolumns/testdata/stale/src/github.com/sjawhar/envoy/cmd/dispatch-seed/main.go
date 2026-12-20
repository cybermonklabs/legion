package main // want `^issuecolumns: the rule finds no write of an issue's status, labels or parent in cmd/dispatch-seed/, which issuecolumns\.Writers names`

// main seeds only titles now.
func main() {
	exec := func(string, ...any) {}
	exec("insert into issues (key, title) values ($1, $2)")
}
