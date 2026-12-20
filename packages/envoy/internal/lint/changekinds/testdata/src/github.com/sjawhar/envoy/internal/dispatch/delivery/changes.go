// Package delivery declares the kinds of change its writers log.
package delivery

// The kinds of change.
const (
	ChangeKindPullRequest                        = "pull_request"                 // allowed: a kind the census names, declared with a string literal
	ChangeKindRun                                = `run`                          // allowed: a raw string literal is a string literal too
	ChangeKindIssueFacts, ChangeKindIssueFilings = "issue_facts", "issue_filings" // allowed: two kinds of one spec, each with its own literal
	ChangeKindPlanted                            = "planted"                      // want `^changekinds: ChangeKindPlanted is a kind of change that changeKinds does not name, so the test of the change log's check constraint never holds the constraint to it: add it to the census$`
	ChangeKindJoined                             = "run" + "_job"                 // want `^changekinds: ChangeKindJoined is declared with "run" \+ "_job", which is no string literal: declare it with the string literal of the kind it is$`
	ChangeKindCopy                               = ChangeKindRun                  // want `^changekinds: ChangeKindCopy is declared with ChangeKindRun, which is no string literal`
	ChangeKindRepeat                                                              // want `^changekinds: ChangeKindRepeat declares no value of its own: declare it with the string literal of the kind it is$`
)

// RunKindDeploy is the kind of a run, no kind of change.
const RunKindDeploy = "deploy" // allowed: a constant whose name is no kind's

// ChangeKindVariable is a variable, no kind of change.
var ChangeKindVariable = "variable" // allowed: a variable is no constant of a kind

// localKind declares a constant of a kind's name inside a function.
func localKind() string {
	const ChangeKindLocal = "local" // allowed: a constant declared in a function is no kind of the package
	return ChangeKindLocal
}
