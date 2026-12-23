// Package listenerwire holds the bodies of the Envoy listener's HTTP API that its Go clients send
// and read: the requests of POST /v1/interests/subscribe, POST /v1/messages/send, POST
// /v1/messages/publish, POST /v1/interests/unsubscribe, POST /v1/roles/set, the PUT routes of
// /v1/legion/agents and PUT /v1/legion/projects/<legion_project>, the answers of those but POST
// /v1/roles/set, whose answer no Go client reads, and of GET /v1/sessions, GET
// /v1/registry/<session_id>, GET /v1/interests/, GET /v1/roles/<role>, the GET routes of
// /v1/legion/agents and DELETE /v1/sessions/<session_id>, GET /healthz's answer, the hand-off the
// listener publishes for a stopped Legion agent's daemon (LegionHandoff) and the subject it
// publishes it on (LegionHandoffSubject), and the envelope and the states they carry. The
// listener (cmd/listener) writes and reads these types, and so does
// each of its Go clients: the broker's wake (internal/cipher/wake), Dispatch's client
// (internal/dispatch/envoy), the load-test harness's listener client (loadtest/listenerclient), the
// refill rig (internal/testnats/cmd/refillrig), the delivery probe (cmd/envoy-probe/probe), and the
// Legion daemon's publisher, controller probe and agent registry writer, which are another module
// and so need this package public. LegionHandoff is not an HTTP body: the listener publishes it on
// the bus for a prospective daemon hand-off reader; no daemon opens that reader yet.
//
// It imports the standard library and httpoutage, which imports nothing else (deps_test.go), so a
// client links nothing of the server by reading its bodies, and clients_test.go holds each of those
// clients to these types: one that encodes or decodes a body of its own, even one field of one,
// fails it. The load-test harness's main package also calls Dispatch, NATS and Cloud SQL, so the
// test reads its listener client instead, and holds the main package to naming no listener route
// of its own.
//
// A request's fields are omitempty but where the listener reads an absent field differently from
// an empty one: the listener only decodes a request, so each client sends the fields it sets. A
// field whose absence the listener reads differently is a pointer, written whenever the client
// sets it (MessageBody.Payload and Handoff, PublishRequest.Keep and DispatchPost,
// SubscribeDelivery.Resume, SubscribeResume.Seq, RoleSetRequest.IfClaimRevision and
// LegionProjectRequest.Answering), raw JSON that is nil when the client sets nothing
// (RoleSetRequest.IfHolderSessionID, where an explicit null differs from an absent field), or
// carries no omitempty, so an empty value arrives as the empty value it is
// (SubscribeRequest.Topics and Capabilities). An answer's fields carry the tags the listener has
// always written them with.
// LegionAgentEntry is both: the daemon's registry writes send it and the registry's reads answer
// it, so its fields the daemon leaves out are omitempty, and the listener writes each of them on
// every answer it gives (recorded_at).
package listenerwire

import (
	"encoding/json"
	"net/http"

	"github.com/sjawhar/envoy/httpoutage"
)

// MaxSessionQueryIDs bounds the distinct ids in a GET /v1/sessions query.
const MaxSessionQueryIDs = 200

// FaultStatus is the one outage status the listener answers its API routes with for its own
// lasting answer, so its clients read it as the listener answering, not as an outage, though it
// is a 5xx: the listener gives it the same way however often it is asked, and with no Retry-After.
// On the routes its Go clients call it means a record the listener cannot decode - a role's claim
// record (GET /v1/roles/<role>), a session's interest record (GET /v1/registry/<session_id> and
// the interest reads) or a record of the Legion agent registry (the reads of /v1/legion/agents,
// and the entry writes, which read the session's stored entry first) - or, on a write route (POST
// /v1/interests/unsubscribe, DELETE /v1/sessions/<session_id> and the listener's other writes), an
// answer its store gave (a key the store refuses, no key, a conditional write another writer beat,
// a record it cannot decode), and
// on the listings of GET /v1/sessions and GET /v1/interests/ a failure of the copy they serve from
// other than a refill, which is their 503. Its bus failing, which asking again can clear, it
// answers 503 with Retry-After: 1, never this. The listener writes it through this constant, and
// Outage excepts it.
const FaultStatus = http.StatusInternalServerError

// Outage reports whether status, the answer of a route of the listener's API to a caller that
// presents the listener's bearer token, is the listener not answering now, which asking again a
// little later can clear: an outage (httpoutage.Is) but FaultStatus, the listener's own lasting
// answer. The listener's bus failing is its 503, which clears; a 502, 503 or 504 also comes from a
// gateway in front of a listener that is gone; and a 408, a 429, a 501 or a 505 comes only from
// something in front of the listener, since the listener, a Go server, answers no 408 and neither
// 501 nor 505 on the routes its Go clients call, and its 429s reach no caller that presents its
// bearer token (they answer a DPoP token presented too often, an agent's sending and the relay
// socket).
func Outage(status int) bool {
	return httpoutage.Is(status) && status != FaultStatus
}

// SessionState is what a session's last registration says about it: live, unresponsive or gone.
// The listener's internal/session declares its values (session.Live, session.Unresponsive and
// session.Gone) and the rule that decides them (session.StateOf).
type SessionState string

// RoleState is what a role's claim came to when the listener resolved its holder: live, or one of
// the no-holder reasons the listener's 404 carries, unclaimed and holder_lapsed. The listener's
// internal/roles declares its values (roles.Live, roles.Unclaimed and roles.Lapsed).
type RoleState string

// TmuxPlace is a session's pane and the window and tmux session holding it, in the wire names
// every side of the hop shares (packages/envoy-client's readTmuxPlace reports it,
// packages/contracts' TmuxPlace declares it). No delivery reads it: it is what lets Dispatch draw
// a machine's tmux layout and say which pane runs which session. A session outside tmux is a nil
// TmuxPlace, never a place with empty members: every place names a whole pane.
type TmuxPlace struct {
	Socket      string `json:"socket"`
	ServerPID   string `json:"server_pid"`
	SessionName string `json:"session_name"`
	WindowID    string `json:"window_id"`
	WindowIndex int    `json:"window_index"`
	WindowName  string `json:"window_name"`
	PaneID      string `json:"pane_id"`
	PaneIndex   int    `json:"pane_index"`
	// Layout is tmux's window_layout string, which draws how the window is split. Empty when the
	// client dropped it: a window split finely enough grows a layout past what a registration
	// carries, and the other nine members are sent without it rather than the place being lost.
	Layout string `json:"layout,omitempty"`
	Zoomed bool   `json:"zoomed"`
}

// APIError is the body of a /v1 error answer. Code, where an answer has one, names it beyond its
// status; Expected names the request fields the refusal is about.
//
// Two answers say more in Error than their status says. A request whose work on the message bus
// got no answer, as in a NATS reconnect, is 503 with Retry-After: 1, and its Error begins with
// "envoy: the message bus did not answer" (BUS_UNANSWERED_PREFIX in @legion/contracts,
// contracts.BusUnansweredPrefix in the listener's module). A request body past the listener's
// limit is 413, and its Error names that limit: "body too large: the limit is <n> bytes".
type APIError struct {
	Code     string   `json:"code,omitempty"`
	Error    string   `json:"error"`
	Expected []string `json:"expected,omitempty"`
}

// SenderRateLimited is the 429 a send or a publish gets when the sending session's count on the
// listener pod that took it is empty. Error is what the agent reads: each client shows a refusal's
// error as it is written and does not send the request again on a 429 (packages/envoy-client's
// transport sends a request again only on a 5xx or a 408), so the sentence alone says that the
// session's sending is limited, that this message went nowhere, and when to send it again. Reason
// is sender_rate_limited, the outcome the listener's request log line records. RetryAfterSeconds
// is the whole seconds the Retry-After header names too, and MessagesPerMinute and Burst are the
// pod's limit.
type SenderRateLimited struct {
	Error             string `json:"error"`
	Reason            string `json:"reason"`
	RetryAfterSeconds int    `json:"retry_after_seconds"`
	MessagesPerMinute int    `json:"messages_per_minute"`
	Burst             int    `json:"burst"`
}

// PublishDeniedPrefix starts APIError.Error on a 403 when the bus denies a
// publish under the listener's own grant, not when the caller's bearer is refused.
// The listener and daemon ship separately, so keep this exact prefix: an older
// daemon stops on a grant denial only when the 403's error starts with this
// text, and would otherwise retry the denial without end.
const PublishDeniedPrefix = "envoy: the message bus denied the publish under this listener's own permissions"

// CodeMaybeStored is the code of a send's or a publish's 503 after which the stream may hold the
// message: its publish went out and was never acknowledged, or its request ended while the stream
// was still storing an earlier publish under the same message id, an earlier attempt of the same
// message. A caller reads it as a receipt timeout - it may have landed, and a repeat under the
// same idempotency key is recognised - and not as a send that stored nothing. Every other 503 of
// those routes leaves the code out.
const CodeMaybeStored = "maybe_stored"

// CodeIdentityUnchecked is the code of the 503 a /v1 request gets when the listener could not check
// its identity token: it has not read the discovery document or key set of the issuer it checks the
// token against within the check's budget, from its start while that issuer cannot be read or
// during a key rotation. The answer carries Retry-After: 1, and it is given before any route runs,
// so the request did nothing and the same request made again after that wait is no repeat.
const CodeIdentityUnchecked = "identity_unchecked"

// CodeHandoverUnrecorded is the code of POST /v1/roles/set's 503 for a claim that landed and
// stands, and names the session it replaces (previous_session_id), whose handover of that
// session's unread messages was not recorded: the rule that holds a handover to one principal
// could not be read, or the handover record did not store. The claimant holds the role; a caller
// claims again (Retry-After: 1), and the claim it makes again judges and writes the handover.
// A 503 with no code does not establish whether the claim landed.
const CodeHandoverUnrecorded = "handover_unrecorded"

// CodeRoleClaimNotWritten marks a role claim refused before its claim write landed.
const CodeRoleClaimNotWritten = "role_claim_not_written"

// CodeRoleNotKept is the code of POST /v1/messages/send's 404 for a send marked with a role
// (SendRequest.Role) that names no source session, whose role no session holds live and no Legion
// daemon took: the listener kept nothing, since a kept copy no session took within its hour would
// end with no word to its sender. Its body is a RoleRefusal. The publish route's 404 for a role
// publish that names no source session leaves the code out.
const CodeRoleNotKept = "role_not_kept"

// CodeMalformedRecord is the code of the Legion agent registry routes' FaultStatus for a record
// the legion_agents bucket holds that the listener cannot decode (a session's entry, an index
// key's or a project's answering record): on a read that meets it, and on an entry write, PUT
// /v1/legion/agents/sessions/<session_id> or a batch of PUT /v1/legion/agents, whose session's
// stored entry it is, since each write reads that entry first. Asking again reads the same
// record, so a writer drops the write of that one entry rather than send it again; the Legion
// daemon's registry writer logs it once at ERROR, counts it, and goes on with the rest of its
// mirror. Every other 500 of those routes leaves the code out.
const CodeMalformedRecord = "malformed_record"

// ReadsHeader is the request header in which a client of the send and the publish routes names
// the answers it reads beyond the whole envelope every client release reads, as a comma-separated
// list of tokens; the listener reads it on those two routes alone. ReadsKeyTaken is the one token
// there is: the key-taken answer, which a request gets for a copy another sender stored under its
// message id. That answer carries the copy's event_id, topic, dedupe_key, times and expects_reply
// with Duplicate, and leaves every other string field empty, so a client that parses each answer
// as a whole envelope (@legion/envoy-client before it sent this header) rejects it. A request that
// does not name ReadsKeyTaken gets, for such a copy, the envelope the listener built for it, with
// Duplicate: a whole envelope, as a listener before the key-taken answer gave every repeat.
// @legion/envoy-client names ReadsKeyTaken on a send or a publish that names its source_session.
const (
	ReadsHeader   = "Envoy-Reads"
	ReadsKeyTaken = "key-taken"
)

// EdgeRefusal is the body of an edge listener's refusal of a request its token's projects do not
// cover (ENVOY_EDGE_PROJECTS). Reason names the rule: token_not_admitted, topic_not_in_project,
// repository_not_in_project, repositories_unknown, topic_not_published, role_not_in_project,
// session_not_in_project, legion_registry_not_written or sender_not_session (a send or a publish
// whose source is not agent or whose source_session is not the token's session). Refused is set
// on a registration's 403 alone: every topic of the request the edge refused, each once, as the
// request carried it and in its order, which a client drops before it registers the rest again;
// nothing of such a registration is stored. Reason is repository_not_in_project when every
// refused topic is a GitHub topic, and topic_not_in_project when any is not. Expected names the
// request fields the refusal is about.
type EdgeRefusal struct {
	Error    string   `json:"error"`
	Reason   string   `json:"reason"`
	Refused  []string `json:"refused,omitempty"`
	Expected []string `json:"expected,omitempty"`
}

// MessageBody is the message a send or a publish carries, which the listener builds the envelope
// it puts on the bus from. A sender that leaves Source out speaks as an agent.
type MessageBody struct {
	Source         string  `json:"source,omitempty"`
	SourceSession  string  `json:"source_session,omitempty"`
	Message        string  `json:"message,omitempty"`
	Payload        *string `json:"payload,omitempty"`
	IdempotencyKey string  `json:"idempotency_key,omitempty"`
	DedupeKey      string  `json:"dedupe_key,omitempty"`
	InReplyTo      *string `json:"in_reply_to,omitempty"`
	Supersedes     *string `json:"supersedes,omitempty"`
	Urgency        *string `json:"urgency,omitempty"`
	// ExpectsReply arrives as the JSON literal false, "optional" or "required" (and, until no
	// deployment pins a plugin build old enough to write it, the old string "none"), so it is
	// read raw and parsed by ParseExpectsReply rather than decoded as one Go type.
	ExpectsReply json.RawMessage `json:"expects_reply,omitempty"`
	ExpiresAt    *int64          `json:"expires_at,omitempty"`
	// Handoff false keeps the message from being handed to a stopped Legion agent's daemon (the
	// listener's handOffToLegion): the daemon's own notices carry it, so a notice to a stopped
	// agent is refused or kept as it would be with no hand-off. Absent normally has the same
	// behavior as true. A listener in old-daemon compatibility mode does not hand off an
	// otherwise keepable role publish that names no source session, no Dispatch post and no keep
	// time unless it explicitly sets true.
	Handoff *bool `json:"handoff,omitempty"`
}

// SendRequest is the body of POST /v1/messages/send: a message for one session.
type SendRequest struct {
	MessageBody
	TargetSession string `json:"target_session,omitempty"`
	// ConnectedOnly asks for a stopped target to be refused rather than written to: Dispatch sets
	// it on every send of a model or thinking switch (isSessionSwitch in internal/dispatch/api),
	// because a switch that applied at an unknown later time is worse for its sender than no
	// switch at all, and on every send of a message whose agents-route request set it. Absent,
	// which is every other sender and every older client, nothing changes.
	ConnectedOnly bool `json:"connected_only,omitempty"`
	// DirectSend asks authenticated ingress to enroll an ordinary Send or Aside to a live session.
	DirectSend *DirectSend `json:"direct_send,omitempty"`
	// Role marks a send Dispatch makes for a route to a role with that role, which the envelope
	// then carries (Envelope.Role): the target is the session the role's claim named when
	// Dispatch resolved the route. The listener takes it from Dispatch's own verified principal
	// alone (its dispatchFieldRefusal), since the body's source is the caller's own word, and refuses
	// every other caller carrying it 403 naming the field. A send that carries it takes the
	// ordinary send path while the role's claim still names the target, normally a 200
	// SendResponse. With KeepFor, a target that is not live instead takes the same path as
	// a send with no live holder. Without ConnectedOnly, a send whose role moved to another
	// live session is answered 202 KeptSendResponse. With no live holder, the listener hands it
	// to the role's Legion daemon where one answers (200), otherwise keeps it (202) when it
	// names a SourceSession or asks for KeepFor, and answers 404 with nothing kept when it names
	// neither, as such a role publish is. Its RoleRefusal carries CodeRoleNotKept.
	// ConnectedOnly refuses with 409 if the target no longer holds the role or, with KeepFor,
	// is not live, without handing it off or keeping it. Absent, nothing changes.
	Role string `json:"role,omitempty"`
	// KeepFor asks the listener to keep a role-marked send for a Go duration in whole minutes
	// from 1 minute to 3 hours. The listener first refuses it with 403 from any caller other
	// than Dispatch's own verified principal or a Legion daemon's own broker token, including
	// when no principal is configured. It then refuses an unmarked send with 400 (so a daemon's
	// send, which may carry no role, is refused there), then a bad duration with 400 naming both
	// bounds. A marked send with no live holder can be handed off or kept (202); ConnectedOnly
	// instead refuses it with 409 and keeps nothing. An empty value keeps the default.
	KeepFor string `json:"keep_for,omitempty"`
}

// DirectSend names the exact Dispatch attempt, independently of its mode's deduplication key.
type DirectSend struct {
	MessageID string `json:"message_id"`
	Attempt   int    `json:"attempt"`
}

// PublishRequest is the body of POST /v1/messages/publish. With no live role holder and no
// successful handoff, Keep false asks the listener to return 404 without keeping the message.
// Keep defaults to true. With no live holder or successful handoff, an otherwise eligible
// keep with no SourceSession returns 404 by default, unless it is Dispatch's (a DispatchPost, or
// a KeepFor under source dispatch from Dispatch's own verified principal): no session can receive
// a dead letter if the copy expires. With ENVOY_KEEP_ROLE_WITHOUT_SOURCE_SESSION=1, the listener
// can keep that publish and return 202. Dispatch's copies can be kept without a source session
// because Dispatch receives the expiry notice. A Legion daemon's KeepFor publish names its own
// session (legion-daemon:<project>) as SourceSession, and its copy that no session takes ends as a
// dead letter to that session.
type PublishRequest struct {
	MessageBody
	Topic string `json:"topic,omitempty"`
	Keep  *bool  `json:"keep,omitempty"`
	// ConnectedOnly asks for a role with no live holder to be refused (409), with nothing
	// handed off or kept, as SendRequest.ConnectedOnly refuses a stopped target. Only a
	// role publish can set it; absent, nothing changes.
	ConnectedOnly bool `json:"connected_only,omitempty"`
	// KeepFor asks the listener to keep a role publish for a Go duration in whole minutes from
	// 1 minute to 3 hours, or to 1 hour, Envoy's keep, from a Legion daemon. The listener first
	// refuses it with 403 from any caller other than Dispatch's own verified principal or a
	// Legion daemon's own broker token, including when no principal is configured. It then
	// refuses a publish to a non-role topic with 400, then a daemon's publish to a role of
	// another project with 403, then a bad duration with 400 naming both bounds. With a live
	// holder, a successful publish answers 200 and the frame carries Envoy-Keep-For and
	// Envoy-Keep-Key, even with ConnectedOnly. With no live holder, ConnectedOnly refuses the
	// publish with 409 and keeps nothing. Otherwise, Keep false still refuses it with 404 and
	// keeps nothing if no hand-off takes it. A daemon's publish must name its own session as
	// SourceSession, or it is refused 404 as any publish whose copy would tell no one. An empty
	// value keeps the default.
	KeepFor string `json:"keep_for,omitempty"`
	// DispatchPost names the Dispatch post this publish is a delivery of: Dispatch's publish of a
	// person's message or mention for a role no session holds, kept for the role's first holder
	// (Dispatch's PublishToRole). The listener takes it from Dispatch's own verified principal
	// alone, as it takes a send's role mark (SendRequest.Role), and refuses every other caller
	// carrying it 403 naming the field, a listener that names no Dispatch principal included; it
	// refuses 400, naming the field, a publish that carries it to a topic that is not a role's,
	// whose source is not dispatch, that names a source_session, or whose post is no comment or
	// message named by its UUID. A publish that carries it is kept for the role's next holder
	// though it names no source session, and the end of its keep window is told to Dispatch, which
	// settles the delivery's attempt undelivered. Absent, nothing changes: a listener of an
	// earlier release ignores it and answers such a publish its 404.
	DispatchPost *DispatchPost `json:"dispatch_post,omitempty"`
}

// The kinds of Dispatch post a role publish delivers (DispatchPost.Kind): a comment's mention of a
// role, and a message to one.
const (
	DispatchPostComment = "comment"
	DispatchPostMessage = "message"
)

// DispatchPost is a Dispatch post a role publish delivers (PublishRequest.DispatchPost): its kind,
// DispatchPostComment or DispatchPostMessage, and its id, the comment's or the message's UUID in
// its canonical lower-case form.
type DispatchPost struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

// SendResponse is the answer to a targeted send. Duplicate reports that JetStream already held
// another request's copy of this message, so the stream stored nothing new; the publish still
// reached the agent's subject. The envelope then comes from the copy the stream holds, read back
// at the sequence its duplicate verdict named (the listener's publishHeld): that copy whole, for
// its own sender, whose source and source_session are the request's, a token's session where the
// request presents one; the key-taken answer, for a request that names ReadsKeyTaken
// (ReadsHeader); and the envelope the listener built for this request, for any other, which no
// stored message carries. A copy that names no session is whole only for its own request (the
// same event_id). A verdict that names this request's own copy, which a resend after a lost
// connection can, answers that copy with no Duplicate. A copy that cannot be read is the 503 with
// Retry-After: 1 that the listener writes under its storedCopyUnreadablePrefix, never an envelope
// the stream does not hold.
// What recognises that repeat, and for how long, is stated on DELIVERY_DUPLICATE_WINDOW_MS in
// @legion/contracts (contracts.DeliveryDuplicateWindow in the listener's module). It can be true
// for a send that names its idempotency_key, whatever the key's form, which the listener stores
// under the message id of the send's dedupe key (bus.PublishAckByKeyWithinKeptFor), and for a
// send whose dedupe key names the upstream event (contracts.DedupeKeyNamesTheUpstreamEvent): one
// of Dispatch's, and an agent's send under a key minted once for its message, which
// @legion/envoy-client mints for every send that names none. A repeat of any of them gets it
// inside that window. Past it, a repeat under a key of the caller's own form is stored and
// delivered again, since no host recognises such a key. The listener's sender limit reads the
// same verdict and charges such a repeat nothing (its senderCharge.published), unless the verdict
// answers the bus's resend
// after a lost connection (bus.StoredAck.Resent). A send handed to a stopped Legion agent's
// daemon (the listener's handOffToLegion) answers the verdict of that hand-off's publish instead,
// whose MsgId comes from the envelope's dedupe key whatever that key names, so a repeat under one
// idempotency key gets it whoever minted the key. Its envelope then comes from the hand-off the
// stream holds, read back on the hand-off's own subject (the listener's answerHandedOff) by the
// rules above, as a live session's repeat's does. A send handed off reports no wake, and it is
// charged what the verdict of the hand-off's publish marks (senderCharge.published), which is
// nothing for a repeat the stream already held. Absent means false, which is what an older
// listener's answer reads as.
type SendResponse struct {
	Envelope
	// ExpectsReply is this answer's expects_reply: the answered envelope's, written in the
	// dialect the request spoke where the two agree (the listener's expectsReplyAnswer). It
	// shadows the embedded envelope's own field: of two fields sharing one JSON name
	// encoding/json writes the shallower, so these bytes are what the answer carries and every
	// SendResponse the listener builds fills them.
	ExpectsReply json.RawMessage `json:"expects_reply,omitempty"`
	Recipient    string          `json:"recipient"`
	// RecipientState is the state the recipient's record puts it in at the moment the send was
	// accepted: live, or unresponsive for a session that has stopped answering and whose messages
	// the listener still stores, and gone for a session the session registry holds no entry of
	// within the gone horizon. Such a session is one the known-session store still knows, which
	// State then answers stopped, or a stopped Legion agent whose daemon the send was handed to
	// (the listener's handOffToLegion), which State leaves empty, whether the send named that
	// session or carried the mark of a role whose newest session it is (SendRequest.Role). A
	// sender that must know whether its message will be read soon reads it; one that only needs
	// the message stored ignores it. It is left out when State is no_receiver, and only then: the
	// session's entry may read live by its age, but no message reaches its conversation now, and
	// an answer that said live would say it does. The field is left out rather than empty,
	// because every released plugin refuses an empty string as no value of its closed list of
	// three. A client reads an absent field as the empty SessionState.
	RecipientState SessionState `json:"recipient_state,omitempty"`
	// State is what the connection probe and the entry found the recipient to be when the message
	// was stored: connected, stopped or no_receiver, by the rules the listener's sendHandler
	// states. It is a field of its own rather than a fourth value of RecipientState, because every
	// released plugin reads that one as a closed list of three and would fail to read an answer
	// carrying a fourth; a client older than this field drops it, and one older than no_receiver
	// reads that word as connected. Neither stopped nor no_receiver is ever a SessionState. A send
	// handed to a stopped Legion agent's daemon (the listener's handOffToLegion) was stored for no
	// session and probed none, so it carries none of those words: it is empty, which a client
	// reads as connected, since that daemon answers it now from the agent's own conversation.
	State string `json:"state"`
	// LastSeen is that recipient's last registration (Unix ms), so an unresponsive recipient's
	// sender can say how long it has been stalled: its entry's where it holds one, else the later
	// of the final heartbeat the listener still remembers of it and its known-session record's
	// last_seen, which the session reaper sets to the session's last heartbeat before it deletes
	// the entry.
	LastSeen  int64 `json:"last_seen,omitempty"`
	Duplicate bool  `json:"duplicate,omitempty"`
}

// KeptSendResponse is the send route's 202 for a send marked with a role (SendRequest.Role) whose
// claim named another session than the target, or none, when the send arrived: the send's
// envelope as the role's kept lane holds it, its recipient as the request named it, the session
// the claim names (Holder, absent for a role nobody claims), and Kept and KeptUntil, the end of the
// kept copy's window in Unix milliseconds, named as the publish route's kept answer names them
// (PublishResponse). The message reaches the session that holds the role then, live, through the
// lane's walk. It carries no recipient_state and no state: the message was not stored for the
// target, so nothing about the target was read. The envelope is the copy the lane holds, as
// PublishResponse's kept answer gives it: whole for its own sender, and, with Duplicate, the
// key-taken answer or the envelope built for the request for a copy another sender kept under the
// same key (SendResponse).
type KeptSendResponse struct {
	Envelope
	// ExpectsReply is this answer's expects_reply: the kept copy's, written in the dialect the
	// request spoke where the two agree, shadowing the embedded envelope's own field exactly as
	// SendResponse.ExpectsReply does.
	ExpectsReply json.RawMessage `json:"expects_reply,omitempty"`
	Recipient    string          `json:"recipient"`
	Holder       string          `json:"holder,omitempty"`
	Kept         bool            `json:"kept"`
	// KeptUntil is the store time plus the copy's keep window, in Unix milliseconds. The
	// window is keep_for when requested, or one hour otherwise.
	KeptUntil int64 `json:"kept_until"`
	// Duplicate reports that the kept copy is another request's, as PublishResponse.Duplicate
	// reports it for the publish route's kept answer. Absent means false, which is what an older
	// listener's answer reads as.
	Duplicate bool `json:"duplicate,omitempty"`
}

// NoLiveSessionRefusal is the 404 of a send, or of a registry lookup, for a session the listener
// will not answer for: one no record is held for or whose record is past the gone horizon. State
// and LastSeen say which of those it was and when the session last registered, and the error
// keeps the "no live session <id>" prefix exactly (NO_LIVE_SESSION in @legion/contracts,
// contracts.NoLiveSession in the listener's module, then the id): Dispatch classifies a delivery
// failure by that prefix (internal/dispatch/api/envoy_resolve.go), so a listener that says more
// must still say it after those words, and a Dispatch that reads only the prefix is unaffected.
type NoLiveSessionRefusal struct {
	Error    string       `json:"error"`
	State    SessionState `json:"state"`
	LastSeen int64        `json:"last_seen,omitempty"`
	// Handoff is true on the 404 of a registry lookup (GET /v1/registry/<session_id>) when a send
	// to this session would now go to its Legion daemon rather than be refused, by the test the
	// send itself applies (the listener's answeringAgent): the Legion agent registry names the
	// session, its project last said that its daemon answers, and the session has no record
	// within the gone horizon. The send route's own 404 leaves it out, since that send was offered
	// to the daemon before it was refused, and so does view=registration's, which reads the session
	// bucket alone. An edge listener, which hands nothing off, never sets
	// it, and a listener that predates the field leaves it out, which reads as false.
	Handoff bool `json:"handoff,omitempty"`
}

// PublishResponse is the publish route's accepted answer. Holder and HolderState name the role
// message's holder and the state its own record puts it in, as GET /v1/roles/<role> names them
// and under the same two field names, so a client reads one shape from every role answer: on a
// 200, the live holder the message was stored for, with the envelope's holder_epoch that holder's
// claim's, which a 200 leaves out where the forward it answers went to another holder (a sender's
// repeat after it took the role, answered from the forward stored for the earlier holder); on a
// 202 kept for a claim whose holder is not live, that holder and its state, unresponsive or gone,
// with LastSeen beside them as the 404 holder_lapsed names it, though with no holder_epoch, which
// that 404 carries: the 202's envelope is the kept copy, and a kept copy carries none. Kept,
// KeptReason and KeptUntil name a role send the listener could not deliver and kept on the role's
// kept lane instead (the listener's roleSend.kept), and are absent from every other answer, a
// delivered role send's included. A sender tells the answers apart by status: 200, a live holder
// took the message or a daemon took its hand-off; 202, the message waits on the role's kept lane
// until KeptUntil for the next session that holds it live; 404, nothing was kept; 409, a
// connected-only publish found no live holder and was neither handed off nor kept. Each field is
// left out when it is empty, so a role send carries no recipient count and a publish to a topic the
// stream captures carries the envelope and its counts alone, and Duplicate where the stream already
// held the message.
type PublishResponse struct {
	Envelope
	// ExpectsReply is this answer's expects_reply: the answered envelope's, written in the
	// dialect the request spoke where the two agree, shadowing the embedded envelope's own field
	// exactly as SendResponse.ExpectsReply does.
	ExpectsReply json.RawMessage `json:"expects_reply,omitempty"`
	Holder       string          `json:"holder,omitempty"`
	HolderState  SessionState    `json:"holder_state,omitempty"`
	Kept         bool            `json:"kept,omitempty"`
	// KeptReason is the state the resolution found, in the same wire words the 404's own reason
	// carries (RoleRefusal.Reason): unclaimed for a role no claim holds, and holder_lapsed for a
	// claim whose holder is not live, which the listener keeps for too (its roleKeepable).
	KeptReason RoleState `json:"kept_reason,omitempty"`
	// Recipient is the stopped Legion agent a role publish with no live holder was handed to (the
	// listener's handOffToLegion), in place of the holder a delivered one names, and is absent
	// from every other answer.
	Recipient string `json:"recipient,omitempty"`
	// KeptUntil is when the kept copy's window ends, in milliseconds since the epoch: the time
	// the stream stored the copy plus keep_for when requested, or one hour otherwise, against
	// which the walk measures its age. A repeat of a dedupe key whose copy is still on the
	// lane inside its window stores nothing new and names that copy's end, beside that copy's
	// envelope and event id.
	KeptUntil int64 `json:"kept_until,omitempty"`
	// LastSeen is when a lapsed holder last registered (roles.Resolution.LastSeen), as the 404
	// holder_lapsed names it, and absent when nothing can date that holder.
	LastSeen *int64 `json:"last_seen,omitempty"`
	// Recipients and RecipientsConnected are the counts the listener made just before a stored
	// publish was published: how many sessions other than the sender the topic is for, and how
	// many of those are live now. They are pointers so that a count of zero is carried rather
	// than omitted - "no other session subscribes" is the answer that matters most - and nil,
	// left out, where there is no count to give: a listener whose known-session store does not
	// answer, or whose interest copy cannot be served, sends neither, and so does one that takes
	// the publish over core NATS, since whether the stream stores it is then unknown, and one
	// whose count's read of a controller notice lane's claim did not answer (the listener's
	// recipientCounts); one whose session registry copy cannot be served sends recipients alone;
	// and a role send sends neither, its answer naming its holder. An older client reads neither
	// field.
	Recipients          *int `json:"recipients,omitempty"`
	RecipientsConnected *int `json:"recipients_connected,omitempty"`
	// Duplicate reports that the stream already held another request's copy of this message,
	// under this one's message id, so it stored nothing new and the envelope comes from the copy it
	// holds (the listener's publishHeld) as a send's does (SendResponse). An explicit
	// idempotency_key uses the message id of the dedupe key, whatever the caller's key looks like
	// (bus.PublishAckByKeyOn). Otherwise, the message id uses the topic and a dedupe key that
	// names its event, a Legion daemon outbox key plus a hash of the payload_summary and payload
	// (bus.MsgIDKey), or the envelope's event_id. On that default path, a delivery exception gets
	// no message id. A repeat under the same message id can get this verdict within
	// DELIVERY_DUPLICATE_WINDOW_MS. A role send's 200 carries it for a forward the stream already
	// held for its holder (the listener's roleSend.deliveredHeld), and its 202 for a repeat whose
	// kept copy is another request's (roleSend.kept).
	// Beside Recipient it reports that the stream already held the hand-off of a role publish
	// with no live holder, under the MsgId the listener builds from the envelope's dedupe key, a
	// role publish repeated under one dedupe_key or idempotency_key, and the envelope comes from
	// that hand-off's copy (the listener's answerHandedOff), as SendResponse.Duplicate does for a
	// send. Absent means false, which is what an older listener's answer reads as.
	Duplicate bool `json:"duplicate,omitempty"`
	// Warnings names a role send's role when its topic named it in the old form, the role alone,
	// with its new form, project first ("<old> is the old form of <new>; name <new>",
	// store.Registry.ReadRole), as the subscribe and claim routes name an old form; it is left out
	// when the topic named the role in the new form, and from every answer that is no role send.
	Warnings []string `json:"warnings,omitempty"`
}

// SessionInfo is the joined view of a session's interest record (topics, dir, machine) and its
// session entry (its title, its capabilities and how it receives), which GET /v1/sessions lists
// and GET /v1/registry/<session_id> answers for one session. Its host is where the session runs,
// its recorded host or else MachineID; no delivery reads it. An inbox message is the session's
// owner's to deliver: the listener its stored subscription names, else the one MachineID names.
// Any other listener leaves inbox messages to the owner silently.
type SessionInfo struct {
	SessionID string `json:"session_id"`
	// State is what the session's last registration says about it (session.StateOf): live, or
	// unresponsive for one past the live window that is not gone. LastSeen below is that
	// registration, so the two together say how long it has been stalled.
	State     SessionState `json:"state"`
	MachineID string       `json:"machine_id"`
	Host      string       `json:"host"`
	// MachineLabel is the machine a person finds the session under, as its registration named it
	// (SubscribeRequest.MachineLabel): a list groups the session under it, else under Host. No
	// delivery reads it. Absent for a session whose registration named none.
	MachineLabel string `json:"machine_label,omitempty"`
	// TmuxPlace is where the session's process sits in tmux, as its last registration reported
	// it. Absent, rather than null, for a session in no pane: a cluster whose sessions run
	// outside tmux adds no bytes to any row of this list.
	TmuxPlace *TmuxPlace `json:"tmux_place,omitempty"`
	Dir       string     `json:"dir"`
	// Port is 0 for every entry the listener writes: it refuses a registration that names a
	// serving port and delivers to no port. An entry an earlier listener stored with a port is
	// answered with that port until it lapses (the session bucket's TTL). It is answered at all
	// because every released client parses it (packages/envoy-client/src/transport.ts), and a
	// client that does not tolerate its absence would break without it.
	Port           int      `json:"port"`
	Title          string   `json:"title"`
	Capabilities   []string `json:"capabilities"`
	SelfSubscribed bool     `json:"self_subscribed"`
	Topics         []string `json:"topics"`
	Roles          []string `json:"roles"`
	UpdatedAt      int64    `json:"updated_at"`
	LastSeen       int64    `json:"last_seen"`
	// The plugin the session registered through and its build; absent for a session whose plugin
	// predates the fields.
	Plugin        string `json:"plugin,omitempty"`
	PluginVersion string `json:"plugin_version,omitempty"`
	// Delivery is how the listener delivers to the session: "consumer" (session.DeliveryConsumer)
	// when its own session consumer holds its stored messages, empty for a session on the core
	// path. Written always, never omitempty: the production reading of "0 sessions on core" has
	// to tell a listener that does not report delivery at all - a build older than this field,
	// which sends no such key - from a session the listener reports as on the core path. With
	// omitempty both are a row with no "delivery" key and the two cannot be told apart, so the
	// count of core sessions would read as zero on a fleet that never reported one.
	Delivery string `json:"delivery"`
	// ClientInstanceID names the client process whose registration this is
	// (session.SessionEntry.ClientInstanceID): one Oh My Pi Envoy extension instance, one
	// Claude Code channel-server process, each minting the id at its own start, so it tells
	// one process's registration from its successor's under the same session id. It is left
	// out where the entry carries none - a client predating it, or one that states no
	// instance - as GET /v1/roles/<role> leaves its own client_instance_id out, so a client
	// reads an absent field as "this registration names no process" rather than as the empty
	// string.
	ClientInstanceID string `json:"client_instance_id,omitempty"`
}

// StoppedSessionInfo is what GET /v1/registry/<session_id>?include=unresponsive,stopped answers
// for a session the session registry holds no entry for within the accepted states and the
// known-session store holds a record of (session.KnownSession): the record's own fields, and
// nothing it does not hold, but for LastSeen, which is read as SendResponse.LastSeen is: the
// heartbeat of an entry the listener still holds outside those states, else the later of the final
// heartbeat it remembers of the session and the record's last_seen. It carries no port and no
// host, not even empty ones, because the record holds neither and a session that is not running
// has no address to be reached at - a caller that read an empty host as one would dial nothing.
// State is always stopped, which is never a SessionState: a session that holds an entry is
// answered SessionInfo with the state its entry's age gives it, so both shapes of this one request
// carry state, their shared fields under the same names, and a reader of it needs no second rule.
type StoppedSessionInfo struct {
	SessionID    string   `json:"session_id"`
	State        string   `json:"state"`
	LastSeen     int64    `json:"last_seen"`
	Title        string   `json:"title"`
	Capabilities []string `json:"capabilities"`
	Topics       []string `json:"topics"`
}

// SessionRegistration is what GET /v1/registry/<session_id>?view=registration answers: what the
// session bucket holds for that id, with nothing joined to it. It is a type of its own rather
// than a SessionInfo because this view reads neither the session's interest record nor the role
// claims, and a SessionInfo with empty topics and roles would be indistinguishable from a session
// that holds none. It therefore carries none of the full answer's other fields and says only what
// the registration itself says: which session it is, the state that registration puts it in, when
// it was written, and which client process wrote it. A listener that predates the view answers
// the full SessionInfo instead, whose fields of these names mean the same.
type SessionRegistration struct {
	SessionID string       `json:"session_id"`
	State     SessionState `json:"state"`
	// LastSeen and UpdatedAt are both the registration's own write
	// (session.SessionEntry.UpdatedAt), under the two names the full answer gives it, so a caller
	// reads this view with the reader it already has for that one.
	LastSeen  int64 `json:"last_seen"`
	UpdatedAt int64 `json:"updated_at"`
	// ClientInstanceID names the client process whose registration this is
	// (session.SessionEntry.ClientInstanceID), and is what this view exists to answer. It is left
	// out where the entry carries none - a client predating the field, or one that states no
	// instance - as SessionInfo leaves it out, so a reader takes an absent field for "this
	// registration names no process" rather than for the empty string.
	ClientInstanceID string `json:"client_instance_id,omitempty"`
}

// DeleteSessionResponse is what DELETE /v1/sessions/<session_id> answers a request that named a
// condition (client_instance_id, if_not_registered_after): whether the registration is gone, and
// for one that stayed why it did. A request that named none answers 200 with no body at all, as
// that route always has, and so does a listener of a release that judges no condition. Deleted is
// a pointer, which the listener always sets, so a reader tells this answer from a 200 that names
// no outcome.
type DeleteSessionResponse struct {
	Deleted *bool  `json:"deleted"`
	Reason  string `json:"reason,omitempty"`
}

// SessionSuccessors is what GET /v1/sessions/<session_id>/successors answers: the sessions that
// replaced SessionID, sorted and each once - each a handover record names as its successor
// (bus.Client.HandoverSuccessors), and each that replaced one of those in turn, while each last
// registered as the principal SessionID did - which the listener copies that session's unread
// messages to. Successors is the empty list, never null, for a session no record names.
// Principal is that principal, the one each session Successors names last registered as, in the
// form internal/ciphertoken spells, which names the credential's kind and scope beside the person
// or service (Caller.Principal, IdentityPrincipal; empty for a credential that proves none), and
// empty where Successors is. Dispatch reads it to let such a session answer a delivery attempt
// the replaced session holds, on a credential that acts for that principal.
type SessionSuccessors struct {
	SessionID  string   `json:"session_id"`
	Principal  string   `json:"principal"`
	Successors []string `json:"successors"`
	// ReadPending is reported to Dispatch when the known-session store cannot yet answer.
	ReadPending bool `json:"read_pending,omitempty"`
}

// Interest is one session's persisted Envoy topic subscriptions, as the listener's interest bucket
// stores it (internal/store) and its interest routes answer it (InterestRow).
// A row is the session's subscriptions for the session's life, not for one of its processes.
type Interest struct {
	SessionID string `json:"session_id"`
	// MachineID is the listener the session last registered through, which fans its topics out
	// and owns its delivery. A stopped row names none, so no listener routes its topics and every
	// listener answers for its inbox, as for a session with no row at all.
	MachineID string   `json:"machine_id"`
	Dir       string   `json:"dir"`
	Topics    []string `json:"topics"`
	UpdatedAt int64    `json:"updated_at"`
	// Stopped says the row's session was gone when the interest reaper found the row past its
	// grace. The row keeps the session's subscriptions for its next registration, which clears
	// the mark. Its UpdatedAt is the time the stop wrote, which its life is counted from: the
	// later of the row's last write and the session's last heartbeat, or the stop's own time
	// where the listener knew no heartbeat. A partial unsubscribe does not move that time. Left
	// out of a row that is not stopped, so a live row encodes as it always has.
	Stopped bool `json:"stopped,omitempty"`
}

// InterestRow is one persisted interest as GET /v1/interests/ and GET /v1/interests/<session_id>
// answer it: the stored record plus LastSeen, the session's last heartbeat (Unix ms) as the
// listener's session cache knows it, zero when it does not know it (it lost it in a restart, or
// predates the field). LastSeen, not UpdatedAt, is the heartbeat. UpdatedAt, the last write of a
// row that is not stopped, lags that heartbeat with no bound while the session changes nothing:
// a heartbeat that changes nothing writes no row, and a full registration (a change, or a repair
// the listener owes the session) rewrites an unchanged one only once it is the listener's interest
// refresh age old (store.InterestRefreshAge). A stopped row's UpdatedAt is the time its
// stop wrote (Interest.Stopped).
type InterestRow struct {
	Interest
	LastSeen int64 `json:"last_seen,omitempty"`
}

// SubscribeRequest is the body of POST /v1/interests/subscribe: a session's registration, which
// each agent session's envoy extension sends when it subscribes and at every heartbeat. The
// listener builds the session's entry fresh from it, so a field a registration leaves out is
// written empty, clearing what a previous registration stored.
type SubscribeRequest struct {
	SessionID string `json:"session_id,omitempty"`
	Dir       string `json:"dir,omitempty"`
	// Topics are the topics the session follows. Absent and empty decode to different values, nil
	// and the empty list, so the field is written whatever it holds and the listener reads the
	// value the client had.
	Topics []string `json:"topics"`
	// Port is the session's own HTTP serving port, which the listener parses only to refuse a
	// registration that names one above 0: it delivers nothing to a port, and a session receives
	// from its own consumer and nothing else.
	Port  int    `json:"port,omitempty"`
	Title string `json:"title,omitempty"`
	// Capabilities are what the session advertises (the delivery modes it takes among them),
	// written whatever they hold for the reason Topics are.
	Capabilities   []string `json:"capabilities"`
	SelfSubscribed bool     `json:"self_subscribed,omitempty"`
	// Host is envoy-client's machineID() (ENVOY_MACHINE_ID, then an agent box's AGENTBOX_HOST,
	// falling back to the kernel hostname): where the session process runs, as opposed to the
	// machine id the listener records, which is its own. No delivery reads it. Empty for a
	// session whose plugin predates this field.
	Host string `json:"host,omitempty"`
	// MachineLabel is envoy-client's ENVOY_MACHINE_LABEL: the machine a person finds the session
	// under where its launch names one that is neither Host nor the listener's machine id, such as
	// one name for every session pod of one owner. No delivery reads it. Empty for a session whose
	// launch names none, which a list groups under Host, and for a plugin that predates the field.
	MachineLabel string `json:"machine_label,omitempty"`
	// TmuxPlace is where the session's process sits in tmux, as its own client read it from the
	// tmux server it is under (packages/envoy-client's readTmuxPlace). No delivery reads it.
	// Absent for a session in no pane, and for one whose plugin predates the field.
	TmuxPlace *TmuxPlace `json:"tmux_place,omitempty"`
	// Plugin and PluginVersion name the plugin the session registers through (its npm package
	// name) and that plugin's build. Empty for a session whose plugin predates the fields.
	Plugin        string `json:"plugin,omitempty"`
	PluginVersion string `json:"plugin_version,omitempty"`
	// ClientInstanceID is the id the client instance mints at its own start (one Oh My Pi Envoy
	// extension instance, one Claude Code channel-server process) and sends on every
	// registration, so a soft claim naming a predecessor session can tell that predecessor's own
	// instance from another instance's live session. Empty for a client whose plugin predates the
	// field.
	ClientInstanceID string `json:"client_instance_id,omitempty"`
	// Delivery asks for consumer delivery. A registration that asks for none is refused 409 with
	// reason not_requested, unless its client is @sjawhar/pi-envoy 14.1.0 or later, which reads
	// its relay subject unasked: that one is given its consumer as if it had asked (the
	// listener's readsUnaskedRelay).
	Delivery *SubscribeDelivery `json:"delivery,omitempty"`
	// HolderEpochs is the holder epoch this registration states for each role whose claim it
	// renews, keyed by the role's name as POST /v1/roles/set takes it: the epoch of the claim its
	// holder was granted (RoleHolder.HolderEpoch). A renewal of a role named here whose claim
	// carries a later epoch writes nothing and is answered in RoleRefusals with reason
	// superseded. A role stated as 0 or as null states no epoch, since no holder epoch is 0, and
	// is handled as a role not named here. At an edge listener a stated epoch is weighed only
	// against a claim of this session or of a holder the edge shows the caller; over any other
	// claim the role is handled as a role not named here, so the answer tells nothing of an epoch
	// no answer of the edge names.
	HolderEpochs map[string]uint64 `json:"holder_epochs,omitempty"`
}

// SubscribeDelivery is a registration's delivery object. Consumer asks the listener for the
// session's consumer, relayed on the session's relay subject; Epoch is the plugin's random string
// for its current NATS connection; and Resume, when the session's consumer is missing, seeds the
// new one from the plugin's persisted resume point.
type SubscribeDelivery struct {
	Consumer bool             `json:"consumer,omitempty"`
	Epoch    string           `json:"epoch,omitempty"`
	Resume   *SubscribeResume `json:"resume,omitempty"`
}

// SubscribeResume is a session's resume point: the stream's identity and a sequence below which
// the plugin holds nothing unwritten, so a consumer created from it starts at Seq+1 when StreamID
// is still the stream's. A Seq of 0 is a position too: the plugin holds nothing of the stream, and
// its consumer starts at sequence 1. Seq is nil when the body carries no seq, which names no
// position, so the consumer starts at the first message the stream holds on the session's own
// agent subject, and at the stream's end only when it holds none.
type SubscribeResume struct {
	StreamID string  `json:"stream_id,omitempty"`
	Seq      *uint64 `json:"seq,omitempty"`
}

// SubscribeResponse is the answer to a registration the listener stored: the interest record it
// wrote, its warnings, and the session's delivery. A topic reaching a private stream subject that
// is not the session's own is left out of the record and named in a warning; a topic no stream
// subject captures yet is kept in the record and in the consumer's filter and named in a warning
// too (UncapturedTopicWarning), as is a GitHub topic the listener has a note on.
type SubscribeResponse struct {
	Interest
	Warnings []string `json:"warnings,omitempty"`
	// Delivery is the session's delivery, present whenever the registration carried a delivery
	// object.
	Delivery *DeliveryAnswer `json:"delivery,omitempty"`
	// RoleRefusals names each role of the request's HolderEpochs whose claim carries a later
	// holder epoch than the one stated, and which this registration therefore did not renew.
	// Absent where it refused none.
	RoleRefusals   []RoleEffectRefusal `json:"role_refusals,omitempty"`
	SubagentDirect bool                `json:"subagent_direct,omitempty"`
}

// RoleEffectRefusal is one role an effect of a holder's request was refused on, in the
// RoleRefusals of the answers of POST /v1/interests/subscribe and POST
// /v1/interests/unsubscribe: the role, by the name the request's holder_epochs gave it, and why.
// Nothing of that role was written: no renewal, no delete, no hand-back mark, and its lane topic
// stays in the session's interest record.
type RoleEffectRefusal struct {
	Role string `json:"role"`
	// Reason is RoleEffectSuperseded: the role's claim carries a later holder epoch than the
	// one the request stated for it, so the request is a former holder's.
	Reason string `json:"reason"`
}

// RoleEffectSuperseded is a RoleEffectRefusal's reason for a role whose claim carries a later
// holder epoch than the request stated.
const RoleEffectSuperseded = "superseded"

// DeliveryAnswer is the delivery field of a registration's answer. Every registration the
// listener answers at all carries one: the session's consumer is held and relayed, which is the
// only way a message reaches a session.
type DeliveryAnswer struct {
	// Mode is consumer, the one mode a registration is answered.
	Mode string `json:"mode"`
	// Subject is the session's relay subject.
	Subject string `json:"subject,omitempty"`
	// StreamID is the stream's identity: the one a relay frame carries and the plugin's resume
	// point names.
	StreamID string `json:"stream_id,omitempty"`
	// Gap is true when this registration created the consumer below the stream's first sequence
	// (messages it would have delivered are gone), when the create clamped a start past the
	// sequence after the stream's last to its first sequence, when the registration's resume
	// point names StreamID with a seq above the stream's last sequence, or when that point names a
	// non-empty stream_id other than StreamID. A resume point past the stream's end, or of another
	// stream, is answered a gap wherever the consumer starts: created, lowered to the session's
	// resume record, or found where it stands. The plugin tells its session each gap once: on a
	// gap answered to a resume point of StreamID above ConsumerStart it lowers its point to
	// ConsumerStart less one, so its next registration is not answered the same gap, and a gap
	// answered to a point of another stream is the replacement it tells as a recreated stream
	// (packages/envoy-client consumer-delivery.ts, answered).
	// It is also true when the next sequence after a resume point on the current stream is below
	// the stream's first sequence. This resume-point gap is told once for each stream and resume
	// point. A heartbeat the listener answers on its unchanged path, one that changes nothing the
	// listener keeps of the session (cmd/listener's registerUnchanged), reads no stream: a resume
	// point of another stream than the one the kept answer names takes the full path and is
	// answered this gap, and a point whose next sequence is below the stream's first sequence the
	// listener holds, which its read of the stream's state every 60 seconds keeps, is answered it
	// there, once, at the first heartbeat after the read that shows that first sequence. A
	// point of StreamID past the stream's end is answered false there, since only a read of the
	// stream can judge it and that path is there to make no such read. The session's next full
	// registration answers that gap.
	Gap *bool `json:"gap,omitempty"`
	// ConsumerStart is the stream sequence the session's consumer starts at, which the plugin
	// keeps as the floor of its resume point: a session that has received nothing holds no point
	// of its own, and with this floor it still asks to resume from where its consumer began
	// rather than from the stream's end, where every message stored while it was away would be
	// lost to it.
	ConsumerStart uint64 `json:"consumer_start,omitempty"`
}

// DeliveryRefusal is the body of a registration's refusal for want of a session consumer, which
// the listener answers before it writes anything of the registration. Reason names why: 503
// consumer_error (the consumer could not be read, created or updated, or the listener holds no
// session-consumer connection), no_grant (the listener's NATS user may not manage session
// consumers) or consumer_limit (the stream holds as many consumers as its max_consumers allows);
// 409 not_requested (the registration asked for no consumer) or invalid_session_id (the session id
// names no consumer); and 413 too_large (the consumer's filter makes a request past the server's
// max payload). Error is the sentence the session is shown.
type DeliveryRefusal struct {
	Error  string `json:"error"`
	Reason string `json:"reason"`
}

// UnsubscribeRequest is the body of POST /v1/interests/unsubscribe: topics a session hands back.
type UnsubscribeRequest struct {
	SessionID string   `json:"session_id,omitempty"`
	Topics    []string `json:"topics,omitempty"`
	// ClientInstanceID is the process handing these interests back, which is what decides the
	// role claims this release frees: the claims naming that same process and no others
	// (store.RoleReleaseAuthority). A request that leaves it out states no process: it frees no
	// claim, marks this session's claim of each role lane it names as handed back, whether that
	// claim names a process or none, keeps that claim's lane topic in the record, and removes the
	// session's other topics.
	ClientInstanceID string `json:"client_instance_id,omitempty"`
	// HolderEpochs is the holder epoch this request states for each role whose claim it
	// releases or hands back, keyed by the role's name as POST /v1/roles/set takes it, as
	// SubscribeRequest.HolderEpochs is. A role named here whose claim carries a later epoch is
	// neither released nor marked, keeps its lane topic, and is answered in RoleRefusals. A
	// role stated as 0 or as null states no epoch, since no holder epoch is 0, and is handled as
	// a role not named here, as is, at an edge listener, a role whose claim's holder the edge does
	// not show the caller (SubscribeRequest.HolderEpochs).
	HolderEpochs map[string]uint64 `json:"holder_epochs,omitempty"`
}

// UnsubscribeResponse is the answer to POST /v1/interests/unsubscribe: every topic the request
// named that the record no longer holds, one it never held included, with the other forms of
// them the record held. It is not always the topics the request named, since a release that may
// not free a role claim leaves that role's lane topic standing, and that topic is not in it. It is
// the empty list, never null, when nothing was removed. A deregistration, which names no topic,
// answers the empty list, and so does a removal from a session the listener holds no record for:
// the retry of an unsubscribe whose first attempt deleted the record and then answered 503 finds
// no record, and answers 200 with the empty list.
type UnsubscribeResponse struct {
	Removed []string `json:"removed"`
	// RoleRefusals names each role of the request's HolderEpochs whose claim carries a later
	// holder epoch than the one stated, which this request did not release or mark, and whose
	// lane topic is not in Removed. Absent where it refused none.
	RoleRefusals []RoleEffectRefusal `json:"role_refusals,omitempty"`
}

// RoleSetRequest is the body of POST /v1/roles/set and of its conditional route, POST
// /v1/roles/set-if-holder: a session's claim of a role. The listener trims SessionID, Role,
// PreviousSessionID and ClientInstanceID before it reads them, and refuses a claim that names no
// session or no role (400). Its 200 answers the claimant's interest record with the claim's
// warnings, which no Go client reads.
type RoleSetRequest struct {
	SessionID string `json:"session_id,omitempty"`
	Role      string `json:"role,omitempty"`
	// Soft takes the role only when it is unheld, when its holder is no longer live, or when its
	// holder is the claimant's declared predecessor and that predecessor's own client instance
	// allows it (PreviousSessionID); any other live holder answers 409 with its id. This is how a
	// resumed or forked session recovers its own role without ever taking one from a peer. Default
	// false: last-claim-wins.
	Soft bool `json:"soft,omitempty"`
	// PreviousSessionID is the session id this claimant is continuing or replacing (a /fork,
	// /branch, or /handoff mints a new id in the same process; a Legion claim's fresh session
	// replaces the session its claim abandoned). On a soft claim it is also the predecessor the
	// role may be taken from, and naming it is not enough to take the role: a soft claim naming a
	// predecessor takes the role only when that predecessor has no live registry entry, when its
	// live entry carries this claimant's own client instance id (the same conversation continuing
	// inside its own Oh My Pi Envoy extension instance or Claude Code channel-server process), or
	// when the claimant's entry or the predecessor's carries no client instance id at all, which
	// is a client predating the field and whose takeover is logged. A predecessor still live in
	// another client instance keeps the role, and the claim answers 409 naming it. On a claim of
	// either kind that lands, the session it names hands its unread messages to the claimant
	// (the listener's publishHandover): its direct messages and the role messages of each of its
	// roles, copied for as long as it is not live, when this claim's credential and both sessions'
	// last registrations name one principal (handoverRefusal), and otherwise none of them, with a
	// warning saying so.
	PreviousSessionID string `json:"previous_session_id,omitempty"`
	// IfClaimRevision is the revision GET /v1/roles/<role> reported as claim_revision when this
	// claimant read the role (RoleHolder.ClaimRevision). The claim lands only while the role
	// bucket still holds that very revision, and 0 names a role with no claim record at all, so a
	// claim with if_claim_revision: 0 lands only while none exists. Any other revision in the
	// bucket, a record where this names none, or none where this names one is 409, and so is a
	// claim that lost the race to a claim landing between this claimant's read and its write; no
	// claim record is written. Omitted (null), the claim is weighed by the soft and
	// last-claim-wins rules alone, and a soft claim is then written against the revision of the
	// record the route decided on, which it reads again and decides again once where that record
	// moved in between. It is a pointer because an explicit 0 and an absent field differ.
	IfClaimRevision *uint64 `json:"if_claim_revision,omitempty"`
	// IfHolderSessionID is the holder condition of the conditional route, POST
	// /v1/roles/set-if-holder: it must name this claim's own session, and that route then accepts
	// an unheld role, this session, or its named predecessor. Any other route refuses it (400),
	// and so does one that is null, names another session or comes with IfClaimRevision. It is
	// raw because an explicit null and an absent field differ.
	IfHolderSessionID json.RawMessage `json:"if_holder_session_id,omitempty"`
	// ClientInstanceID is the client instance of the process making this claim: the id its plugin
	// minted at its own start, the same one its registration carries
	// (SubscribeRequest.ClientInstanceID). The claim records it as the process that holds the
	// role, and it is what tells a second process that resumed this session id from the one that
	// holds the claim: a claim under a session id another process holds the role under is granted
	// only where this names that very process, and otherwise only once nobody has renewed that
	// claim inside the live window. A client that states none is weighed by the renewal alone,
	// since an absent instance matches no claim.
	ClientInstanceID string `json:"client_instance_id,omitempty"`
}

// RoleHolder is GET /v1/roles/<role>'s answer for a role whose holder is live: the role, its
// holder and the holder's state, live on this answer, named exactly as the 404 of a lapsed holder
// (RoleRefusal) and a publish answer name them, the holder's title, directory, machine, host and
// capabilities, its last registration, and the claim's revision. The fields are declared in the
// alphabetical order of their JSON names, which is the order encoding/json wrote the keys of the
// map this answer was before it was a struct, so the answer's bytes did not change; a new field
// keeps that order.
type RoleHolder struct {
	// Capabilities is the empty list, never null, for a holder that advertises none.
	Capabilities []string `json:"capabilities"`
	// ClaimRevision is the role bucket revision of the claim record the resolution read, which a
	// scheduler hands back as POST /v1/roles/set's if_claim_revision, so its claim is refused if
	// the role moved in between.
	ClaimRevision uint64 `json:"claim_revision"`
	// ClaimedAt is the moment of the grant that wrote the claim (store.RoleClaim.ClaimedAt), in
	// milliseconds since 1970-01-01T00:00:00Z, the form of LastSeen: no renewal changes it, so a
	// reader of two answers tells a grant from a renewal. It is left out for a claim whose record
	// holds no grant time: a bare session id an earlier build stored, which a renewal rewrote with
	// claimed_at 0, and which gets one at its next grant.
	ClaimedAt int64 `json:"claimed_at,omitempty"`
	// ClientInstanceID is the process the claim names as its holder (store.RoleClaim
	// ClientInstanceID): it is how a client sees that a role is held under its own session id by
	// another process. A claim that names no process - one an earlier build wrote, or one whose
	// claimant stated none - leaves it out, and a client reads an absent field as "no other
	// process holds this role" and an empty one as "another process does".
	ClientInstanceID string `json:"client_instance_id,omitempty"`
	Dir              string `json:"dir"`
	// HandedBack is the hand-back mark the claim carries (store.RoleClaim.HandedBack): the holder
	// gave this role back through a release that could not free the claim, so no registration
	// renews it any more and the role claim reaper frees the role once that renewal has lapsed.
	// It is left out where the claim carries no mark, so a client reads an absent field as "this
	// claim is still its holder's".
	HandedBack bool   `json:"handed_back,omitempty"`
	Holder     string `json:"holder"`
	// HolderEpoch is the holder epoch of the claim the resolution read
	// (store.RoleClaim.HolderEpoch): only a change of the role's holder raises it. It is left out
	// for a claim that carries none, one the build before the holder epoch granted and no renewal
	// has bound an epoch to.
	HolderEpoch uint64       `json:"holder_epoch,omitempty"`
	HolderState SessionState `json:"holder_state"`
	Host        string       `json:"host"`
	// LastSeen is the holder's last registration (Unix ms). It is a pointer, which the listener
	// always sets, so a reader tells an answer that names it from one that does not.
	LastSeen  *int64 `json:"last_seen"`
	MachineID string `json:"machine_id"`
	Role      string `json:"role"`
	Title     string `json:"title"`
}

// RoleRefusal is the 404 of a role with no live holder, which GET /v1/roles/<role> answers, a
// role send through POST /v1/messages/publish that kept nothing answers - one with keep false, one
// that names no source session and delivers no Dispatch post (its Error says so), or one whose keep
// failed - and a send marked with a role through POST /v1/messages/send that kept nothing answers,
// with Code CodeRoleNotKept. HolderState says which of the three states the claim's holder is in, so a caller can tell
// a holder that is merely unresponsive - stalled, still claiming, still being stored for - from one
// that is gone.
// ClaimReleased is on every lapsed answer and is always false: a lookup takes nothing from a
// holder, whatever its state, so a caller that used to read this answer as "the role is free now"
// is told plainly that the claim still stands. A listener of an earlier release leaves some of
// the fields out, which decodes as their zero values.
type RoleRefusal struct {
	// Code is CodeRoleNotKept on the send route's 404 for a marked send that kept nothing, and
	// absent from every other answer of this shape.
	Code   string    `json:"code,omitempty"`
	Error  string    `json:"error"`
	Reason RoleState `json:"reason"`
	Holder string    `json:"holder,omitempty"`
	// HolderEpoch is the holder epoch of the claim the lapsed holder still holds
	// (store.RoleClaim.HolderEpoch), as the 200 reports it beside the live holder. Absent for a
	// role no claim stands for, and for a claim that carries no epoch.
	HolderEpoch uint64       `json:"holder_epoch,omitempty"`
	HolderState SessionState `json:"holder_state,omitempty"`
	// ClientInstanceID is the process the lapsed holder's claim names
	// (store.RoleClaim.ClientInstanceID), as the 200 reports it beside the live holder: it is
	// how a client reading this answer sees that the role is held under its own session id by
	// another process. Absent for a role no claim stands for, and for a claim that names no
	// process - one an earlier build wrote, or one whose claimant stated none.
	ClientInstanceID string `json:"client_instance_id,omitempty"`
	// HandedBack is the hand-back mark the lapsed holder's claim carries
	// (store.RoleClaim.HandedBack), as the 200 reports it beside the live holder: the holder
	// gave this role back through a release that could not free the claim, so no registration
	// renews it any more and the role claim reaper frees the role once that renewal has
	// lapsed, a live window and up to one reap interval later.
	// Absent for a role no claim stands for, and for a claim no such release reached.
	HandedBack bool `json:"handed_back,omitempty"`
	// ClaimRevision is the role's claim revision, as the 200 reports it: the revision of the
	// claim a lapsed holder still holds, and zero for an unclaimed role, so a scheduler
	// reading this 404 can claim the role with if_claim_revision and have that claim refused
	// if the role moved in between.
	ClaimRevision uint64 `json:"claim_revision"`
	// ClaimedAt is the moment of the grant that wrote the claim the lapsed holder still holds
	// (store.RoleClaim.ClaimedAt), in milliseconds since 1970-01-01T00:00:00Z, as the 200 reports
	// it beside the live holder: no renewal changes it, so a reader of two answers tells a grant
	// from a renewal. Absent for a role no claim stands for, and for a claim whose record holds no
	// grant time (a bare session id an earlier build stored).
	ClaimedAt int64 `json:"claimed_at,omitempty"`
	// LastSeen is the lapsed holder's last registration in unix milliseconds, absent when the
	// listener can no longer name one.
	LastSeen      *int64 `json:"last_seen,omitempty"`
	ClaimReleased *bool  `json:"claim_released,omitempty"`
	// Answering is true on GET /v1/roles/<role>'s 404 when the role is a Legion role token whose
	// project last said that its daemon answers for its stopped agents (the listener's
	// legionProjectAnswers), the flag a role send's hand-off to that daemon reads first, whether
	// or not the registry holds a session of the role. The publish and send routes' 404s leave it
	// out. An edge listener, which hands nothing off, never sets it, and a listener that predates
	// the field leaves it out, which reads as false.
	Answering bool `json:"answering,omitempty"`
}

// RoleSendFailure is the 504 of a role send through POST /v1/messages/publish whose delivery
// window ended with no forward the stream stored for its holder. Reason is delivery_failed: no
// live holder to forward to, a read that failed or ran out of time, or a forward the stream did
// not acknowledge storing (a listener of an earlier release also answered receipt_timeout). Holder
// is the holder the send last resolved, empty when none was; Attempts counts the forwards it made,
// every one the same envelope under one event_id.
type RoleSendFailure struct {
	Error     string `json:"error"`
	Reason    string `json:"reason"`
	EventID   string `json:"event_id"`
	DedupeKey string `json:"dedupe_key"`
	Holder    string `json:"holder"`
	Attempts  int    `json:"attempts"`
}

// CapabilityRefusal is the 403 of a role send whose holder cannot take the payload's delivery
// mode: it does not advertise the mode, or the mode cannot be read unambiguously. Reason is
// capability, and its error reads as /v1/messages/send's answer to the same refusal.
type CapabilityRefusal struct {
	Error  string `json:"error"`
	Reason string `json:"reason"`
	Holder string `json:"holder"`
}

// LegionAgentEntry is one Legion session as the listener's Legion agent registry stores it
// (internal/legionagents), and as the Legion daemon's mirror writes it (PUT
// /v1/legion/agents/sessions/<session_id>, and each entry of LegionAgentBatch). Readers ignore
// fields they do not know, so a later writer may add some.
type LegionAgentEntry struct {
	// SessionID is the Oh My Pi or Claude Code session id.
	SessionID string `json:"session_id"`
	// LegionProject is the Legion project token the daemon's role tokens carry (claim.ProjectToken,
	// legionProjectToken in packages/contracts): legion.yaml's project lowercased with every
	// non-alphanumeric dropped. It is not the Dispatch project.
	LegionProject string `json:"legion_project"`
	// Issue is the Dispatch issue key the session works, upper case.
	Issue string `json:"issue"`
	// Role is one of the six workflow roles (legionclaim.Roles), a role the issue's plan defines in
	// its settings or a role the issue's plan defines: a name of the role grammar
	// ^[a-z][a-z0-9-]{0,31}$ but controller.
	Role string `json:"role"`
	// RoleToken is legion-<legion_project>-<issue lower-cased>-<role>, byte for byte what
	// claim.NewToken and roleToken build.
	RoleToken string `json:"role_token"`
	// Title is the session's title as stamped (`Legion tester · ACME-71`).
	Title string `json:"title"`
	// Harness is omp or claude.
	Harness string `json:"harness"`
	// StartedAt is when the session started, RFC 3339 UTC.
	StartedAt string `json:"started_at"`
	// RecordedAt is when the listener first recorded the session, RFC 3339 UTC. The listener sets
	// it on every entry it stores and answers; a writer's value is ignored, so a writer leaves it
	// out.
	RecordedAt string `json:"recorded_at,omitempty"`
}

// LegionAgent is an entry with what a read derives from the other sessions of its role token,
// ordered by started_at: the session that replaced it and when, both nil for the newest. Neither
// is stored.
type LegionAgent struct {
	LegionAgentEntry
	ReplacedBy *string `json:"replaced_by"`
	ReplacedAt *string `json:"replaced_at"`
}

// LegionAgentAnswer is one Legion agent registry entry as a read answers it: the entry, the
// session that replaced it within its role token (LegionAgent), whether its session is answering
// now, and whether its project's daemon answers for it. All three are derived at the read and none
// is stored.
//
// Live is the session's own registration state, as every reader of the session registry judges
// it (session.StateOf): true only while that registration is within the live window, never
// membership alone, of the session cache or of the registry. So live false does not say the agent
// has ended: a session past the live window is unresponsive and keeps everything of its own, and
// only a session the registry calls gone has stopped.
//
// Answering is the flag the entry's project last stated in its answering record (LegionProject),
// false while the project has stated none: the condition the listener's hand-off reads on the
// project (its answeringAgent). A reader that sends a message to a stopped agent so that its
// daemon answers it sends it only while this is
// true, since a send the listener hands to no daemon is stored for a session that will not run
// again. A listener that predates the field leaves it out, which decodes as false.
type LegionAgentAnswer struct {
	LegionAgent
	Live      bool `json:"live"`
	Answering bool `json:"answering"`
}

// LegionAgentList is a listing's answer, `[]` when the registry holds no entry.
type LegionAgentList struct {
	Entries []LegionAgentAnswer `json:"entries"`
}

// LegionRoleAgentList is the role read's answer (GET /v1/legion/agents/roles/<role_token>): the
// role token's entries, newest first, the first being its current holder, and Answering, the flag
// the role token's own project last stated in its answering record, false while the project has
// stated none. It is written out whether the read holds entries or not, so a reader learns whether
// a daemon answers for a role the registry holds no entry for: a reader that keeps a message for
// such a role for its first holder does so only while one does. An edge listener answers it
// only for a role of one of its token's projects, and false for any other. A listener that
// predates the field leaves it out, which decodes as false.
type LegionRoleAgentList struct {
	LegionAgentList
	Answering bool `json:"answering"`
}

// LegionAgentBatch is the body of PUT /v1/legion/agents, a batch of at most 256 entries
// (legionagents.MaxBatch) in at most 4 MiB, the /v1 body limit (apiBodyLimit in cmd/listener),
// and its 200's answer: the entries as stored, each with its recorded_at.
type LegionAgentBatch struct {
	Entries []LegionAgentEntry `json:"entries"`
}

// LegionProjectRequest is the body of PUT /v1/legion/projects/<legion_project>: the project's
// answering record, which the Legion daemon writes at boot and every minute (its agent registry
// mirror's heartbeat). Answering is a pointer because the listener refuses a body that leaves it
// out, 400, rather than read it as false. UpdatedAt is RFC 3339 UTC.
type LegionProjectRequest struct {
	Answering *bool  `json:"answering,omitempty"`
	UpdatedAt string `json:"updated_at,omitempty"`
}

// LegionProject is a Legion project's answering record as the registry stores it, under the key
// project.<legion_project>, and as PUT /v1/legion/projects/<legion_project> answers it: whether
// the project's daemon answers for its stopped agents, and when it last said so (RFC 3339 UTC).
// The listener hands the project's messages to the daemon while Answering is true, whether or not
// the daemon runs now: only the flag it last stated counts, never the record's age, so a daemon
// that stated true and stopped still gets its agents' messages, which JetStream holds until it
// reads them. UpdatedAt is for an operator's reading.
type LegionProject struct {
	Answering bool   `json:"answering"`
	UpdatedAt string `json:"updated_at"`
}

// LegionHandoff is what the listener publishes, on LegionHandoffSubject(<legion_project>,
// <session_id>), for a message no session took that a stopped Legion agent's daemon answers in its
// place: the topic the message was for (the agent's own, or its role's), the agent session it is
// for (the session addressed, or the role's newest), that session's role token and Legion project
// token, and the envelope exactly as it would have been delivered to the agent. It is
// LegionAgentHandoffSchema (packages/contracts/src/legion-handoff.ts), which a daemon's hand-off
// reader is to decode; no daemon reads it yet, and the daemon's own notices opt out of the
// hand-off (MessageBody.Handoff), so they wait for a live holder instead.
type LegionHandoff struct {
	OriginalTopic string   `json:"original_topic"`
	TargetSession string   `json:"target_session"`
	RoleToken     string   `json:"role_token"`
	Project       string   `json:"project"`
	Envelope      Envelope `json:"envelope"`
}

// LegionHandoffSubject is the subject the listener publishes a LegionHandoff for session on,
// notifications.legion.<project>.agents.<session>, project being the Legion project token role
// tokens carry (not the Dispatch project key). The notification stream retains it, for a
// project's daemon to read through one durable consumer filtered to LegionHandoffSubject(project,
// ">"); that consumer is not built yet.
// It is legionAgentHandoffSubject in packages/contracts/src/legion-handoff.ts.
func LegionHandoffSubject(project, session string) string {
	return "notifications.legion." + project + ".agents." + session
}

// The values of Health.Status.
const (
	// HealthStarting: the pod does not serve yet.
	HealthStarting = "starting"
	// HealthNotReady (503): the pod has not bound its durable because its selection state refuses
	// every call.
	HealthNotReady = "not_ready"
	// HealthHealthy (200): every dependency answers.
	HealthHealthy = "healthy"
	// HealthDegraded (200): the pod serves, and Error names what it reports.
	HealthDegraded = "degraded"
	// HealthUnhealthy (503): a fault the pod does not repair by serving, named in Error.
	HealthUnhealthy = "unhealthy"
	// HealthWaiting (503): the pod awaits one or more copied buckets, named in MissingBuckets.
	HealthWaiting = "waiting"
)

// Health is the body of every GET /healthz answer. Every answer carries Google and OIDC, which
// report and never decide its status. A starting answer carries Status and an optional Error
// naming what it waits for beside them; an answer about one failed dependency carries Status and
// Error beside them, and only the fields that name that dependency further (Bucket and Key,
// ConsumerNames and ConsumerNamesUnknown, or MissingBuckets); a waiting answer carries Status,
// Error and MissingBuckets; a not_ready answer carries Status, Error, Bucket, ConsumerNames,
// Reason and, where they apply, Key and Cutover; every other answer carries the fields below that
// apply to it. The fields are declared in the alphabetical order of their JSON names; a new field
// keeps that order. A group of fields some answers carry at their zero values is an embedded
// pointer, set on every answer that carries the group.
type Health struct {
	// Bucket names the selection bucket on a not_ready start answer or a stalled cutover marker
	// read.
	Bucket string `json:"bucket,omitempty"`
	// CICache is not_applicable on a listener that mounts no GitHub webhook route, which keeps no
	// CI cache.
	CICache string `json:"ci_cache,omitempty"`
	// ConsumerNames is the session consumer naming mode ("fixed", "fresh", or "UNKNOWN" when the
	// durable consumer read failed and left the mode unconfirmed on the server).
	ConsumerNames string `json:"consumer_names,omitempty"`
	// ConsumerNamesUnknown explains why ConsumerNames is "UNKNOWN".
	ConsumerNamesUnknown string `json:"consumer_names_unknown,omitempty"`
	// Cutover is the selection sentinel's cutover marker on a not_ready start answer whose cutover
	// is not done, including an empty string when the sentinel carries no cutover marker yet.
	Cutover *string `json:"cutover,omitempty"`
	// Error optionally names what a starting answer waits for, or what made the answer waiting,
	// degraded, unhealthy or not_ready; a degraded answer carries each report after the one before
	// it.
	Error string `json:"error,omitempty"`
	// Google is whether the listener has read the discovery document of Google's issuer, which its
	// Google identity tokens are checked against: false until it has, when it answers each of them
	// 503, true after, and null on a listener that takes no Google identity token.
	Google *bool `json:"google"`
	// Key names the selection bucket's sentinel key on a not_ready start answer or a stalled
	// cutover marker read.
	Key string `json:"key,omitempty"`
	// MissingBuckets lists the copied KV buckets the listener found missing. A required bucket
	// holds a start; a running listener reports missing buckets while it continues to serve.
	MissingBuckets []string `json:"missing_buckets,omitempty"`
	// DurableLag is the durable consumer's lag, on the healthy answer and every degraded one that
	// keeps its fields.
	*DurableLag
	// OIDC is the same for the issuer of the ENVOY_OIDC_ISSUER pair, which the listener's projected
	// service-account tokens are checked against: null on a listener that takes none.
	OIDC *bool `json:"oidc"`
	// Reason names why a fresh start's selection state is not_ready.
	Reason string `json:"reason,omitempty"`
	// RoleClaimRepair is the role claim copy's last whole read, on the healthy answer and every
	// degraded one that keeps its fields.
	RoleClaimRepair *RoleClaimRepair `json:"role_claim_repair,omitempty"`
	// SessionCache is the session cache's state, on the healthy answer and every degraded one that
	// keeps its fields.
	*SessionCache
	// Status is one of the Health constants.
	Status string `json:"status"`
}

// DurableLag is the durable consumer as its last info read gave it: the messages it has not
// delivered and those it delivered and waits on an acknowledgement for.
type DurableLag struct {
	NumAckPending int    `json:"num_ack_pending"`
	NumPending    uint64 `json:"num_pending"`
}

// SessionCache is the session cache as GET /healthz reports it, read in memory with no bucket call.
type SessionCache struct {
	SessionCacheReady bool `json:"session_cache_ready"`
	SessionCacheSize  int  `json:"session_cache_size"`
	// SessionGoneHorizon is the gone horizon the registry judges a record by, beside the maximum
	// age, so an operator can see whether a record stands long enough for the horizon to be
	// reached. The listener warns at its start when the age is at or below the horizon.
	SessionGoneHorizon string `json:"session_gone_horizon"`
	// SessionMaxAge is the maximum age the session bucket carries, which the registry reads back
	// after it writes the deployment's own: with the setting unset it is the age the bucket
	// already had.
	SessionMaxAge string `json:"session_max_age"`
	// SessionWatchError is the session watcher's error, empty while it watches.
	SessionWatchError string `json:"session_watch_error"`
}

// RoleClaimRepair is the role_claim_repair field of a GET /healthz answer: the role claim
// watcher's last whole read of the role bucket that completed, which repairs the copy every claim
// view answers from, beside the bound its age is held to. The two fields that name that read are
// null until one has completed, so a reader never takes the zero time for a read; the counts are 0
// then, as they are for the first read of an epoch, which fills the copy rather than repairing it.
type RoleClaimRepair struct {
	// CompletedAt is when the read completed, RFC 3339 in UTC.
	CompletedAt *string `json:"completed_at"`
	// AgeSeconds is how long before the answer the read completed, on the listener's clock.
	AgeSeconds *float64 `json:"age_seconds"`
	// BoundSeconds is the age past which the answer is degraded.
	BoundSeconds float64 `json:"bound_seconds"`
	// PutBack and TookOut are the claims the read put back into the copy and took out of it.
	PutBack int `json:"put_back"`
	TookOut int `json:"took_out"`
}
