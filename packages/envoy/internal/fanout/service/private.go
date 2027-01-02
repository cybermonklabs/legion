package service

import (
	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/privatelist"
)

// privateList follows the list of private projects on conn until life ends. It waits at most answerWait for
// the first reading, so that slices that move to these connections do not lose the list that they have.
func (s *Service) privateList(life *Life, conn *nats.Conn) *privatelist.Reader {
	said := false
	list := privatelist.New(conn, s.clock, func(err error) {
		if err != nil && !said && life.ctx.Err() == nil {
			s.logger.Warn("fan-out cannot show who may see the text of a private project", "error", err)
		}
		said = err != nil
	}, nil)
	s.running.Go(func() { list.Run(life.ctx) })
	first, cancel := s.clock.WithTimeout(life.ctx, answerWait)
	defer cancel()
	list.Await(first)
	return list
}
