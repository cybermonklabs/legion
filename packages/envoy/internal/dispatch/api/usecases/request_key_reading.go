package usecases

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

type keptReading struct {
	request *http.Request
	mounted core.ApiRoute
	route   core.KeyedRoute
	held    core.HeldRequestKey
	state   core.KeyState
}

func (s *Server) readingOf(
	w http.ResponseWriter, r *http.Request, digest string, mounted core.ApiRoute, route core.KeyedRoute, held core.HeldRequestKey,
) keptReading {
	reached := keptReading{request: r, mounted: mounted, route: route, held: held, state: held.State(digest, route)}
	if held.AnswerForm == mounted.AnswerForm {
		return reached
	}
	writer, served := s.AnswerReaders.Of(mounted, held.AnswerForm)
	if !served {
		reached.held, reached.state = held.WithoutAnswer(reached.state)
		return reached
	}
	base := s.keyedRouteOf(*writer)
	wrote := keyedFor(*writer, base, r)
	if wrote.Unkeyed {
		wrote = base
	}
	if reached.state = held.State(digest, wrote); !givesAnswer(reached.state) {
		return reached
	}
	core.AnswerAs(w, *writer)
	return keptReading{request: core.RequestReadBy(r, writer), mounted: *writer, route: wrote, held: held, state: reached.state}
}

func givesAnswer(state core.KeyState) bool {
	return state == core.KeyRecovered || state == core.KeyCommitted || state == core.KeyAnswered
}
