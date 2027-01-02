//go:build !natslive

package slice

type holds struct{}

func (holds) copyDue(string, uint64) {}

func (holds) copyAnswered(string, uint64) {}

func (holds) listPassed(uint64) {}

func (holds) newestDue(string) {}

func (holds) mailDue(uint64) {}

func (holds) logDue(uint64) {}

func (holds) mailCounted(string) {}

func (holds) compareDue(string) {}

func (holds) missingDue(string) {}
