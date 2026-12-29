package markstore

import "time"

func (s *Store) SetEndTTL(ttl time.Duration) { s.endTTL = ttl }

func (o *Owner) SetEndTTL(ttl time.Duration) { o.endTTL = ttl }
