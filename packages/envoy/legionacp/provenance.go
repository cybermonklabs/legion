package legionacp

import acp "github.com/coder/acp-go-sdk"

// MethodProvenance asks what the session log holds about one tool call of a session. An MCP server
// that a session calls, such as Dispatch's, reads the calling session and the call's id from the
// call's _meta and asks this before it acts: a call the log holds no tool_started for, one whose
// tool_result has committed, or one that started under a lease that is no longer the session's live
// lease, is not a current call of that session. The caller needs the Read right on the session, as
// for MethodState and MethodHistory; the answer comes from the log alone, so the caller reads no
// harness table.
const MethodProvenance = "_" + Namespace + "/provenance"

// ProvenanceParams is MethodProvenance's request: a session, and the id a tool_planned event of
// that session gives one of its calls.
type ProvenanceParams struct {
	SessionID  string   `json:"sessionId"`
	ToolCallID string   `json:"toolCallId"`
	Meta       acp.Meta `json:"_meta,omitempty"`
}

// ProvenanceResult answers MethodProvenance. RootSessionID is the session's root, the session
// itself for a root. Started says the log holds the call's tool_started in this session; a call it
// does not hold answers false, not an error, and names no tool. Open says the call started and its
// tool_result has not committed. ToolName is the tool that the call's committed tool_planned names,
// as the model called it. For an MCP tool that is the harness's model name, mcp__<server>__<tool>
// with each character outside [A-Za-z0-9_-] made _, which does not give the names back; Server and
// MCPTool do: the MCP server the call went to and the tool's own name on that server. Both are
// empty for a call that is not an MCP call, and for every call of a harness that calls no MCP
// server. LiveEpoch says the call started under the session's live lease: the lease epoch of its
// tool_started is the session's lease epoch, that lease has not run out by the harness database's
// clock, and the session is open and not set aside. A call whose driver lost or let go its lease
// answers false, and so does every call of an ended session.
//
// Each answer holds at the moment of the read; a lease can end before the caller acts. An MCP server
// that runs a call on this answer requires Started, Open and LiveEpoch, requires Server and MCPTool
// to name itself and the tool called, never decides on ToolName alone, and runs one call id at most
// once.
type ProvenanceResult struct {
	SessionID     string `json:"sessionId"`
	RootSessionID string `json:"rootSessionId"`
	ToolCallID    string `json:"toolCallId"`
	ToolName      string `json:"toolName,omitempty"`
	Server        string `json:"server,omitempty"`
	MCPTool       string `json:"mcpTool,omitempty"`
	Started       bool   `json:"started"`
	Open          bool   `json:"open"`
	LiveEpoch     bool   `json:"liveEpoch"`
}
