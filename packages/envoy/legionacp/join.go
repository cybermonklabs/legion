package legionacp

import (
	"time"

	acp "github.com/coder/acp-go-sdk"
)

// SocketVariable names the environment variable with the path of that socket. The launcher sets it for
// the programs that it starts beside the agent.
const SocketVariable = "AGENT_ACP_SOCKET"

// StateVariable names the environment variable with a directory for the files of those programs, one
// for each agent. It is on the same volume as the agent's conversation, and the agent can read and
// change it.
const StateVariable = "AGENT_ACP_STATE_DIR"

// ResumedVariable names the environment variable that is "1" for a program that the launcher starts again
// beside the same agent after the program gave back what it holds. The launcher asks for that with SIGTERM,
// before Legion suspends the agent. The program ends with status 0 when it has given everything back, and
// with another one when it has not.
const ResumedVariable = "AGENT_ACP_RESUMED"

// Legion's launcher runs an agent program and lets more ACP clients join it on a local socket. The
// names below are of that connection. Those without Namespace and without "_" are of ACP's draft for
// joining a session (https://github.com/agentclientprotocol/agent-client-protocol/pull/533).
const (
	// MethodAttach joins the session, with AttachParams and an AttachResult. It comes once on a
	// connection, and the end of the connection leaves the session.
	MethodAttach = "session/attach"
	// MethodSessionHistory asks for a part of the lines, with SessionHistoryParams and a
	// SessionHistoryResult.
	MethodSessionHistory = "_session/history"
	// MethodShell runs a command in the agent's directory, with ShellParams and a ShellResult. It has a
	// KeyDeliveryID, and the same ID again runs nothing and gets the same answer.
	MethodShell = "_session/shell"
	// MethodRewind takes back a message and all that came after it, with RewindParams and a RewindResult.
	// The turn that runs is stopped first. Files stay as they are. claude-agent-acp and codex-acp have the
	// method too, for a client that they know, without KeyHeadSeq.
	MethodRewind = "_session/rewind"
)

// The _meta keys of the launcher's connection, beside KeyActingFor and KeyTurn. A turn is a string
// here.
const (
	// KeyAccess is AccessWrite for a client that may write. Each other client only watches.
	KeyAccess = Namespace + "/access"
	// KeyLine is on every session/update: its number. The numbers rise by one, and a number that never
	// comes is a line that is lost. KeyAt is when the line came, in Unix milliseconds. A line from
	// before the program opened its session, such as one of its saved conversation, has the time that
	// the launcher knows of it or that the program gives under this key, and else none.
	KeyLine = Namespace + "/line"
	KeyAt   = Namespace + "/at"
	// KeyLog names the numbering of the lines, and is new after each start of the program.
	// KeyLogStart is when it began, in Unix milliseconds. KeyFirst and KeyLast are its first and its
	// last line at the join.
	KeyLog      = Namespace + "/log"
	KeyLogStart = Namespace + "/logStart"
	KeyFirst    = Namespace + "/first"
	KeyLast     = Namespace + "/last"
	// KeyState has what still holds of the earlier lines, such as the commands, the options and the
	// use of the context. It is a list with one update for each kind, and one for each subagent, with
	// the fields that the lines of that kind set last. The number is that of the newest one. Of the
	// subagents that ended, the oldest are left out where there are many.
	KeyState = Namespace + "/state"
	// KeySources is how the conversation began, as Sources. It stays the same for the conversation's
	// whole life.
	KeySources = Namespace + "/sources"
	// KeyHeadSeq is on a MethodRewind: the number of the last line that the client had.
	KeyHeadSeq = Namespace + "/headSeq"
	// KeyFrom is on UpdateSessionRewound: the messages, the thoughts and the tool calls from the line with
	// this number up to that update are no longer in the conversation.
	KeyFrom = Namespace + "/from"
	// KeyDeliveryIDs is on UpdateSessionRewound: the KeyDeliveryID of each message that went, in their order.
	// A message without a known one is not in it, and without any the key is missing. One that waited for a later
	// turn goes with that turn, so it can be in it with a line before KeyFrom.
	KeyDeliveryIDs = Namespace + "/deliveryIds"
	// KeyRole and KeyHolderEpoch are on session/prompt and MethodSteering of a message to a role, beside
	// KeyDeliveryID: the role, and the holder epoch of the claim under which the client's session held the role when
	// it sent the message. A launcher that gets them asks the client with MethodRoleHeld before the message starts a
	// turn or goes into one, and refuses it with ReasonRoleMoved when the session does not hold the role under that
	// claim any more. A message without KeyRole is no message of a role.
	KeyRole        = Namespace + "/role"
	KeyHolderEpoch = Namespace + "/holderEpoch"
)

// The kinds of Sources. SourcesNone: a launcher of Legion opened the conversation new, with nothing
// carried over. SourcesSessions: it carries over the words of other sessions. SourcesIncomplete: the
// launcher does not know.
const (
	SourcesNone       = "none"
	SourcesSessions   = "sessions"
	SourcesIncomplete = "incomplete"
)

// Sources is KeySources' value. Sessions are all the sessions whose words the conversation has, the
// nearest first. It is empty for SourcesIncomplete, and nil for SourcesNone.
type Sources struct {
	Kind     string   `json:"kind"`
	Sessions []string `json:"sessions,omitzero"`
}

// ActorLegion is KeyActingFor on a message of Legion itself. Each other value begins with "person:" or
// "agent:".
const ActorLegion = "legion"

// AccessWrite is the value of KeyAccess for a client that may write.
const AccessWrite = "write"

// HistoryPendingOnly is the one history policy that the launcher has: no line from before the join
// comes by itself.
const HistoryPendingOnly = "pending_only"

// The kinds of a session/update that the launcher itself adds.
const (
	UpdateTurnStarted  = "_turn_started"
	UpdateTurnComplete = "turn_complete"
	UpdateSessionEnded = "_session_ended"
	UpdateProgramState = "_program_state"
	UpdateMessageState = "_message_state"
	UpdateShellStarted = "_shell_started"
	UpdateShellEnded   = "_shell_ended"

	UpdateSessionRewound = "session_rewound"
)

// UpdateCursor is the kind of a session/update of the program that names a place in the conversation. The
// launcher adds KeyDeliveryID to one with the capability "rewind": it lies before that message, and
// MethodRewind takes it.
const UpdateCursor = "cursor_update"

// The states of UpdateProgramState: the program does not answer the launcher's own question, and it
// answers again.
const (
	ProgramSilent  = "silent"
	ProgramAnswers = "answers"
)

// The states of a message in UpdateMessageState. MessageSaved: the conversation shows it, and it never
// goes in again. MessageWaiting: the turn ended before the model read it, and the program keeps it and gives
// it to the model with the next prompt, or the launcher does so after that prompt, when the program that had it is
// gone. So nobody sends it again. MessageDropped: a stop ended the turn before
// the model read it, and nothing has it.
// MessageRefused: it never goes in.
const (
	MessageSaved   = "saved"
	MessageWaiting = "waiting"
	MessageDropped = "dropped"
	MessageRefused = "refused"
)

// ReasonPlanMode is why a message or a setting is refused that would bring the program into plan mode:
// no tool of an agent of Legion leaves it.
const ReasonPlanMode = "plan_mode"

// ReasonTakenBack is why a message is refused that MethodRewind took out of the conversation, or that went
// with another one.
const ReasonTakenBack = "taken_back"

// Why RewindResult says that nothing was taken back. ReasonNewerMessage: a message of somebody else came
// after KeyHeadSeq. ReasonBackgroundWork: a job of the agent still runs, and the same request works when it
// has ended. A program can have more reasons.
const (
	ReasonNewerMessage   = "newer_message"
	ReasonBackgroundWork = "background_work"
)

// ReasonShellBusy is why MethodShell is refused while another command runs.
const ReasonShellBusy = "shell_busy"

// How a command of MethodShell ended. ShellExit: by itself. ShellLimit: the launcher ended it after 120
// seconds. ShellClosing: the agent was being ended. ShellUnknown: the launcher does not know, because it
// ended itself in between or could not start the command.
const (
	ShellExit    = "exit"
	ShellLimit   = "limit"
	ShellClosing = "closing"
	ShellUnknown = "unknown"
)

// ReasonProgramDied is why a message is refused that started turn after turn of its own, and the program
// ended in each of them.
const ReasonProgramDied = "program_died"

// ReasonRoleMoved is why a message of a role is refused when the client's session does not hold the role under the
// claim of its KeyHolderEpoch any more. The launcher saves nothing of the message and starts no turn for it. The
// client does not confirm it to Envoy, so Envoy gives it to the role's holder.
const ReasonRoleMoved = "role_moved"

// MethodRoleHeld is a request of the launcher to the client that sent a message with KeyRole, with RoleHeldParams
// and a RoleHeldResult. The launcher asks it before the message starts a turn or goes into one, and again each time
// it is about to do so.
const MethodRoleHeld = "_" + Namespace + "/role_held"

// RoleHeldParams asks whether the session still holds the role under the claim of this holder epoch.
type RoleHeldParams struct {
	SessionID   string `json:"sessionId"`
	Role        string `json:"role"`
	HolderEpoch uint64 `json:"holderEpoch,omitempty"`
}

// RoleHeldResult answers MethodRoleHeld. Held is false when another session holds the role, when none does, and
// when the session holds it under a later claim.
type RoleHeldResult struct {
	Held bool `json:"held"`
}

// The stop reasons of UpdateTurnComplete that ACP does not have: an error of the model, and the end
// of the program.
const (
	StopReasonFailed      acp.StopReason = "_failed"
	StopReasonInterrupted acp.StopReason = "_interrupted"
)

// The reasons of UpdateSessionEnded: Legion ended the agent, or its program ended by itself.
const (
	EndedStopped = "stopped"
	EndedProgram = "program_ended"
)

// CodeSessionNotFound is of ACP's draft for joining a session. The draft gives CodeNotAuthorized the number
// -32002, which is "resource not found" in ACP itself, so a client would read it as a session that is gone.
// ACP and the agents that Legion runs use -32003 and -32004 for other things. CodeAdmissionClosed is the one
// exception: it is -32003, so a client knows it by its reason.
const (
	CodeSessionNotFound = -32001
	CodeNotAuthorized   = -32005
)

// ReasonWatchOnly is the "reason" in the data of CodeNotAuthorized: the client joined without AccessWrite.
const ReasonWatchOnly = "watch_only"

// CodeAdmissionClosed is the launcher's own error code, with the data {"reason": ReasonAdmissionClosed}:
// Legion's daemon has closed turn admission before it suspends the agent's actor. The launcher answers it
// to session/prompt and to MethodSteering, saves nothing of the message, adds no line for it and starts no
// turn. The client keeps the message, does not confirm it to Envoy, and sends it again later with the same
// KeyDeliveryID: the daemon opens admission after the resume, or when it calls the suspend off.
const (
	CodeAdmissionClosed   = -32003
	ReasonAdmissionClosed = "admission_closed"
)

// AttachParams is MethodAttach's request. Without a SessionID it is the session that the agent has
// open.
type AttachParams struct {
	SessionID     string              `json:"sessionId,omitempty"`
	HistoryPolicy string              `json:"historyPolicy,omitempty"`
	ClientInfo    *acp.Implementation `json:"clientInfo,omitempty"`
	Meta          acp.Meta            `json:"_meta,omitempty"`
}

// AttachResult answers MethodAttach. Its _meta has KeyLog, KeyLogStart, KeyFirst, KeyLast, KeyState and
// KeySources, and KeyTurn while a turn runs. Each line after KeyLast comes live.
type AttachResult struct {
	SessionID     string   `json:"sessionId"`
	HistoryPolicy string   `json:"historyPolicy"`
	Meta          acp.Meta `json:"_meta"`
}

// SessionHistoryParams asks for the lines From to To, both included. SessionID is the session, or a
// subagent's, and only the lines of that one come.
type SessionHistoryParams struct {
	SessionID string `json:"sessionId"`
	From      int64  `json:"from"`
	To        int64  `json:"to"`
}

// SessionHistoryResult has the newest lines of the range that fit, each as its session/update had it.
// From is the first line that the launcher looked at. When it is after the one that the client asked
// for, the client asks again up to the line before it, also when no line came.
type SessionHistoryResult[Line any] struct {
	From    int64  `json:"from"`
	To      int64  `json:"to"`
	Updates []Line `json:"updates"`
}

// TurnStarted is the update UpdateTurnStarted. Message is empty for a turn without one.
type TurnStarted struct {
	SessionUpdate string `json:"sessionUpdate"`
	Turn          string `json:"turn"`
	Message       string `json:"messageId,omitempty"`
}

// TurnComplete is the update UpdateTurnComplete. Its _meta has KeyTurn.
type TurnComplete struct {
	SessionUpdate string         `json:"sessionUpdate"`
	StopReason    acp.StopReason `json:"stopReason"`
	Message       string         `json:"messageId,omitempty"`
	Meta          acp.Meta       `json:"_meta"`
}

// ProgramState is the update UpdateProgramState. Since is when the launcher asked the question that
// got no answer, or when the answer came.
type ProgramState struct {
	SessionUpdate string    `json:"sessionUpdate"`
	State         string    `json:"state"`
	Since         time.Time `json:"since"`
}

// MessageState is the update UpdateMessageState. Message is the KeyDeliveryID of the message. A refused
// one also has the reason, the message itself and, in _meta, its KeyActingFor.
type MessageState struct {
	SessionUpdate string             `json:"sessionUpdate"`
	Message       string             `json:"messageId"`
	State         string             `json:"state"`
	Reason        string             `json:"reason,omitempty"`
	Prompt        []acp.ContentBlock `json:"prompt,omitempty"`
	Meta          acp.Meta           `json:"_meta,omitempty"`
}

// RewindParams is MethodRewind's request. Cursor is that of an UpdateCursor.
type RewindParams struct {
	SessionID string   `json:"sessionId"`
	Cursor    string   `json:"cursorId"`
	Meta      acp.Meta `json:"_meta,omitempty"`
}

// RewindResult says whether the message was taken back, and if not, why. The conversation is then as it
// was, but the turn that ran can be stopped.
type RewindResult struct {
	Rewound bool   `json:"rewound"`
	Reason  string `json:"reason,omitempty"`
}

// SessionRewound is the update UpdateSessionRewound. Its _meta has KeyFrom, KeyDeliveryIDs and the
// KeyActingFor of who took the message back.
type SessionRewound struct {
	SessionUpdate string   `json:"sessionUpdate"`
	Cursor        string   `json:"cursorId"`
	Meta          acp.Meta `json:"_meta"`
}

// ShellParams is MethodShell's request. The actor of the command, the KeyActingFor of its _meta or else
// the one of the connection, is the person who gave it, and is never empty.
type ShellParams struct {
	SessionID string   `json:"sessionId"`
	Command   string   `json:"command"`
	Meta      acp.Meta `json:"_meta"`
}

// ShellResult is how the command ended, and at most 8,000 characters of what it wrote. ExitCode comes
// with ShellExit only. It is 128 and the number of the signal when a signal ended the command.
type ShellResult struct {
	Output   string `json:"output"`
	ExitCode *int   `json:"exitCode,omitempty"`
	Ended    string `json:"ended"`
}

// ShellStarted is the update UpdateShellStarted. Message is the KeyDeliveryID of the command, and _meta
// has its KeyActingFor.
type ShellStarted struct {
	SessionUpdate string   `json:"sessionUpdate"`
	Message       string   `json:"messageId"`
	Command       string   `json:"command"`
	Meta          acp.Meta `json:"_meta,omitempty"`
}

// ShellEnded is the update UpdateShellEnded. One with ShellUnknown also comes after a new start of the
// launcher, for a command that ran when the launcher ended.
type ShellEnded struct {
	SessionUpdate string `json:"sessionUpdate"`
	Message       string `json:"messageId"`
	Command       string `json:"command"`
	ShellResult
	Meta acp.Meta `json:"_meta,omitempty"`
}

// SessionEnded is the update UpdateSessionEnded, the last line of a log.
type SessionEnded struct {
	SessionUpdate string `json:"sessionUpdate"`
	Reason        string `json:"reason"`
}
