package markstore

import "time"

func (s *Store) SetEndTTL(ttl time.Duration) { s.endTTL = ttl }
