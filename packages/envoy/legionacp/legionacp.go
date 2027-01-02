// Package legionacp is Legion's extension of ACP, the Agent Client Protocol (version 1): the
// names of its _meta keys, methods and authentication method, and the shapes they carry. The
// harness's gateway serves it, and a client of the harness, such as the daemon or Dispatch, speaks
// it through this package; no other code spells these names. It lives in the envoy module so that
// Dispatch can import it.
//
// Every name is under Namespace, the reverse-DNS name of a domain Legion's maintainers control, as
// ACP asks of a name outside the protocol
// (https://agentclientprotocol.com/protocol/v1/extensibility): a _meta key is Namespace/<name>
// and a method _Namespace/<name>. MethodSteering is the one exception: it is the steering
// convention other ACP agents and clients already share.
package legionacp

import (
	"encoding/json"
	"maps"
	"slices"
	"time"

	acp "github.com/coder/acp-go-sdk"
)

// Namespace prefixes every Legion name.
const Namespace = "dev.theorem.legion"

// The _meta keys.
const (
	// KeyExtensions holds an ExtensionSet in initialize's agentCapabilities._meta; any value under
	// it in a client's clientCapabilities._meta opts the client in to MethodTurnEnded.
	KeyExtensions = Namespace
	// KeyReplay in agentCapabilities._meta says how session/load replays: ReplayFromCheckpoint.
	KeyReplay = Namespace + "/replay"

	// KeyDeliveryID, KeyWake and KeySource are read from session/prompt and _session/steering.
	KeyDeliveryID = Namespace + "/deliveryId"
	KeyWake       = Namespace + "/wake"
	KeySource     = Namespace + "/source"
	// KeyMessageID holds a UUID in session/prompt and _session/steering of an agent program that a launcher
	// runs: the ID under which the program saves the message. The program's answer to initialize has true
	// under it in its _meta when the program reads it. A program that gives a message another messageId
	// when it sends its saved conversation again has this ID in the _meta of that session/update.
	KeyMessageID = Namespace + "/messageId"
	// KeyMessageKey is the dedupe_key of the envelope that brought the message. Envoy's program sends it
	// beside KeyDeliveryID. In a copy for the holder of a role, Envoy can put another key than the sender's.
	// The key does not say who wrote the message. A message without an envelope or without a key has none.
	KeyMessageKey = Namespace + "/key"
	// KeyAgent, KeyAgentDefinition, KeyWorkspace and KeyTools are read from session/new, whose
	// KeyDeliveryID makes a repeated session/new answer the first session. KeyAgent names an
	// agent definition and KeyAgentDefinition carries one (an AgentDefinition); a session/new
	// holds one of the two or neither, never both.
	KeyAgent           = Namespace + "/agent"
	KeyAgentDefinition = Namespace + "/agentDefinition"
	KeyWorkspace       = Namespace + "/workspace"
	KeyTools           = Namespace + "/tools"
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
	KeyStop      = Namespace + "/stop"
	KeyStopped   = Namespace + "/stopped"
	// KeyQuarantineReason is on an accepted close whose session is set aside.
	KeyQuarantineReason = Namespace + "/quarantineReason"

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
)

// ReplayFromCheckpoint is KeyReplay's value: session/load replays the newest checkpoint's window
// items and the events after it, never the whole log.
const ReplayFromCheckpoint = "from-checkpoint"

// The methods and the notification.
const (
	MethodSubmit           = "_" + Namespace + "/submit"
	MethodState            = "_" + Namespace + "/state"
	MethodCompact          = "_" + Namespace + "/compact"
	MethodHistory          = "_" + Namespace + "/history"
	MethodStop             = "_" + Namespace + "/stop"
	MethodStopComplete     = "_" + Namespace + "/stop_complete"
	MethodWorkspace        = "_" + Namespace + "/workspace"
	MethodTurnEnded        = "_" + Namespace + "/turn_ended"
	MethodVerifyPodDeleted = "_" + Namespace + "/verify_pod_deleted"
	MethodRetireDirectory  = "_" + Namespace + "/retire_directory"
	MethodRetirements      = "_" + Namespace + "/retirements"
	MethodFinishRetire     = "_" + Namespace + "/finish_retire"
)

// MethodSteering is the steering convention of Claude Code's ACP adapter, Nori and Martty: a
// message into the running turn. The harness commits it as a MethodSubmit of a wake input.
const MethodSteering = "_session/steering"

// AuthMethodToken is the authentication method a network listener of the gateway offers: the
// client sends its configured token in KeyToken of an authenticate request, before any other
// request.
const (
	AuthMethodToken     = Namespace + "/token"
	AuthMethodTokenName = "Legion gateway token"
)

// Version is the version of the extensions this package names.
const Version = 2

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
		NewSession:    []string{KeyAgent, KeyAgentDefinition, KeyWorkspace, KeyTools, KeyDeliveryID},
		LoadSession:   []string{KeyAfterSeq},
		Update:        []string{KeySeq, KeyDelta, KeyTurn, KeyStep, KeyDeliveryID, KeySource, KeyCheckpoint},
		Methods:       []string{MethodSubmit, MethodState, MethodCompact, MethodHistory, MethodStop, MethodWorkspace, MethodSteering, MethodVerifyPodDeleted, MethodRetireDirectory, MethodRetirements, MethodFinishRetire},
		Notifications: []string{MethodTurnEnded, MethodStopComplete},
	}
}

// ErrorData is the data of a gateway JSON-RPC refusal.
type ErrorData struct {
	Code      string `json:"code"`
	SessionID string `json:"sessionId,omitempty"`
	Detail    string `json:"detail,omitempty"`
}

// The codes of ErrorData.
const (
	// ErrSessionEnded reports that the ACP hub or agent run has shut down.
	ErrSessionEnded = "session_ended"

	// ErrSessionQuarantined means the session is set aside and cannot take a prompt now.
	ErrSessionQuarantined = "session_quarantined"
	ErrUnsupportedEvent   = "unsupported_event"
	// ErrSessionNotFound names a session id the harness does not hold.
	ErrSessionNotFound = "session_not_found"
	// ErrInvalidParams refuses a request whose params or _meta the gateway cannot take.
	ErrInvalidParams = "invalid_params"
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

// StopReasonCodes lists the turn codes StopReason's table holds, in sorted order.
func StopReasonCodes() []string {
	return slices.Sorted(maps.Keys(stopReasons))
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
}

// Usage is what a turn's model calls consumed.
type Usage struct {
	Input      int     `json:"input"`
	Output     int     `json:"output"`
	CacheWrite int     `json:"cacheWrite"`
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
}

// SubmitParams is MethodSubmit's request: an input committed without waiting for any turn. Wake
// defaults to true. A submit with no delivery id gets one, so only a client that names one can
// repeat it safely. Source is acp, envoy or dispatch, acp by default.
type SubmitParams struct {
	SessionID  string             `json:"sessionId"`
	Prompt     []acp.ContentBlock `json:"prompt"`
	DeliveryID string             `json:"deliveryId,omitempty"`
	Wake       *bool              `json:"wake,omitempty"`
	Source     string             `json:"source,omitempty"`
	Meta       acp.Meta           `json:"_meta,omitempty"`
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

type PendingStop struct {
	RequestSeq     int64  `json:"requestSeq"`
	DeliveryID     string `json:"deliveryId"`
	PendingSeconds int64  `json:"pendingSeconds"`
}

type EvidenceWait struct {
	ExecutorID  string `json:"executorId"`
	Incarnation string `json:"incarnation"`
	HostRef     string `json:"hostRef"`
	Evidence    string `json:"evidence"`
	Generation  int64  `json:"generation"`
	Lost        bool   `json:"lost"`
}

// OpenCall is a call the session still holds, with the executor that owes its evidence; a call
// the harness has not placed names no executor.
type OpenCall struct {
	CallID     string `json:"callId"`
	ExecutorID string `json:"executorId,omitempty"`
}

// WaitingFor is what a pending stop still waits for: the open calls by executor, the executors
// that owe process evidence, the children whose own stops are unfinished, the sessions of the
// stopping tree the harness set aside after repeated faults, and the calls that ran in a PID
// namespace of their own before the upgrade whose obligation their executor has not served.
type WaitingFor struct {
	OpenCalls        []OpenCall     `json:"openCalls"`
	AwaitingEvidence []EvidenceWait `json:"awaitingEvidence"`
	Children         []string       `json:"children"`
	Quarantined      []string       `json:"quarantined"`
	LegacyNamespaces []string       `json:"legacyNamespaces"`
}

// StateResult answers MethodState from the session's head row.
type StateResult struct {
	SessionID        string            `json:"sessionId"`
	Owner            string            `json:"owner"`
	Activity         string            `json:"activity"`
	Waiting          int               `json:"waiting"`
	Stopping         []PendingStop     `json:"stopping"`
	HeldBy           []string          `json:"heldBy"`
	WaitingFor       WaitingFor        `json:"waitingFor"`
	Agent            string            `json:"agent"`
	AgentDigest      string            `json:"agentDigest,omitempty"`
	Key              string            `json:"key,omitempty"`
	Workspace        *WorkspaceRef     `json:"workspace,omitempty"`
	Parent           string            `json:"parent,omitempty"`
	Root             string            `json:"root"`
	Depth            int               `json:"depth"`
	HeadSeq          int64             `json:"headSeq"`
	CheckpointSeq    int64             `json:"checkpointSeq"`
	OpenTurn         int               `json:"openTurn"`
	PendingInputs    []int64           `json:"pendingInputs"`
	OpenCalls        []string          `json:"openCalls"`
	LeaseOwner       string            `json:"leaseOwner,omitempty"`
	LeaseEpoch       int64             `json:"leaseEpoch"`
	LeaseExpires     *time.Time        `json:"leaseExpiresAt,omitempty"`
	CreatedAt        time.Time         `json:"createdAt"`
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
// bytes, which can be a provider's whole output.
type HistoryEvent struct {
	Seq     int64           `json:"seq"`
	Kind    string          `json:"kind"`
	At      time.Time       `json:"at"`
	Author  string          `json:"author"`
	Actor   string          `json:"actor,omitempty"`
	Via     string          `json:"via,omitempty"`
	Epoch   int64           `json:"epoch"`
	Body    json.RawMessage `json:"body"`
	RawSize int             `json:"rawSize,omitempty"`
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
	ReasonStopped         = "stopped"
	ReasonCommand         = "command"
)

// SteeringMeta is SteeringKey's value in a steering request's _meta.
type SteeringMeta struct {
	IdleBehavior string `json:"idleBehavior,omitempty"`
}

// SteeringResult answers MethodSteering: OutcomeInjected when the input joined the running turn,
// OutcomeStartedNewTurn when no turn ran, OutcomePromptRequired (Reason ReasonNoRunningTurn) when
// no turn ran and the client asked to send the prompt itself. With another Reason the client must not
// send the prompt yet, and asks again when a turn begins or ends: with ReasonStopped a person's stop
// holds the message, or it is a command and an earlier message waits for the next turn, and with ReasonCommand a turn runs and the message goes in only as a prompt: a
// command of the program, or one that a turn before did not take.
// OutcomeQueued with QuarantineReason keeps the input for a session set aside.
type SteeringResult struct {
	Outcome          string `json:"outcome"`
	Reason           string `json:"reason,omitempty"`
	QuarantineReason string `json:"quarantineReason,omitempty"`
}

// SteeringSupported is SteeringKey's value in initialize's own _meta.
type SteeringSupported struct {
	Supported bool `json:"supported"`
}

type StopParams struct {
	SessionID        string   `json:"sessionId"`
	Reason           string   `json:"reason,omitempty"`
	DeliveryID       string   `json:"deliveryId,omitempty"`
	ReleaseWorkspace bool     `json:"releaseWorkspace,omitempty"`
	Meta             acp.Meta `json:"_meta,omitempty"`
}

type StopResult struct {
	Seq         int64 `json:"seq"`
	Dup         bool  `json:"dup"`
	CompleteSeq int64 `json:"completeSeq"`
	Migrated    bool  `json:"migrated"`
}

type StopComplete struct {
	SessionID        string  `json:"sessionId"`
	Seq              int64   `json:"seq"`
	RequestSeq       int64   `json:"requestSeq"`
	DeliveryID       string  `json:"deliveryId"`
	SettledInputSeqs []int64 `json:"settledInputSeqs"`
}

type VerifyPodDeletedParams struct {
	ExecutorID  string `json:"executorId"`
	Incarnation string `json:"incarnation"`
}

type VerifyPodDeletedResult struct {
	Outcome  string `json:"outcome"`
	Evidence string `json:"evidence"`
	Reason   string `json:"reason"`
}

type RetireDirectoryParams struct {
	Directory string `json:"directory"`
}

type RetireDirectoryResult struct {
	RetirementID int64 `json:"retirementId"`
}

type FinishRetireParams struct {
	RetirementID int64 `json:"retirementId"`
	Removed      bool  `json:"removed"`
}

// RetirementsResult lists the directory retirements that stand on one executor, each with the
// person or service holding it, so a taker can finish its own after a restart.
type RetirementsResult struct {
	Retirements []Retirement `json:"retirements"`
}

type Retirement struct {
	RetirementID int64  `json:"retirementId"`
	Directory    string `json:"directory"`
	Taker        string `json:"taker"`
	StartedAt    string `json:"startedAt"`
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

// Committed answers MethodCompact and MethodWorkspace once the request is committed.
type Committed struct {
	Seq              int64  `json:"seq"`
	Dup              bool   `json:"dup"`
	QuarantineReason string `json:"quarantineReason,omitempty"`
}
