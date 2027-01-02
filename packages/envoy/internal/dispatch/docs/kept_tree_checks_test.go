package docs

import (
	"fmt"
	"io"
	"os"
	"sync"
)

const keptTreeProblemsTold = 10

var (
	keptTreeProblemsMu sync.Mutex
	keptTreeProblems   []string
)

func addKeptTreeProblem(problem string) {
	keptTreeProblemsMu.Lock()
	defer keptTreeProblemsMu.Unlock()
	keptTreeProblems = append(keptTreeProblems, problem)
}

func takeKeptTreeProblems() []string {
	keptTreeProblemsMu.Lock()
	defer keptTreeProblemsMu.Unlock()
	problems := keptTreeProblems
	keptTreeProblems = nil
	return problems
}

func reportKeptTreeProblems() bool { return tellKeptTreeProblems(os.Stderr, takeKeptTreeProblems()) }

func tellKeptTreeProblems(out io.Writer, problems []string) bool {
	for _, problem := range problems[:min(len(problems), keptTreeProblemsTold)] {
		fmt.Fprintln(out, "docs: an edit took blocks from its room's tree that its copy does not hold:", problem)
	}
	return len(problems) > 0
}
