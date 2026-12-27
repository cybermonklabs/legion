// Package delivery holds the heads reads of the results path, the registry's names, and each
// fault the rule names.
package delivery

import "sync"

// HeadAnswers is one request's answers: an answer shape.
type HeadAnswers struct{ heads map[string]string }

// BranchCarry is another shape, which holds the request's answers as a shape may.
type BranchCarry struct{ answers HeadAnswers } // allowed: a shape holds answers for its request

// CommitPulls is one read-through's answer.
type CommitPulls struct{ pulls []int }

// headsStatement is one read whole, in its two forms.
type headsStatement struct{ writer, readOnly string }

// query runs the statement over the stored rows with the request's answers laid on.
func (s headsStatement) query(answers HeadAnswers) string { return s.writer + s.readOnly }

const (
	headsAttributedQuery = "select head from pull_request_heads where issue = $1"
	headStoredAtQuery    = "select checked_at from pull_request_heads where repo = $1"
	mergeInQuery         = "select merged from pull_request_heads where branch = $1"
	landingQuery         = "select landed from pull_request_heads where sha = $1"
	newestQuery          = "select head from pull_request_heads order by checked_at desc limit 1"
	mergeOfIssueQuery    = "select merged from pull_request_heads where issue = $1"
)

// Attributor runs the attributed reads.
type Attributor struct {
	headsRead headsStatement
}

// NewAttributor builds the read's statement into the attributor, and runs nothing.
func NewAttributor() *Attributor {
	return &Attributor{headsRead: headsStatement{writer: headsAttributedQuery}} // allowed: a constructor that stores the statement runs none
}

// HeadsAttributedTo runs the attributed read, through its statement field.
func (a *Attributor) HeadsAttributedTo(answers HeadAnswers) string { // allowed: a registered read
	return a.headsRead.query(answers)
}

// ReadCloseFacts runs the attributed read and the issue's merges inside one statement of its own.
func ReadCloseFacts() string { // allowed: snapshotReaders names it for both statements
	return "with heads as (" + headsAttributedQuery + "), merged as (" + mergeOfIssueQuery + ") select 1"
}

// HeadStoredAt runs its one statement.
func HeadStoredAt(answers HeadAnswers) string {
	return headsStatement{writer: headStoredAtQuery}.query(answers)
}

// MergeIn runs its statement through an unexported helper.
func MergeIn(answers HeadAnswers) string { return mergeIn(answers) }

func mergeIn(answers HeadAnswers) string { // allowed: registered in answeredReads
	return headsStatement{writer: mergeInQuery}.query(answers)
}

// LandingOf names its statement nowhere.
func LandingOf(answers HeadAnswers) string { // want `^headsreads: LandingOf does not run landingQuery, the one statement of the read LandingOf$`
	return answers.heads["landing"]
}

// sender sends a read's statement: a call through it names no type of the package.
type sender interface{ send() string }

// newestSender sends the newest head's statement.
type newestSender struct{}

func (newestSender) send() string { return newestQuery }

// NewestPullRequestHead runs its statement through an interface's method, which the rule reads
// as every method of that name.
func NewestPullRequestHead(s sender, answers HeadAnswers) string { // allowed: its statement is reached through newestSender.send, a method of the name it calls
	return s.send() + answers.heads["newest"]
}

// Caller reaches a statement only through its read's own function.
func Caller() string { return HeadStoredAt(HeadAnswers{}) } // allowed: through the read's one function

// ShortcutHeadStoredAt is a second entry point of HeadStoredAt's read.
func ShortcutHeadStoredAt() string { // want `^headsreads: ShortcutHeadStoredAt runs headStoredAtQuery, the one statement of the read HeadStoredAt, and not through HeadStoredAt: it is a second entry point of the read, which a caller can pick in place of the other\. Give the read one function, which a writer calls with no answers$`
	return headStoredAtQuery
}

// ViaHelper reaches MergeIn's statement through a helper.
func ViaHelper() string { return helper() } // want `^headsreads: ViaHelper runs mergeInQuery, the one statement of the read mergeInQuery, and not through MergeIn`

func helper() string { return mergeInQuery } // allowed: an unexported function is no entry point

// secondCopy takes the request's answers and the registry names it nowhere.
func secondCopy(answers *HeadAnswers) string { // want `^headsreads: secondCopy takes the request's answers as HeadAnswers, and the registry names it nowhere \(resultsHeadsReads, answeredReads\): it is a second copy of a writer's read, which no test holds to the writer's statement\. Run the read's one statement instead, through the read's one function$`
	return answers.heads["head"]
}

// readAgain is a method that takes them.
func (a *Attributor) readAgain(answers map[string]HeadAnswers) {} // want `^headsreads: Attributor\.readAgain takes the request's answers as HeadAnswers, and the registry names it nowhere`

// answerMemory keeps the request's answers past it.
type answerMemory struct { // want `^headsreads: the type answerMemory holds HeadAnswers, so it keeps answers past the request that read them\. A read-only results read keeps nothing after its request \(plan D32\): pass the answers to that request's reads alone$`
	last []HeadAnswers
}

// nested keeps them through answerMemory.
type nested struct{ memory *answerMemory } // want `^headsreads: the type nested holds answerMemory, so it keeps answers`

// remember takes a kept type.
func remember(memory *answerMemory) {} // want `^headsreads: remember takes answers kept across requests, in answerMemory \(plan D32\)$`

// recall takes one as its receiver.
func (n nested) recall() {} // want `^headsreads: nested\.recall takes answers kept across requests, in nested \(plan D32\)$`

// Branches is held for the process.
type Branches struct {
	mu          sync.Mutex
	known       map[string]string
	lastAnswers map[string]bool // want `^headsreads: Branches holds lastAnswers, which processHolds does not name: the server holds a Branches for the process, so the field keeps what it holds across requests\. A read-only results read keeps nothing after its request \(plan D32\): carry what it learns for that request alone \(HeadAnswers, BranchCarry\)$`
}

// CommitPullReads is held for the process, with an embedded mutex.
type CommitPullReads struct {
	sync.Mutex // allowed: an embedded field the census names by its type's name
	notBefore  map[string]int
}

// notStruct is named by processHolds and is no struct.
type notStruct int // want `^headsreads: processHolds names notStruct, which is no struct$`
