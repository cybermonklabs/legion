package programcalls

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bodybudget"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
)

const apiBodyLimit = 4 << 20

var apiBodyTooLarge = bodybudget.BodyTooLarge(apiBodyLimit)

const (
	streamFullPrefix              = "envoy: the message bus refused the message because its stream is full"
	storedCopyUnreadablePrefix    = "envoy: the stream already knows this message's id, and no stored copy of it was read"
	earlierAttemptInProcessPrefix = "envoy: an earlier attempt of this message is still being stored"
)

// refused is an answer that says no for a reason of its own, and not for a failure of the hub.
type refused struct {
	status     int
	outcome    requestOutcome
	text       string
	body       any
	retryAfter string
}

func (e *refused) Error() string { return e.text }

func refusal(status int, outcome requestOutcome, text string, fields ...string) *refused {
	return &refused{status: status, outcome: outcome, text: text, body: listenerwire.APIError{Error: text, Expected: fields}}
}

func invalid(text string, fields ...string) *refused {
	return refusal(http.StatusBadRequest, outcomeInvalidRequest, text, fields...)
}

func forbidden(text string, fields ...string) *refused {
	return refusal(http.StatusForbidden, outcomeCapabilityRefused, text, fields...)
}

func (e *refused) write(w http.ResponseWriter) {
	if e.retryAfter != "" {
		w.Header().Set("Retry-After", e.retryAfter)
	}
	writeJSON(w, e.status, e.body)
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func writeJSONError(w http.ResponseWriter, status int, message string, expected ...string) {
	writeJSON(w, status, listenerwire.APIError{Error: message, Expected: expected})
}

func writeOutage(w http.ResponseWriter, code, message, retryAfter string) int {
	w.Header().Set("Retry-After", retryAfter)
	writeJSON(w, http.StatusServiceUnavailable, listenerwire.APIError{Code: code, Error: message})
	return http.StatusServiceUnavailable
}

func writeFailure(w http.ResponseWriter, err error) int {
	if said, ok := errors.AsType[*refused](err); ok {
		said.write(w)
		return said.status
	}
	if status, ok := writeRoleRefused(w, err, false); ok {
		return status
	}
	return writeBusFailure(w, err, false)
}

// writeBusFailure answers a failure of the hub. unsent says that it came before the message went out, so the
// sender can hear that nothing was stored.
func writeBusFailure(w http.ResponseWriter, err error, unsent bool) int {
	inProcess := errors.Is(err, errEarlierAttemptInProcess)
	stored, full := mayHaveStored(err) && !unsent, errors.Is(err, bus.ErrStreamFull)
	if errors.Is(err, errStoredCopyUnread) {
		code := listenerwire.CodeStoredCopyUnread
		if stored || inProcess {
			code = listenerwire.CodeMaybeStored
		}
		return writeOutage(w, code, storedCopyUnreadablePrefix+": try the same request again", "1")
	}
	if !stored && !inProcess && !full {
		status := 0
		message := err.Error()
		switch {
		case errors.Is(err, bus.ErrPublishDenied):
			status, message = http.StatusForbidden, fmt.Sprintf("%s: %s", listenerwire.PublishDeniedPrefix, err)
		case errors.Is(err, bus.ErrTooLarge):
			status = http.StatusRequestEntityTooLarge
		case errors.Is(err, bus.ErrRefused):
			status = http.StatusBadRequest
		}
		if status != 0 {
			writeJSONError(w, status, message)
			return status
		}
	}
	prefix, code := contracts.BusUnansweredPrefix, listenerwire.CodeBusUnanswered
	switch {
	case full:
		prefix, code = streamFullPrefix, listenerwire.CodeStreamFull
	case inProcess:
		prefix = earlierAttemptInProcessPrefix
	case unsent:
		prefix, code = contracts.MessageNotSentPrefix, listenerwire.CodeNotSent
	}
	if errors.Is(err, errMalformedList) {
		code = listenerwire.CodeMalformedRecord
	}
	if stored || inProcess {
		code = listenerwire.CodeMaybeStored
	}
	return writeOutage(w, code, fmt.Sprintf("%s: %s", prefix, err), "1")
}

func mayHaveStored(err error) bool { return errors.Is(err, bus.ErrUnacknowledged) }

// neverLeft says that a failed publish sent nothing. A stream that gave no answer is not such a failure, and
// neither is a message that went out and was not confirmed.
func neverLeft(err error) bool {
	switch {
	case mayHaveStored(err), errors.Is(err, bus.ErrDuplicateInProcess), errors.Is(err, bus.ErrPublishUnconfirmed), errors.Is(err, nats.ErrNoStreamResponse):
		return false
	}
	return errors.Is(err, bus.ErrSubjectNotDeployed) || bus.PublishUnanswered(err)
}

func readBody(w http.ResponseWriter, r *http.Request, into any) error {
	tooLarge := refusal(http.StatusRequestEntityTooLarge, outcomeTooLarge, apiBodyTooLarge)
	if r.ContentLength > apiBodyLimit {
		return tooLarge
	}
	body := http.MaxBytesReader(nativeWriter(w), r.Body, apiBodyLimit)
	decodeErr := json.NewDecoder(body).Decode(into)
	_, drainErr := io.Copy(io.Discard, body)
	failed := errors.Join(decodeErr, drainErr)
	if _, over := errors.AsType[*http.MaxBytesError](failed); over {
		return tooLarge
	}
	if failed != nil {
		return invalid("invalid json")
	}
	return nil
}

// nativeWriter is the server's own writer under every wrapper: http.MaxBytesReader closes the
// connection of a body over the limit through that writer alone.
func nativeWriter(w http.ResponseWriter) http.ResponseWriter {
	for {
		wrapped, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			return w
		}
		next := wrapped.Unwrap()
		if next == nil {
			return w
		}
		w = next
	}
}

func readMessageBody(body listenerwire.MessageBody) (contracts.Message, error) {
	for _, field := range []struct {
		name  string
		value *string
	}{
		{"in_reply_to", body.InReplyTo},
		{"supersedes", body.Supersedes},
	} {
		if field.value != nil && strings.TrimSpace(*field.value) == "" {
			return contracts.Message{}, invalid(field.name+" must not be empty", field.name)
		}
	}
	if body.SourceSession != "" && strings.TrimSpace(body.SourceSession) == "" {
		return contracts.Message{}, invalid("source_session must not be blank", "source_session")
	}
	if body.Urgency != nil {
		switch *body.Urgency {
		case "low", "med", "high", "blocking":
		default:
			return contracts.Message{}, invalid("urgency must be one of low, med, high, blocking", "urgency")
		}
	}
	expectsReply, err := listenerwire.ParseExpectsReply(body.ExpectsReply)
	if err != nil {
		return contracts.Message{}, invalid("expects_reply must be one of "+listenerwire.ExpectsReplyVocabulary, "expects_reply")
	}
	return contracts.Message{
		Source: body.Source, SourceSession: body.SourceSession, Text: body.Message, Payload: body.Payload,
		InReplyTo: textOf(body.InReplyTo), Supersedes: textOf(body.Supersedes), Urgency: textOf(body.Urgency),
		ExpectsReply: expectsReply, ExpiresAt: body.ExpiresAt,
	}, nil
}

func textOf(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func expectsReplyAnswer(requested json.RawMessage, answered contracts.ExpectsReply) json.RawMessage {
	if answered == contracts.ExpectsReplyUnset {
		return nil
	}
	if spoken, err := listenerwire.ParseExpectsReply(requested); err == nil && spoken == answered {
		return requested
	}
	written, err := json.Marshal(answered)
	if err != nil {
		return nil
	}
	return written
}

func unknownSession(sessionID string) *refused {
	return noLiveSession(sessionID, listenerwire.SessionGone, 0)
}

func noLiveSession(sessionID string, state listenerwire.SessionState, lastSeen int64) *refused {
	text := contracts.NoLiveSession + " " + sessionID
	if lastSeen == 0 {
		text += "; this listener does not know when it last registered"
	}
	return &refused{status: http.StatusNotFound, outcome: outcomeNoLiveSession, text: text,
		body: listenerwire.NoLiveSessionRefusal{Error: text, State: state, LastSeen: lastSeen}}
}
