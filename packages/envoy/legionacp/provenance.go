package legionacp

import acp "github.com/coder/acp-go-sdk"

// MethodProvenance asks what the session log holds about one tool call of a session. An MCP server
// that a session calls, such as Dispatch's, reads the calling session and the call's id from the
// call's _meta and asks this before it acts: a call the log holds no tool_started for, or one that
// started under a lease that is no longer the session's live lease, is not a current call of that
// session. The caller needs the Read right on the session, as for MethodState and MethodHistory;
// the answer comes from the log alone, so the caller reads no harness table.
const MethodProvenance = "_" + Namespace + "/provenance"

// ProvenanceParams is MethodProvenance's request: a session, and the id a tool_planned event of
// that session gives one of its calls.
type ProvenanceParams struct {
	SessionID  string   `json:"sessionId"`
	ToolCallID string   `json:"toolCallId"`
	Meta       acp.Meta `json:"_meta,omitempty"`
}

// ProvenanceResult answers MethodProvenance. RootSessionID is the session's root, the session
// itself for a root. Server names the MCP server the call went to, and is empty for a call that is
// not an MCP call. Started says the log holds the call's tool_started in this session; a call it
// does not hold answers false, not an error. LiveEpoch says the call started under the session's
// live lease: the lease epoch of its tool_started is the session's lease epoch, that lease has not
// run out by the harness database's clock, and the session is open and not set aside. A call
// whose driver lost or let go its lease answers false, and so does every call of an ended session.
type ProvenanceResult struct {
	SessionID     string `json:"sessionId"`
	RootSessionID string `json:"rootSessionId"`
	ToolCallID    string `json:"toolCallId"`
	Server        string `json:"server,omitempty"`
	Started       bool   `json:"started"`
	LiveEpoch     bool   `json:"liveEpoch"`
}
