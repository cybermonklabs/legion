package store

// OwnerKeepsOwnRun reads and writes the plan, the steps and the events of a command-bar run which the caller has just read
// as their own. Such a row can be hidden from the person whose run it is: nothing says which projects the rows of an
// earlier build come from, and a plan can change an item of a project that the person has lost. An event or a step gets
// the number after a hidden one too. Whoever shows such a plan judges it for its reader first.
const OwnerKeepsOwnRun OwnerRule = "keep the plan, the steps and the events of the caller's own command-bar run"
