// Package docs stands in for the document service: its interface, its service and a plain
// function that writes through the interface, as docs.WriteDocumentText writes an upload's text.
package docs

type API interface {
	ApplyOps(artifactID string) error
}

// store is where the service writes.
type store interface {
	Write(artifactID string) error
}

type Service struct{ store store }

func (s *Service) ApplyOps(artifactID string) error { return s.store.Write(artifactID) }

func (s *Service) RebuildDocument(artifactID string) error { return s.store.Write(artifactID) }

func (s *Service) SeedText(artifactID string) error { return s.store.Write(artifactID) }

// Publish is a method of the service that writes a version: the walk enters no method of docs.
func (s *Service) Publish(artifactID string) error {
	return s.ApplyOps(artifactID) // allowed: the walk enters no method of docs
}

// WriteText writes through the interface in a function literal, as an upload writes its text.
func WriteText(documents API, artifactID string) error {
	return inLedger(func() error { return documents.ApplyOps(artifactID) })
}

func inLedger(write func() error) error { return write() }
