package topology

import "slices"

// WithCopies is the row for a hub that keeps another number of copies than the table's: its store has
// that many, and each of its readers has as many as the store. 0 leaves the row as it is.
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
		s.Consumers[i].Config.Replicas = 0
	}
	return s
}
