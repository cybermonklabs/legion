package topology

import "github.com/sjawhar/envoy/cievidence"

// RetiredStream is a stream that a row declared once and none does, which a hub can still hold.
type RetiredStream struct {
	Name string
	// Consumers are the durables its last row declared, which go with it.
	Consumers []string
	// MaxBytes and Replicas are the byte limit and the copies its last row declared.
	MaxBytes int64
	Replicas int
}

// Retired is the table's retired list, each call's values fresh. No apply, check or held census
// touches a stream of it. A held run deletes one it finds before anything else it does, but not while
// a row has its name or a subject that overlaps one of its own (writerhold.RunHeld). A name leaves
// the list once that delete is on record for every stack that held the stream; until then each hub
// member's file store keeps room for it.
func Retired() []RetiredStream {
	return []RetiredStream{{
		Name:      cievidence.RevisionsStream,
		Consumers: []string{cievidence.DispatchDurable},
		MaxBytes:  48_424 << 20,
		Replicas:  3,
	}}
}
