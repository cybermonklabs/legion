package api

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/journal"
)

// journalStep keeps key in the journal, whose helpers each write a file and nothing else: each
// write reports, wherever the walk meets it. A method of an unexported name runs a type of its
// own package, a value of an *os.File runs its method, and an interface no code makes a value of,
// but in a package only tests import (journaltest), is one only main wires in, which reports; one
// the census table names the types of runs each of them, as main makes it (journal.Pace). No
// route runs a type of a package only tests import, nor one a test file declares: journaltest's
// sink, which runs the method it embeds, and the stepNamer of api's test file (nameStep).
func journalStep(key string) error {
	journal.Note(key)
	journal.Open().Take(key)
	journal.MarkStep(nil, key)
	journal.Wait(nil)
	journal.Pace(nil)
	nameStep(nil)
	endCutStep()
	return firstError(journal.Drop(), journal.New().Mark(key), journal.Flush(nil), runStep(readStepRow))
}

// stepNamer names a step by a method of an unexported name, which only package api's types have:
// the one that has it is a test file's.
type stepNamer interface {
	stepName() string
}

// nameStep names a step where v is a stepNamer.
func nameStep(v any) string {
	if namer, ok := v.(stepNamer); ok {
		return namer.stepName()
	}
	return ""
}

// runStep runs step, which each caller hands: the judge hands readStepRow, which reads, and the
// handler of another route hands writeStepRow, which writes. Its call of step runs what the call
// the walk came through hands, so the walk never enters writeStepRow.
func runStep(step func() error) error {
	return step()
}

func readStepRow() error {
	_, err := sharedPool.Exec(context.Background(), `select 1`)
	return err
}

func writeStepRow() error {
	_, err := sharedPool.Exec(context.Background(), `insert into step_rows (key) values ('row')`)
	return err
}
