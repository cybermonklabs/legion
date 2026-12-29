package markstore

import "time"

func (o *Owner) SetEndTTL(ttl time.Duration) { o.endTTL = ttl }
