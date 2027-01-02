package verification

// DecidedPR is one deciding pull request at a head, as the check run names it.
type DecidedPR struct {
	Repo     string // owner/name, lower case
	Number   int
	Issue    string // "" where no issue owns the pull request
	Private  bool   // the issue's project is private (projects.visibility = 'private')
	Revision int64  // its stored decision's revision
	Decision Decision
}

// CheckRunText gives the conclusion ("success" or "failure"), title and summary of the one
// Dispatch verification run at a head that prs decide.
func CheckRunText(prs []DecidedPR) (conclusion, title, summary string) {
	return "", "", ""
}
