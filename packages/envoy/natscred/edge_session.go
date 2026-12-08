package natscred

import "github.com/nats-io/nats.go"

// EdgeSessionUserPrefix opens the CONNECT user of an edge session's connection,
// edge-session/<session id> (EdgeSession): the auth service tells an edge session's credential
// from a service's and from a session's by it, and reads the session's id from what follows it.
const EdgeSessionUserPrefix = "edge-session/"

// EdgeSession is the credential of the connection an edge listener opens for session sessionID
// while it holds a relay socket of that session: user EdgeSessionUserPrefix and the session's id;
// as the password, the edge's platform identity token, which reader answers at each CONNECT, as a
// service's is read (ServiceFile for NATS_SERVICE_TOKEN_FILE, ServiceGoogle for the Google
// audience); and as the token, agentToken, the Dispatch agent token of the caller the socket
// serves. The auth service verifies the platform token as a service's, holds its account to an
// edge-session entry of BROKER_NATS_SERVICES, asks Dispatch about the agent token, and answers
// natsgrant.EdgeSession of that token's id and the session (internal/cipher/natscallout). It
// refuses a session id that is not one subject token, so the caller names the session its relay
// socket serves, whose id the listener already holds to that rule.
//
// The user the auth service answers lives at most 30 s (natscallout's edgeSessionLife, under
// agenttoken.AnswerLife): the server closes the connection at its expiry and nats.go reconnects
// with a fresh CONNECT, platform token read again, which the auth service decides again, asking
// Dispatch again. So no Keeper is needed. The user and the platform token are presented as a
// service's are (serviceCredentialOf), with IgnoreAuthErrorAbort: a refused connection is retried,
// not given up on, so one that Dispatch did not answer for connects again once it does; the edge
// closes the connection itself when the socket it serves ends. A token reader cannot read is sent
// as no password, which the auth service refuses and the client retries.
func EdgeSession(sessionID, agentToken string, reader TokenReader) nats.Option {
	credential, _ := serviceCredentialOf(reader, EdgeSessionUserPrefix+sessionID)
	return allOf(credential, nats.Token(agentToken))
}
