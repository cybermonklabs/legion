// Package legionacp is Legion's extension of ACP, the Agent Client Protocol (version 1): the
// names of its _meta keys, methods and authentication method, and the shapes they carry. The
// harness's gateway serves it, and a client of the harness, such as the daemon or Dispatch, speaks
// it through this package; no other code spells these names. It lives in the envoy module so that
// Dispatch can import it.
//
// Every name is under Namespace, the reverse-DNS name of a domain Legion's maintainers control, as
// ACP asks of a name outside the protocol
// (https://agentclientprotocol.com/protocol/v1/extensibility): a _meta key is Namespace/<name>
// and a method _Namespace/<name>. MethodSteering and MethodRewind follow existing ACP conventions.
package legionacp

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/listenerwire"
)

// Namespace prefixes every Legion name.
const Namespace = "dev.theorem.legion"

// The _meta keys.
const (
	// KeyExtensions holds an ExtensionSet in initialize's agentCapabilities._meta; any value under
	// it in a client's clientCapabilities._meta opts the client in to MethodTurnEnded and MethodRewound.
	KeyExtensions = Namespace
	// KeyReplay in agentCapabilities._meta says how session/load replays: ReplayFromCheckpoint.
	KeyReplay = Namespace + "/replay"

	// KeyDeliveryID, KeyWake and KeySource are read from session/prompt and _session/steering.
	KeyDeliveryID   = Namespace + "/deliveryId"
	KeyWake         = Namespace + "/wake"
	KeySource       = Namespace + "/source"
	KeySender       = Namespace + "/sender"       // sender of a projected Legion input
	KeyEventSession = Namespace + "/eventSession" // the source of a sequence projected on another session
	// KeyAgent, KeyAgentDefinition, KeyWorkspace and KeyTools are read from session/new, whose
	// KeyDeliveryID makes a repeated session/new answer the first session. KeyAgent names an
	// agent definition and KeyAgentDefinition carries one (an AgentDefinition); a session/new
	// holds one of the two or neither, never both.
	// On session/fork, KeyWorkspace accepts a workspace reference, "shared", or null.
	// Omit it to make a separate worktree when the source has a workspace.
	KeyAgent           = Namespace + "/agent"
	KeyAgentDefinition = Namespace + "/agentDefinition"
	KeyWorkspace       = Namespace + "/workspace"
	KeyTools           = Namespace + "/tools"
	KeyBudgetKey       = Namespace + "/budgetKey"
	KeyWait            = Namespace + "/wait"
	KeyState           = Namespace + "/state" // session/list's session state
	// KeyToken carries the gateway token in an authenticate request of AuthMethodToken.
	KeyToken = Namespace + "/token"
	// KeyActingFor names the person or session a service is relaying a request for.
	KeyActingFor = Namespace + "/actingFor"
	// KeyAfterSeq is read from session/load.
	KeyAfterSeq = Namespace + "/afterSeq"
	// KeyLoad holds a LoadResult in session/load's answer.
	KeyLoad = Namespace + "/load"
	// KeyTurnEnded holds a TurnEnded in session/prompt's answer.
	KeyTurnEnded = Namespace + "/turnEnded"
	// KeyQuarantineReason describes a set-aside session on close, load, and session/update.
	KeyQuarantineReason = Namespace + "/quarantineReason"
	// KeyCreationAttempt carries the nonsecret UUID of a Dispatch session/new attempt.
	KeyCreationAttempt = Namespace + "/creationAttempt"

	// KeySeq is on every session/update that shows a committed event: the event's seq (for a
	// checkpoint's window items, the checkpoint's).
	KeySeq = Namespace + "/seq"
	// KeyDelta is on every session/update that is a token delta, holding a Delta.
	KeyDelta = Namespace + "/delta"
	// KeyTurn and KeyStep name the model reply an update shows.
	KeyTurn = Namespace + "/turn"
	KeyStep = Namespace + "/step"
	// KeyCheckpoint marks the updates that show a checkpoint's window items.
	KeyCheckpoint = Namespace + "/checkpoint"

	// KeySessionID, KeyRootSessionID, KeyParentSessionID (children only), KeySubagent (a JSON
	// bool), KeyAgent and KeyToolCallID are on every MCP tools/call the harness sends: the calling
	// session's identity, which a server such as Dispatch's reads, and the tool_planned call id,
	// its idempotency key.
	KeySessionID       = Namespace + "/sessionId"
	KeyRootSessionID   = Namespace + "/rootSessionId"
	KeyParentSessionID = Namespace + "/parentSessionId"
	KeySubagent        = Namespace + "/subagent"
	KeyToolCallID      = Namespace + "/toolCallId"
	// KeyCursor is the fork point for session/fork; when omitted, the fork starts after the
	// source's head. KeyTools can narrow the tools available from the source at the fork point;
	// omitting KeyTools retains that subset.
	KeyCursor = Namespace + "/cursorId"
	// KeyHeadSeq is required on MethodRewind and names the head the client observed.
	KeyHeadSeq = Namespace + "/headSeq"
	// KeyRewoundAt is the rewind checkpoint's seq in the answer to a cleared prompt.
	KeyRewoundAt = Namespace + "/rewoundAt"
)

// ReplayFromCheckpoint is KeyReplay's value: session/load replays the newest checkpoint's window
// items and the events after it, never the whole log.
const ReplayFromCheckpoint = "from-checkpoint"

// The methods and the notifications.
const (
	MethodSubmit    = "_" + Namespace + "/submit"
	MethodState     = "_" + Namespace + "/state"
	MethodCompact   = "_" + Namespace + "/compact"
	MethodHistory   = "_" + Namespace + "/history"
	MethodClose     = "_" + Namespace + "/close"
	MethodWorkspace = "_" + Namespace + "/workspace"
	MethodTurnEnded = "_" + Namespace + "/turn_ended"
	MethodBTW       = "_" + Namespace + "/btw"
	MethodRewound   = "_" + Namespace + "/rewound"
)

// MethodSteering is the steering convention of Claude Code's ACP adapter, Nori and Martty: a
// message into the running turn. The harness commits it as a MethodSubmit of a wake input.
const MethodSteering = "_session/steering"

// MethodRewind is JetBrains AIR's ACP v1 rewind extension.
const MethodRewind = "_session/rewind"

const (
	// AirMetaKey carries the JetBrains capabilities object in initialize's _meta.
	AirMetaKey = "jetbrains"
	// AirCapabilityRewind is the AIR capability both peers declare to enable MethodRewind.
	AirCapabilityRewind = "sessionRewind"
)

// JetBrainsCapabilities is the value of initialize's AirMetaKey.
type JetBrainsCapabilities struct {
	AIR AirCapabilities `json:"air"`
}

// AirCapabilities describes the AIR protocol version and the capabilities a peer declares.
type AirCapabilities struct {
	Version      int      `json:"version"`
	Capabilities []string `json:"capabilities"`
}

// RewindCapability is the AIR v1 rewind declaration sent by the harness and its client.
func RewindCapability() JetBrainsCapabilities {
	return JetBrainsCapabilities{AIR: AirCapabilities{Version: 1, Capabilities: []string{AirCapabilityRewind}}}
}

// ParseCursor reads an AIR cursor: after:<seq> keeps that event, while before:<seq> keeps its
// predecessor on the line.
func ParseCursor(s string) (seq int64, before bool, err error) {
	kind, id, _ := strings.Cut(s, ":")
	if (kind == "before" || kind == "after") && strings.IndexFunc(id, func(r rune) bool { return r < '0' || r > '9' }) == -1 {
		if n, err := strconv.ParseInt(id, 10, 64); err == nil && n > 0 {
			return n, kind == "before", nil
		}
	}
	return 0, false, fmt.Errorf("cursor %q must be before:<seq> or after:<seq> with a positive event sequence", s)
}

// AuthMethodToken is the authentication method a network listener of the gateway offers: the
// client sends its configured token in KeyToken of an authenticate request, before any other
// request.
const (
	AuthMethodToken     = Namespace + "/token"
	AuthMethodTokenName = "Legion gateway token"
)

// Version is the version of the extensions this package names.
const Version = 1

// ExtensionSet is the value of KeyExtensions in initialize's agentCapabilities._meta.
type ExtensionSet struct {
	Version       int      `json:"version"`
	Requests      []string `json:"requests"`
	Prompt        []string `json:"prompt"`
	NewSession    []string `json:"newSession"`
	LoadSession   []string `json:"loadSession"`
	Update        []string `json:"update"`
	Methods       []string `json:"methods"`
	Notifications []string `json:"notifications"`
}

// Extensions is the set the harness states.
func Extensions() ExtensionSet {
	return ExtensionSet{
		Version:       Version,
		Requests:      []string{KeyActingFor},
		Prompt:        []string{KeyDeliveryID, KeyWake, KeySource},
		NewSession:    []string{KeyAgent, KeyAgentDefinition, KeyWorkspace, KeyTools, KeyDeliveryID, KeyCreationAttempt, KeyBudgetKey},
		LoadSession:   []string{KeyAfterSeq},
		Update:        []string{KeySeq, KeyDelta, KeyTurn, KeyStep, KeyDeliveryID, KeySource, KeyCheckpoint, KeyWait, KeyQuarantineReason},
		Methods:       []string{MethodSubmit, MethodState, MethodCompact, MethodHistory, MethodClose, MethodWorkspace, MethodSteering, MethodBTW, MethodRewind},
		Notifications: []string{MethodTurnEnded, MethodRewound},
	}
}

// ErrorData is the data of every JSON-RPC error the harness's gateway answers. Code names the
// refusal, so a client tells refusals apart without reading the message; SessionID and State name
// the affected session, where there is one. Detail is the reason in words. HeadSeq is the
// current head with ErrHeadMoved.
type ErrorData struct {
	Code      string `json:"code"`
	SessionID string `json:"sessionId,omitempty"`
	State     string `json:"state,omitempty"`
	Detail    string `json:"detail,omitempty"`
	HeadSeq   int64  `json:"headSeq,omitempty"`
}

// The codes of ErrorData.
const (
	// ErrSessionEnded refuses an input to a session that has ended, and answers a prompt whose
	// session ended before a turn took its input.
	ErrSessionEnded = "session_ended"
	// ErrSessionQuarantined means the session is set aside and cannot take a prompt now.
	ErrSessionQuarantined = "session_quarantined"
	ErrUnsupportedEvent   = "unsupported_event"
	// ErrSessionNotFound names a session id the harness does not hold.
	ErrSessionNotFound = "session_not_found"
	// ErrInvalidParams refuses a request whose params or _meta the gateway cannot take.
	ErrInvalidParams = "invalid_params"
	// ErrInternalFrameURI refuses a checkpoint frame URI supplied as client input.
	ErrInternalFrameURI = "internal_frame_uri"
	// ErrPromptTooLarge means the prompt cannot fit in any of the session's configured model windows.
	ErrPromptTooLarge = "prompt_too_large"
	// ErrForbidden means the request's actor may not take the action on the session.
	ErrForbidden = "forbidden"
	// ErrDeliveryTaken means another actor or relay already used the delivery id.
	ErrDeliveryTaken = "delivery_id_taken"
	// ErrAuthRequired refuses every request on a listener's connection until the client
	// authenticates with AuthMethodToken.
	ErrAuthRequired = "auth_required"
	// ErrMethodNotFound answers an ACP method the harness does not serve.
	ErrMethodNotFound = "method_not_found"
	// ErrInternal answers a failure of the harness itself, such as its database.
	ErrInternal = "internal"
	// ErrHeadMoved refuses a rewind made against a stale head.
	ErrHeadMoved = "head_moved"
	// ErrNoWindow refuses a fork whose source has no checkpoint to copy.
	ErrNoWindow = "no_window"
	// ErrNoAgentDefinition refuses a fork without a recorded source definition.
	ErrNoAgentDefinition = "no_agent_definition"
	// ErrWorktreeFailed means an explore fork did not get its own worktree.
	ErrWorktreeFailed = "worktree_failed"
	// ErrToolsUnsupported means the model cannot enforce the by-the-way fork's tool limits.
	ErrToolsUnsupported = "tools_unsupported"
	// ErrBTWTimeout means the by-the-way fork did not finish within the requested deadline.
	ErrBTWTimeout = "btw_timeout"
)

var stopReasons = map[string]acp.StopReason{
	"done":             acp.StopReasonEndTurn,
	"cancelled":        acp.StopReasonCancelled,
	"context_overflow": acp.StopReasonMaxTokens,
	"output_limit":     acp.StopReasonMaxTokens,
	"cost_limit":       acp.StopReasonMaxTurnRequests,
	"step_limit":       acp.StopReasonMaxTurnRequests,
	"refused_loop":     acp.StopReasonMaxTurnRequests,
	"model_refused":    acp.StopReasonRefusal,
	"provider_error":   acp.StopReasonEndTurn,
	"history_refused":  acp.StopReasonEndTurn,
}

// StopReason is the ACP stop reason of a turn code, and whether the table holds the code; an
// unknown code reads as end_turn.
func StopReason(code string) (acp.StopReason, bool) {
	reason, ok := stopReasons[code]
	if !ok {
		return acp.StopReasonEndTurn, false
	}
	return reason, true
}

// Delta is KeyDelta's value. After is the seq of the last committed event the stream sent before
// the delta, so a client can place it. Failed marks a notice that the model's attempt at this
// step stopped part way and the next listed model answers: ACP cannot take back text a client
// already shows. WaitUntil marks a notice that the turn waits, as for a provider's retry-after.
type Delta struct {
	After     int64      `json:"after"`
	Turn      int        `json:"turn,omitempty"`
	Step      int        `json:"step,omitempty"`
	Failed    bool       `json:"failed,omitempty"`
	WaitUntil *time.Time `json:"waitUntil,omitempty"`
}

// AgentDefinition is KeyAgentDefinition's value: an agent definition file's text, kept by its
// digest, under the name it is listed as.
type AgentDefinition struct {
	Name string `json:"name"`
	Body string `json:"body"`
}

// WorkspaceRef names a session's workspace: the executor beside it and the directory there.
type WorkspaceRef struct {
	ExecutorID string `json:"executorId"`
	Dir        string `json:"dir"`
}

// LoadResult is KeyLoad's value: the seq session/load replayed to, and whether it opened with the
// newest checkpoint.
type LoadResult struct {
	HeadSeq         int64 `json:"headSeq"`
	FromCheckpoint  bool  `json:"fromCheckpoint"`
	ReplayStoppedAt int64 `json:"replayStoppedAt,omitempty"`
	BytesRead       int64 `json:"bytesRead,omitempty"`
	RowsRead        int64 `json:"rowsRead,omitempty"`
}

// Usage is what a turn's model calls consumed.
type Usage struct {
	Input      int     `json:"input"`
	Output     int     `json:"output"`
	CacheWrite int     `json:"cacheWrite"`
	WebSearch  int     `json:"webSearch,omitempty"`
	CacheRead  int     `json:"cacheRead"`
	Reasoning  int     `json:"reasoning"`
	CostUSD    float64 `json:"costUsd"`
}

// TurnEnded is the params of MethodTurnEnded, and KeyTurnEnded's value in session/prompt's answer,
// where InputSeq is the prompt's own input. Code is the harness's turn code, of which the answer's
// stop reason is a coarser reading.
type TurnEnded struct {
	SessionID string  `json:"sessionId"`
	Seq       int64   `json:"seq"`
	Turn      int     `json:"turn"`
	Code      string  `json:"code"`
	Model     string  `json:"model"`
	Usage     Usage   `json:"usage"`
	InputSeqs []int64 `json:"inputSeqs"`
	InputSeq  int64   `json:"inputSeq,omitempty"`
	Limit     string  `json:"limit,omitempty"`
}

// Wait is the transient wait reported in a session/update.
type Wait struct {
	Turn   int       `json:"turn"`
	Until  time.Time `json:"until"`
	Reason string    `json:"reason"`
}

// SubmitParams is MethodSubmit's request: an input committed without waiting for any turn. Wake
// defaults to true. A submit with no delivery id gets one, so only a client that names one can
// repeat it safely. Source is acp, envoy or dispatch, acp by default.
type SubmitParams struct {
	SessionID    string                     `json:"sessionId"`
	Prompt       []acp.ContentBlock         `json:"prompt"`
	DeliveryID   string                     `json:"deliveryId,omitempty"`
	Wake         *bool                      `json:"wake,omitempty"`
	Source       string                     `json:"source,omitempty"`
	Meta         acp.Meta                   `json:"_meta,omitempty"`
	AnswerOrigin *listenerwire.AnswerOrigin `json:"answerOrigin,omitempty"`
}

// SubmitResult answers MethodSubmit once the input is committed: its seq, whether its delivery id
// was already in the log (then Seq is the first input's), and the turn that was running when it
// committed, 0 for none. A wake input that joined a running turn is listed in that turn's
// turn_ended; one that commits as the turn ends starts the next turn instead.
type SubmitResult struct {
	Seq              int64  `json:"seq"`
	Dup              bool   `json:"dup"`
	JoinedTurn       int    `json:"joinedTurn"`
	QuarantineReason string `json:"quarantineReason,omitempty"`
}

// SessionParams names a session: MethodState's request.
type SessionParams struct {
	SessionID string   `json:"sessionId"`
	Meta      acp.Meta `json:"_meta,omitempty"`
}

// StateResult answers MethodState from the session's head row.
type StateResult struct {
	SessionID     string        `json:"sessionId"`
	Owner         string        `json:"owner"`
	State         string        `json:"state"`
	Agent         string        `json:"agent"`
	AgentDigest   string        `json:"agentDigest,omitempty"`
	Key           string        `json:"key,omitempty"`
	BudgetKey     string        `json:"budgetKey,omitempty"`
	Workspace     *WorkspaceRef `json:"workspace,omitempty"`
	Parent        string        `json:"parent,omitempty"`
	Root          string        `json:"root"`
	Depth         int           `json:"depth"`
	HeadSeq       int64         `json:"headSeq"`
	CheckpointSeq int64         `json:"checkpointSeq"`
	OpenTurn      int           `json:"openTurn"`
	PendingInputs []int64       `json:"pendingInputs"`
	OpenCalls     []string      `json:"openCalls"`
	LeaseOwner    string        `json:"leaseOwner,omitempty"`
	LeaseEpoch    int64         `json:"leaseEpoch"`
	LeaseExpires  *time.Time    `json:"leaseExpiresAt,omitempty"`
	CreatedAt     time.Time     `json:"createdAt"`

	AgentDefinition  *DefinitionSource `json:"agentDefinition,omitempty"`
	QuarantineReason string            `json:"quarantineReason,omitempty"`
}

type DefinitionSource struct {
	Origin string `json:"origin"`
	Digest string `json:"digest"`
}

// CompactParams is MethodCompact's request. An empty Method asks for the agent definition's order
// of methods. A request with no delivery id gets one.
type CompactParams struct {
	SessionID  string   `json:"sessionId"`
	Method     string   `json:"method,omitempty"`
	DeliveryID string   `json:"deliveryId,omitempty"`
	Meta       acp.Meta `json:"_meta,omitempty"`
}

// CompactResult is the checkpoint or compaction_failed event that ended MethodCompact.
type CompactResult struct {
	Seq  int64  `json:"seq"`
	Kind string `json:"kind"`
}

// HistoryParams is MethodHistory's request: the events with From <= seq <= To, at most HistoryPage
// of them.
type HistoryParams struct {
	SessionID string   `json:"sessionId"`
	From      int64    `json:"from"`
	To        int64    `json:"to"`
	Meta      acp.Meta `json:"_meta,omitempty"`
}

// HistoryPage is the most events one MethodHistory answers.
const HistoryPage = 500

// HistoryResult answers MethodHistory. Next is the seq to ask from for the events after these, 0
// when they reach To or the log's head.
type HistoryResult struct {
	Events []HistoryEvent `json:"events"`
	Next   int64          `json:"next"`
}

// HistoryEvent is one event as MethodHistory shows it: the envelope and the body, without the raw
// bytes, which can be a provider's whole output. Abandoned marks an event off the session's
// current line. Session is set for an event stored by a fork's source.
type HistoryEvent struct {
	Seq       int64           `json:"seq"`
	Kind      string          `json:"kind"`
	At        time.Time       `json:"at"`
	Author    string          `json:"author"`
	Actor     string          `json:"actor,omitempty"`
	Via       string          `json:"via,omitempty"`
	Epoch     int64           `json:"epoch"`
	Body      json.RawMessage `json:"body"`
	RawSize   int             `json:"rawSize,omitempty"`
	Abandoned bool            `json:"abandoned,omitempty"`
	Session   string          `json:"session,omitempty"`
}

// RewindParams is MethodRewind's request. CursorID is an AIR cursor (ParseCursor); _meta must
// carry KeyHeadSeq, the head the client saw.
type RewindParams struct {
	SessionID string         `json:"sessionId"`
	CursorID  string         `json:"cursorId"`
	Meta      map[string]any `json:"_meta,omitempty"`
}

// RewindResult reports a committed outcome, including on a retry. Rewound is true after the
// checkpoint commits and the log confirms it. If a close refuses the request before its
// checkpoint commits, Rewound is false and Reason is "the session closed before the rewind ran".
// A fresh request on an ended session instead returns the session_ended error.
// If the session ends without a recorded outcome for the request, the gateway returns internal.
type RewindResult struct {
	Rewound bool           `json:"rewound"`
	Reason  string         `json:"reason,omitempty"`
	Meta    map[string]any `json:"_meta,omitempty"`
}

// BTWParams is MethodBTW's request. An empty Cursor starts after the source's head, and Tools
// defaults to keeping none. DeadlineMS zero has no deadline. Without DeliveryID, the fork's
// input gets the delivery ID "btw:<fork id>".
type BTWParams struct {
	SessionID  string   `json:"sessionId"`
	Question   string   `json:"question"`
	Cursor     string   `json:"cursorId,omitempty"`
	Tools      []string `json:"tools,omitempty"`
	DeliveryID string   `json:"deliveryId,omitempty"`
	DeadlineMS int64    `json:"deadlineMs,omitempty"`
}

// BTWResult reports a completed by-the-way fork. SessionID names the fork; Seq and Code come
// from its session_ended event.
type BTWResult struct {
	SessionID string `json:"sessionId"`
	Seq       int64  `json:"seq"`
	Answer    string `json:"answer"`
	Code      string `json:"code"`
	Usage     Usage  `json:"usage"`
}

// Rewound is MethodRewound's notification. ToSeq is the event the session continues from,
// and Seq is the rewind checkpoint's sequence.
type Rewound struct {
	SessionID string `json:"sessionId"`
	ToSeq     int64  `json:"toSeq"`
	Seq       int64  `json:"seq"`
}

// SteeringParams is MethodSteering's request. Its _meta may hold steering.idleBehavior
// "promptRequired": with no turn running, nothing is committed and the client sends the prompt as
// a session/prompt instead. KeyDeliveryID and KeySource apply as to a prompt.
type SteeringParams struct {
	SessionID string             `json:"sessionId"`
	Prompt    []acp.ContentBlock `json:"prompt"`
	Meta      acp.Meta           `json:"_meta,omitempty"`
}

// The steering convention's names. SteeringKey holds a SteeringMeta in a steering request's
// _meta, and a SteeringSupported in initialize's own _meta.
const (
	SteeringKey           = "steering"
	IdlePromptRequired    = "promptRequired"
	OutcomeInjected       = "injected"
	OutcomeStartedNewTurn = "startedNewTurn"
	// OutcomeQueued means the input is kept but the driver cannot start it now.
	OutcomeQueued         = "queued"
	OutcomePromptRequired = "promptRequired"
	ReasonNoRunningTurn   = "noRunningTurn"
)

// SteeringMeta is SteeringKey's value in a steering request's _meta.
type SteeringMeta struct {
	IdleBehavior string `json:"idleBehavior,omitempty"`
}

// SteeringResult answers MethodSteering: OutcomeInjected when the input joined the running turn,
// OutcomeStartedNewTurn when no turn ran, OutcomePromptRequired (Reason ReasonNoRunningTurn) when
// no turn ran and the client asked to send the prompt itself, and OutcomeQueued, with
// QuarantineReason, when the input is kept for a session set aside.
type SteeringResult struct {
	Outcome          string `json:"outcome"`
	Reason           string `json:"reason,omitempty"`
	QuarantineReason string `json:"quarantineReason,omitempty"`
}

// SteeringSupported is SteeringKey's value in initialize's own _meta.
type SteeringSupported struct {
	Supported bool `json:"supported"`
}

// CloseParams is MethodClose's request: end the session. Its driver cancels an open turn, ends the
// session, and closes the children it did not start detached. A request with no delivery id gets
// one.
type CloseParams struct {
	SessionID  string   `json:"sessionId"`
	Reason     string   `json:"reason,omitempty"`
	DeliveryID string   `json:"deliveryId,omitempty"`
	Meta       acp.Meta `json:"_meta,omitempty"`
}

// WorkspaceParams is MethodWorkspace's request: the session's workspace from now on, nil for none
// (then the session gets only the tools that run beside its driver), and why it changes. A request
// with no delivery id gets one.
type WorkspaceParams struct {
	SessionID  string        `json:"sessionId"`
	Workspace  *WorkspaceRef `json:"workspace"`
	Reason     string        `json:"reason"`
	DeliveryID string        `json:"deliveryId,omitempty"`
	Meta       acp.Meta      `json:"_meta,omitempty"`
}

// The reasons a workspace changes.
const (
	WorkspaceRelease = "release"
	WorkspacePause   = "pause"
)

// Committed answers MethodClose and MethodWorkspace once the request is committed:
// its seq, and whether its delivery id was already in the log. The session's driver acts on the
// request when it reads it.
type Committed struct {
	Seq              int64  `json:"seq"`
	Dup              bool   `json:"dup"`
	QuarantineReason string `json:"quarantineReason,omitempty"`
}
