package markstore

import "time"

func (s *Store) SetEndTTL(ttl time.Duration) { s.endTTL = ttl }

// AfterReset runs hook in each full reading, after the reader was set back and before it gives a key.
func (o *Owner) AfterReset(hook func()) { o.afterReset = hook }
