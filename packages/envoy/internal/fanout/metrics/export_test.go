package metrics

import "context"

func (s *Slice) Sample(ctx context.Context) error { return s.sample(ctx) }
