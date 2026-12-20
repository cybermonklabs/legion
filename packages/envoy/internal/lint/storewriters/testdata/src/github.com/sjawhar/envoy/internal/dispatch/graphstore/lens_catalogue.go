package graphstore

// AddLensKind adds one kind to the lens catalogue.
func AddLensKind(batch any) error {
	return Write(batch) // allowed: a listed site
}
