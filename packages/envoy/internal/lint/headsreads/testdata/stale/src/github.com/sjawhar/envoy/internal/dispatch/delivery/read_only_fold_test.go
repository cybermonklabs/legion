package delivery

type resultsHeadsRead struct {
	read      string
	function  string
	statement string
	text      string
}

var resultsHeadsReads = []resultsHeadsRead{
	{read: "headsAttributedQuery", function: "Attributor.HeadsAttributedTo", statement: "headsAttributedQuery", text: headsAttributedQuery},
	{read: "mergeOfIssueQuery", function: "Attributor.MergeOfIssue", statement: "mergeOfIssueQuery", text: mergeOfIssueQuery},
}

var answeredReads = []string{}

var answerShapes = []string{"HeadAnswers", "BranchCarry", "CommitPulls"}

var processHolds = map[string][]string{}
