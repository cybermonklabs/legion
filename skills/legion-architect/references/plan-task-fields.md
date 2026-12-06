# A task's guides, keys and agents

Read this when `skill://legion-architect/references/plan.md` sends you here; that file gives the task block these rules are for.

- List the repository guides the task's change matches by name in `skills` and the agent files of the directories it touches by path in `docs`, as `skill://legion-worker/references/repository-guides.md` says.
  Read the release's block schema with `curl -fsS "$DISPATCH_URL/api/v1/schema/blocks" | jq '.types[] | select(.name == "plan_task") | .attributes'`.
  Use attributes where the schema declares them for `plan_task`, or a `Skills:` line and a `Docs:` line in the task text where it does not.
  The implementer, tester and reviewer read what those fields name.

- A step may carry a key after its role, as in `steps="planner:a implementer:a tester reviewer"`: the steps of one key run as one agent, in one claim and one session, each in the role of its own step, with that role's prompt and GitHub App.
  A step with no key gets an agent of its own.
  A tester or reviewer step that reads the work of a task gets a key that no implementation step of its task holds: an agent attests no work it wrote.
  A key holds lowercase letters, digits and hyphens, starting with a letter, at most 32 bytes.
  Any key but `owner` may stand on any role but `acceptance`, and `owner` on `acceptance` alone.
  A key keeps the name it held in an earlier version, and any other agent takes the name of its first step's role, or that name with a number, as `implementer-2` (`skill://legion-architect/references/plan-changes.md` says when, and what that refuses).

- This release stores each step's key and the name of its agent, and runs each step on the claim of the agent the plan names for it, in a plan of one task as in a plan of several.
  When a keyed agent loses its session, its step starts a fresh session on the same claim, and the owner is told that each later step of that agent runs in the fresh session.
  Write your choice of a fresh or an earlier agent in the task's text as well, because retro rates the plan's steps and the agent that worked each against it.
