package store

// attachMeaningVectorPartitionInTx moves vector rows into a partition it names at run time.
func attachMeaningVectorPartitionInTx(exec func(string, ...any), child string) {
	exec(`insert into ` + child + ` select * from meaning_vectors_default`) // allowed: a writer itemwriters.ItemRowWriters names, of a table the rule cannot read
}
