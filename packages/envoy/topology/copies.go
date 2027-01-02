package topology

import "slices"

// MaxCopies is the most copies a NATS server keeps of a stream.
const MaxCopies = 5

// WithCopies is the row for a hub that keeps another number of copies than the table's: its store has
// that many, and so has each reader that declares a number of its own. 0 leaves the row as it is.
func (s Store) WithCopies(copies int) Store {
	if copies == 0 {
		return s
	}
	switch {
	case s.Bucket != nil:
		bucket := *s.Bucket
		bucket.Replicas, s.Bucket = copies, &bucket
	case s.Object != nil:
		object := *s.Object
		object.Replicas, s.Object = copies, &object
	default:
		stream := *s.Stream
		stream.Replicas, s.Stream = copies, &stream
	}
	s.Consumers = slices.Clone(s.Consumers)
	for i := range s.Consumers {
		if s.Consumers[i].Config.Replicas > 0 {
			s.Consumers[i].Config.Replicas = copies
		}
	}
	return s
}
