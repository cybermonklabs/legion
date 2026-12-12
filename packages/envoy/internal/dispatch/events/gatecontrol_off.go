//go:build !gatecontrol

package events

// GateControl is whether this binary is the write-cost gate's control server, which is built with
// the gatecontrol tag: each event append sends the statement with no issue_list member and no
// upsert of issue_last_event, and reads no issue_resolved (controlAppendSQL), and the boot runs
// no fill of issue_last_event or of issue_resolved's ancestors and copies (cmd/dispatch), so the
// server serves a database that has none of them. It is a constant, false in every build without
// the tag, so the compiler drops each branch it guards and a production binary holds none of them.
const GateControl = false
