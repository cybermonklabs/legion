package legionfacts

import "time"

// ReadOpen reads the open rows and closes each at the read's clock.
func ReadOpen(rows map[string]Row, at time.Time) (map[string]Row, time.Duration) {
	start := time.Now()
	for key, row := range rows {
		rows[key] = row.At(at) // allowed: the close of each read row at the read's clock
	}
	return rows, time.Since(start) // allowed: a length that names no stored fact
}

// ReadShownClosed computes the facts on the read path: the plant's shape in legionfacts' own
// files.
func ReadShownClosed(project string) Row {
	return ComputeProject(project) // want `^boardreadpath: the board's read path computes a fact \(a call of ComputeProject\): the board reads the facts the consumer stored \(legionfacts\.ReadOpen, ReadShownClosed\) and closes each open part at the read's own clock, and computes none on the request path$`
}

// ReadAll computes the facts of every project on the read path, by the bare name.
func ReadAll() []Row {
	return Compute() // want `^boardreadpath: the board's read path computes a fact \(a call of Compute\):`
}
