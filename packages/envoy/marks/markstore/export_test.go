package markstore

import "time"

func (s *Store) SetEndTTL(ttl time.Duration) { s.endTTL = ttl }

// BeforeFetch runs hook in each full reading, once the reader was set back, before each fetch from it.
func (o *Owner) BeforeFetch(hook func(number int)) { o.beforeFetch = hook }
