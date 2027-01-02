package listenerwire

import (
	"strings"
	"time"
)

// AnswerTerminalPath is Dispatch's read of the terminal evidence of an earlier unkeyed answer
// (INFRA-204, "One answer"). Only Dispatch's verified principal may POST an AnswerTerminalQuery
// there. The listener forwards it to the Legion daemon of the session's project as an
// AnswerTerminalForward on AnswerTerminalForwardSubject, waits for the daemon's
// AnswerTerminalAnswer at AnswerTerminalPath + "/" + id, and answers 200 with an
// AnswerTerminalResult. With no answer by the forward's deadline it answers 504: the outcome is
// unknown.
const AnswerTerminalPath = "/v1/legion/answers/terminal"

// AnswerTerminalForwardSuffix ends the subject of an AnswerTerminalForward. The Legion daemon's
// hand-off consumer (LegionHandoffSubject(project, ">")) takes it, and sends it to its terminal
// evidence mount and not to its hand-off path.
const AnswerTerminalForwardSuffix = ".answer_terminal"

// AnswerTerminalWait is how long the listener waits for the daemon's answer to one forward. The
// forward's deadline is the time of the forward plus this wait. It stays below Dispatch's listener
// call window (5 s, envoy.CallWindow), so Dispatch reads the listener's 504 and not its own timeout.
const AnswerTerminalWait = 4 * time.Second

// AnswerTerminalForwardSubject is the subject of the forward of a query about the session.
func AnswerTerminalForwardSubject(project, session string) string {
	return LegionHandoffSubject(project, session) + AnswerTerminalForwardSuffix
}

// AnswerTerminalQuery is what Dispatch asks about one earlier unkeyed attempt: the attempt's
// receiving session, the broker principal that the session answered with, the attempt number,
// the role claim the delivery went to, and a fresh challenge the answer must echo.
type AnswerTerminalQuery struct {
	Origin    AnswerOrigin `json:"answer_origin"`
	Session   string       `json:"session"`
	Principal string       `json:"principal"`
	Attempt   int          `json:"attempt"`
	Claim     string       `json:"claim"`
	Challenge string       `json:"challenge"`
}

// Valid reports whether the query names what an AnswerTerminalSubject of it would: a comment or
// message reply to the role claim, a session, a principal and an attempt, with a challenge of 20
// to 64 characters of [A-Za-z0-9_-].
func (q AnswerTerminalQuery) Valid() bool {
	subject := AnswerTerminalSubject{Assignment: "-", Revision: "-", Question: "-", Claim: q.Claim,
		Session: q.Session, Principal: q.Principal, Attempt: q.Attempt, Origin: q.Origin}
	return subject.Valid() && ValidAnswerTerminalToken(q.Challenge)
}

// Matches reports whether a daemon's response answers the query: a read of the same origin,
// session, principal, attempt and claim, with the query's challenge, a subject that is valid and
// proof that the engine's process exited with no request sent.
func (q AnswerTerminalQuery) Matches(r AnswerTerminalResponse) bool {
	s := r.Request.Subject
	return r.Request.Valid() && r.Request.Operation == AnswerTerminalRead && r.Request.Challenge == q.Challenge &&
		s.Origin == q.Origin && s.Session == q.Session && s.Principal == q.Principal && s.Attempt == q.Attempt &&
		s.Claim == q.Claim && r.ExitedWithoutRequest
}

// ValidAnswerTerminalToken reports whether a challenge or a forward's id is 20 to 64 characters
// of [A-Za-z0-9_-].
func ValidAnswerTerminalToken(token string) bool {
	if len(token) < 20 || len(token) > 64 {
		return false
	}
	return strings.Trim(token, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_") == ""
}

// AnswerTerminalForward is what the listener publishes to the session's Legion daemon: the id the
// daemon answers at, the verified principal of the Dispatch caller, the revision of the role
// claim in the listener's role record when it forwarded, the deadline after which the daemon acts
// on it no more (RFC 3339), and Dispatch's query.
type AnswerTerminalForward struct {
	ID       string              `json:"id"`
	Reader   string              `json:"reader"`
	Revision string              `json:"revision"`
	Deadline string              `json:"deadline"`
	Query    AnswerTerminalQuery `json:"query"`
}

// Valid reports whether the forward has a valid id, a reader, a revision, a deadline and query.
func (f AnswerTerminalForward) Valid() bool {
	if !ValidAnswerTerminalToken(f.ID) || f.Reader == "" || f.Revision == "" || !f.Query.Valid() {
		return false
	}
	_, err := time.Parse(time.RFC3339Nano, f.Deadline)
	return err == nil
}

// AnswerTerminalAnswer is the daemon's answer to one forward, and the body the listener answers
// Dispatch with under the same status: 200 with the response, 409 when no seal can be made, 403
// for a reader other than the daemon's configured one, 400 for an invalid query, 503 when the
// daemon's store is unavailable.
type AnswerTerminalAnswer struct {
	Status   int                     `json:"status"`
	Response *AnswerTerminalResponse `json:"response,omitempty"`
}

// AnswerTerminalResult is the listener's 200 answer to Dispatch's AnswerTerminalPath POST once the
// daemon answered the forward: the daemon's status and response, and ClaimRevision, the revision
// of the query's role claim in the listener's role record read after the daemon answered, as a
// decimal string. Dispatch accepts the response only when Status is 200, the response matches the
// query (AnswerTerminalQuery.Matches) and the response's Subject.Revision equals ClaimRevision: a
// claim replaced while the daemon read is refused. With no answer by the deadline the listener
// answers 504 and no result.
type AnswerTerminalResult struct {
	Status        int                     `json:"status"`
	Response      *AnswerTerminalResponse `json:"response,omitempty"`
	ClaimRevision string                  `json:"claim_revision,omitempty"`
}
