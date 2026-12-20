package graphstore

// WriteRun writes a run's node from its row.
func WriteRun(batch any) error {
	return Write(batch) // allowed: a listed site
}
