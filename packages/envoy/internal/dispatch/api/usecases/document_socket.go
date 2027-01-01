package usecases

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/accesslog"
	apiaccess "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/requestkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/documents"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

func (s *Server) DocumentSocketHandler(socket documents.DocumentSocket) http.Handler {
	process := ""
	if named, ok := socket.(interface{ ProcessName() string }); ok {
		process = named.ProcessName()
	}
	room := (&apiaccess.Server{Server: s.Server}).HoldUntilPrivate("GET "+core.DocumentSocketPattern, s.documentSocketViewer, s.WriteSocketRefusal,
		s.seenDocumentSocket(documents.PlanDocumentSocket{DocumentSocket: socket, Server: s.Server}))
	checks := s.WhileCallerResolves((&documents.Server{Server: s.Server}).DocumentSocketStillResolves, (&documents.Server{Server: s.Server}).DocumentSocketStillReadsRoom, room)
	caller := (&documents.Server{Server: s.Server}).DecideDocumentSocketCaller(apiaccess.Of(s.Server).RefuseUnstorableParameters(core.DocumentSocketPattern, checks))
	decide := requestkit.Of(s.Server).DecideBrokerToken(requestkit.TrackTransactions(s.SocketGate(core.DocumentSocketPattern, caller)))
	serve := requestkit.Of(s.Server).TrackBrokerSocketKept(requestkit.Of(s.Server).TimeAuth(decide))
	return NameCaller(accesslog.HandlerOn(core.DocumentSocketPattern, documents.NameDocumentSocketProcess(process, serve), s.Clock(), s.Deps.Logger, s.Deps.Shares))
}
