package pmdoc

// workspaceTask is a plan task that asks for a working copy of its own.
const workspaceTask = ":::plan_task{#build steps=\"implementer\" workspace=\"worktree\"}\nBuild the parser.\n:::\n"
