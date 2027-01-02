package searchkit

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (s *Server) searchRead(ctx context.Context, reads store.Queryer) (store.SearchRead, error) {
	if settled := s.SearchReadSettled.Load(); settled != nil {
		return *settled, nil
	}
	read, err := s.Deps.Store.SearchRead(ctx, reads)
	if err != nil {
		return store.SearchRead{}, err
	}
	if read.Missing == 0 {
		s.SearchReadSettled.Store(&read)
	}
	return read, nil
}
