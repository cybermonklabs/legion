package indexupkeep

type Outcome string

const (
	OutcomeCompleted           Outcome = "completed"
	OutcomeCompletedFound      Outcome = "completed_found"
	OutcomeCancelled           Outcome = "cancelled"
	OutcomeTerminated          Outcome = "terminated"
	OutcomeRestart             Outcome = "restart"
	OutcomeFailure             Outcome = "failure"
	OutcomeUnfinished          Outcome = "unfinished"
	OutcomeUnknown             Outcome = "unknown"
	OutcomeSharedMemoryRefused Outcome = "shared_memory_refused"
	OutcomeRunning             Outcome = "running"
)

type Evidence struct {
	Statement            Statement
	KeyHeld              bool
	Responded            bool
	Err                  error
	Parallel             bool
	InstanceStartChanged bool
	OIDChanged           bool
	OwnVacuumCounted     bool
	StatementTimeout     bool
}

func Classify(e Evidence) Outcome { return "" }
