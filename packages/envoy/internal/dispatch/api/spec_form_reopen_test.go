package api

// withdrawnDecision is a decision block whose ask the close withdraws and the reopen writes open
// again, which leaves its document owed at the reopen.
const withdrawnDecision = "\n:::ask{#close-decision urgency=\"med\" multiple=\"false\"}\nShip it?\n\n- Yes: Now.\n- No: Later.\n:::\n"

// specFormTreeTemplate is the template of the tree each row of
// TestAReopenJudgesTheVersionsThatTheRequestNamesOnceItMoves clones (clonedSpecFormTree).
const specFormTreeTemplate = "api spec form tree under ACME-1 (clonedSpecFormTree)"
