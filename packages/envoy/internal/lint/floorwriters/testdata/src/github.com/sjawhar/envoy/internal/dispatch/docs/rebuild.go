package docs

// RebuildDocument is listed and stores nothing any more.
func (s *Service) RebuildDocument() error { // want `^floorwriters: floorwriters\.Callers names docs/rebuild\.go#Service\.RebuildDocument calling RebuildTx, which it calls nowhere: drop the entry, or name the declaration that calls it now$`
	return nil
}
