package programcalls

import (
	"cmp"
	"errors"
	"log/slog"
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/visible"
	"github.com/sjawhar/envoy/listenerwire"
)

type requestOutcome string

const (
	outcomeAccepted                requestOutcome = "accepted"
	outcomeInvalidRequest          requestOutcome = "invalid_request"
	outcomeTooLarge                requestOutcome = "too_large"
	outcomeBusUnavailable          requestOutcome = "bus_unavailable"
	outcomeNoLiveSession           requestOutcome = "no_live_session"
	outcomeSessionStopped          requestOutcome = "session_stopped"
	outcomeCapabilityRefused       requestOutcome = "capability_refused"
	outcomeRoleUnclaimed           requestOutcome = "role_unclaimed"
	outcomeRoleLapsed              requestOutcome = "role_lapsed"
	outcomeRoleNoSourceSession     requestOutcome = "role_no_source_session"
	outcomePublishDenied           requestOutcome = "publish_denied"
	outcomeStreamFull              requestOutcome = "stream_full"
	outcomeStoredCopyUnreadable    requestOutcome = "stored_copy_unreadable"
	outcomeForwardKeyConflict      requestOutcome = "forward_key_conflict"
	outcomeSenderRateLimited       requestOutcome = "sender_rate_limited"
	outcomeNotInProject            requestOutcome = "not_in_project"
	outcomeEarlierAttemptInProcess requestOutcome = "earlier_attempt_in_process"
	outcomeSubjectNotDeployed      requestOutcome = "subject_not_deployed"
	outcomeRoleMessageEnded        requestOutcome = "role_message_ended"
	outcomeAuthRefused             requestOutcome = "auth_refused"
	outcomeAuthUnavailable         requestOutcome = "auth_unavailable"
	outcomeAuthRateLimited         requestOutcome = "auth_rate_limited"
	outcomePreHandlerResponse      requestOutcome = "pre_handler_response"
	outcomeStarting                requestOutcome = "starting"
)

type counters struct {
	finishedBodyRefused *metrics.Counter
	roleSendsTooLarge   *metrics.Counter
	roleSends           *metrics.Counter
	tryAgain            *metrics.Counter
}

func newCounters(met *metrics.Registry) counters {
	made := counters{
		finishedBodyRefused: met.NewCounter("envoy_listener_finished_body_refused_total",
			"Send and publish requests refused because their finished body exceeds 1000000 bytes; excludes server payload refusals"),
		roleSendsTooLarge: met.NewCounter("envoy_listener_role_sends_too_large_for_service_total",
			"Role sends that are too large for the role service, which are refused, by the kind of their caller and by who serves the role"),
		roleSends: met.NewCounter("envoy_listener_durable_outcomes_total",
			"Outcomes of the role sends that came by HTTP, by delivery_status; not receipts: a send counts delivered once the role service stored it for a live holder"),
		tryAgain: met.NewCounter("envoy_listener_role_try_again_total",
			"Answers that tell a caller to ask for a role again later, by cause: the role service gave no answer that counts, or Dispatch asked the listener for a role that it has to ask the role service for"),
	}
	made.finishedBodyRefused.Declare()
	return made
}

func gaugePrivateList(met *metrics.Registry, private func() visible.PrivateList) {
	is := func(states ...visible.ListState) func() int64 {
		return func() int64 {
			if slices.Contains(states, private().State) {
				return 1
			}
			return 0
		}
	}
	met.NewGaugeFunc("envoy_private_projects_unknown",
		"1 while the listener holds no whole list of private projects that is new enough to act on, also before its first read and while the list is missing or unfinished, so it answers 503 private_projects_unknown where a private project would decide; 0 otherwise",
		is(visible.ListUnread, visible.ListPartial))
	met.NewGaugeFunc("envoy_private_projects_absent",
		"1 while the listener knows that no list of private projects was ever written; 0 otherwise, also while the list is missing, which counts as unknown",
		is(visible.ListAbsent))
}

type record struct {
	front  *Front
	logger *logging.Logger
	w      http.ResponseWriter

	line, route, requestID      string
	peer, credential, principal string
	laneKey, lane, role         string
	source, sourceSession       string
	item                        *contracts.Envelope
	held                        string
	holder                      string
	wrote                       bool
	charge                      *senderCharge
	legionKeyVerdict            string
	roleSend                    *eventline.RoleSend
}

func recordOn(route string) *record {
	if route == sendRoute {
		return &record{route: route, line: "listener send", laneKey: "target_session"}
	}
	return &record{route: route, line: "listener publish", laneKey: "topic"}
}

func (f *Front) newRecord(w http.ResponseWriter, r *http.Request, caller Caller, route string) *record {
	if request, ok := r.Context().Value(refusalKey{}).(*unreached); ok {
		request.reached = true
	}
	rec := recordOn(route)
	rec.front, rec.logger, rec.w, rec.requestID = f, f.logger, w, id.New()
	rec.peer, rec.credential, rec.principal = cmp.Or(caller.Peer, r.RemoteAddr), cmp.Or(caller.Credential, "none"), caller.Principal
	if caller.Broker {
		rec.principal = caller.Token.Session
	}
	return rec
}

func (rec *record) enterRoleSend(caller Caller, role, sourceSession string) {
	class, name := eventline.CallerOther, sourceSession
	switch {
	case caller.Broker && caller.Daemon:
		class, name = eventline.CallerDaemon, caller.Token.Session
	case caller.Broker:
		class, name = eventline.CallerSession, caller.Token.Session
	case rec.front.isDispatch(caller):
		class, name = eventline.CallerDispatch, caller.Principal
	case caller.Principal != "":
		class, name = eventline.CallerService, caller.Principal
	case caller.SharedToken:
		class = eventline.CallerSharedToken
	}
	line := eventline.NewRoleSend(eventline.ViaPublish, role, class, name)
	rec.roleSend = &line
}

func (rec *record) accept(status int, value any) {
	writeJSON(rec.w, status, value)
	rec.write(status, outcomeAccepted)
}

func (rec *record) fail(err error) {
	if _, ok := errors.AsType[*finishedBodyError](err); ok {
		rec.front.counters.finishedBodyRefused.Inc()
	}
	status, outcome := 0, outcomeBusUnavailable
	if said, ok := errors.AsType[*refused](err); ok {
		if unread, ok := said.body.(listenerwire.EdgeRefusal); ok && said.status == http.StatusServiceUnavailable {
			unread.Error = contracts.MessageNotSentPrefix + ": " + unread.Error
			said = &refused{status: said.status, outcome: said.outcome, text: unread.Error, body: unread, retryAfter: said.retryAfter}
		}
		said.write(rec.w)
		status, outcome = said.status, said.outcome
	} else if code, ok := writeRoleRefused(rec.w, err, true); ok {
		status = code
		switch status {
		case http.StatusForbidden:
			outcome = outcomeCapabilityRefused
		case http.StatusRequestEntityTooLarge:
			outcome = outcomeTooLarge
		case http.StatusServiceUnavailable:
		default:
			outcome = outcomeInvalidRequest
		}
	} else {
		status = writeBusFailure(rec.w, err, !rec.wrote)
		outcome = rec.busOutcome(err, status)
	}
	var details []slog.Attr
	if outcome == outcomeStoredCopyUnreadable {
		details = append(details, slog.String("error", err.Error()))
	}
	if limited, ok := errors.AsType[*senderRefused](err); ok {
		details = append(details, slog.String("sender", limited.sender))
	}
	rec.write(status, outcome, details...)
}

func (rec *record) busOutcome(err error, status int) requestOutcome {
	switch {
	case errors.Is(err, errStoredCopyUnread):
		return outcomeStoredCopyUnreadable
	case errors.Is(err, bus.ErrStreamFull):
		return outcomeStreamFull
	case status == http.StatusRequestEntityTooLarge:
		return outcomeTooLarge
	case status == http.StatusBadRequest:
		return outcomeInvalidRequest
	case errors.Is(err, errEarlierAttemptInProcess):
		return outcomeEarlierAttemptInProcess
	case status == http.StatusForbidden:
		return outcomePublishDenied
	case errors.Is(err, bus.ErrSubjectNotDeployed) && !rec.wrote:
		return outcomeSubjectNotDeployed
	}
	return outcomeBusUnavailable
}

func (rec *record) writeRoleSend() {
	if rec.roleSend != nil {
		rec.roleSend.Write()
		rec.roleSend = nil
	}
}

func (rec *record) write(status int, outcome requestOutcome, details ...slog.Attr) {
	rec.writeRoleSend()
	eventID, source, sourceSession := rec.held, rec.source, rec.sourceSession
	if rec.item != nil && rec.held == "" {
		eventID, source, sourceSession = rec.item.EventID, rec.item.Source, rec.item.SourceSession
	}
	attrs := make([]slog.Attr, 0, 16+len(details))
	attrs = append(attrs,
		slog.String("request_id", rec.requestID),
		slog.String("route", rec.route),
		slog.String("credential", rec.credential),
		slog.String("principal", rec.principal),
		slog.String("peer", rec.peer),
		slog.String(rec.laneKey, rec.lane),
		slog.String("event_id", eventID),
		slog.String("source", source),
		slog.String("source_session", sourceSession),
		slog.String("outcome", string(outcome)),
		slog.Int("status", status))
	attrs = append(attrs, details...)
	if rec.route == sendRoute {
		attrs = append(attrs, slog.String("role", rec.role))
	}
	if rec.legionKeyVerdict != "" {
		attrs = append(attrs, slog.String("legion_key_policy", rec.front.legionKeyPolicy), slog.String("legion_key_verdict", rec.legionKeyVerdict))
	}
	if rec.holder != "" {
		attrs = append(attrs, slog.String("holder", rec.holder))
	}
	if sender := rec.charge.counted(); sender != "" {
		attrs = append(attrs, slog.String("sender", sender))
	}
	level := slog.LevelWarn
	if outcome == outcomeAccepted {
		level = slog.LevelInfo
	}
	rec.logger.LogEvent(level, rec.line, attrs...)
}
