package store

// MeaningGraphKind is one of the HNSW graphs that each project's partition of meaning_vectors
// holds. The issue, ask and message graphs are partial on their kind over the stored prefix; a
// partial build is not a safe concurrent build, which these minutes-long builds accept. The
// document and comment graphs index a bits column that is null on every other kind and on a row
// marked text_repeat, so they need no predicate and their hours-long builds stay safe.
type MeaningGraphKind struct {
	Key string
	// VectorKind is meaning_vectors.kind of the rows the graph holds.
	VectorKind string
	// NodeKinds are the node kinds of the refs registry whose rows the graph holds, the blocks a
	// window covers among them, since a page names those through the registry.
	NodeKinds []string
	Column    string
	OpClass   string
	// Predicate is the build's where clause, "" for a graph with none.
	Predicate string
	// ExactBound is the slice size in copies up to which a slice is read exactly.
	ExactBound int
	// BytesPerRow is the build memory a row takes, measured at m 16 and ef_construction 64.
	BytesPerRow int
	// L is how many rows each walk hands up, and D how many the merge of every walk keeps, in a
	// search of more than one project.
	L, D int
	// OneProjectDepth is L, D and hnsw.ef_search in a search of one project.
	OneProjectDepth int
	// LeavesOut lists the graphstore visibilities whose rows the graph never holds. A visibility
	// that splits a project's readers and that the store admits for one of NodeKinds must be here,
	// with the column that marks it in meaning_vectors, or a reader could reach rows it may not read
	// through the graph.
	LeavesOut []string
	// FilteredExactWindows is T: the most windows a code read of a filtered slice of the kind
	// ranks, where the slice's complete count is at most T. Zero on a kind with no filtered slice.
	FilteredExactWindows int64
	// FilteredPassRows is R: the most live rows the kind's filtered count pass reads.
	FilteredPassRows int64
	// FilteredScanTuples is hnsw.max_scan_tuples in a filtered walk of the kind's graph.
	FilteredScanTuples int
}

// MeaningGraphKinds lists the graph kinds in the order the meaning arms run: issue, ask, message,
// document, comment.
var MeaningGraphKinds = []MeaningGraphKind{
	{
		Key: "issue", VectorKind: "issue", NodeKinds: []string{"issue"},
		Column: "embedding_prefix", OpClass: "halfvec_cosine_ops", Predicate: "kind = 'issue'",
		ExactBound: 5100, BytesPerRow: 2769, L: 150, D: 400, OneProjectDepth: 400,
	},
	{
		Key: "ask", VectorKind: "ask_part", NodeKinds: []string{"ask", "ask_block"},
		Column: "embedding_prefix", OpClass: "halfvec_cosine_ops", Predicate: "kind = 'ask_part'",
		ExactBound: 6590, BytesPerRow: 2769, L: 150, D: 400, OneProjectDepth: 400,
	},
	{
		Key: "message", VectorKind: "message_block", NodeKinds: []string{"message", "message_block"},
		Column: "embedding_prefix", OpClass: "halfvec_cosine_ops", Predicate: "kind = 'message_block'",
		ExactBound: 11669, BytesPerRow: 2769, L: 200, D: 400, OneProjectDepth: 1000,
	},
	{
		Key: "document", VectorKind: "document_block", NodeKinds: []string{"artifact", "block"},
		Column: "document_bits", OpClass: "bit_hamming_ops",
		ExactBound: 10000, BytesPerRow: 845, L: 1000, D: 3000, OneProjectDepth: 1700,
		FilteredExactWindows: 50000, FilteredPassRows: 1856, FilteredScanTuples: 1,
	},
	{
		Key: "comment", VectorKind: "comment_block", NodeKinds: []string{"comment", "comment_block"},
		Column: "comment_bits", OpClass: "bit_hamming_ops",
		ExactBound: 10000, BytesPerRow: 845, L: 3000, D: 3000, OneProjectDepth: 3000,
		FilteredExactWindows: 71428, FilteredPassRows: 32407, FilteredScanTuples: 1,
	},
}

// MeaningGraphKindOf answers the graph kind whose Key is key.
func MeaningGraphKindOf(key string) (MeaningGraphKind, bool) {
	for _, kind := range MeaningGraphKinds {
		if kind.Key == key {
			return kind, true
		}
	}
	return MeaningGraphKind{}, false
}

// MeaningGraphName names the graph of kind key on a partition of meaning_vectors, such as
// meaning_vectors_p_infra_issue_hnsw. A project key holds no underscore, so no graph's name is
// another partition's name with a suffix.
func MeaningGraphName(partition, key string) string {
	return partition + "_" + key + "_hnsw"
}
