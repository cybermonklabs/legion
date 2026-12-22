package metrics

// Population is what the facts are computed from.
type Population struct {
	Issues []string
}

// ReadProject computes a project's population, which no file of the read path calls.
func ReadProject(project string) Population {
	return Population{Issues: []string{project}} // allowed: a file off the read path
}

// Compute computes the facts of a population.
func Compute(p Population) IssueFacts {
	return IssueFacts{WorkHours: float64(len(p.Issues))} // allowed: a file off the read path
}
