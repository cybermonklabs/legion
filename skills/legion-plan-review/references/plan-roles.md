# Roles in a plan

Read this before defining a role or changing a role that a task names.

## Availability and schema

Plan-defined roles remain refused until their registration and launch support is enabled.
A schema reader alone does not enable execution.
The staged manifest makes `plan_role` creatable from schema version 16.
Read the head's actual manifest before using that number after a schema change.
Keep the manifest-version requirement. Do not substitute a check of `creatable_since` for the writer raise.

Use the compatible release order for a schema raise:
1. Merge the reader.
2. Publish its signed release.
3. Update the deployment's pin.
4. Read production's schema. Require every element that the raise will make creatable.
5. Merge the writer raise only after that read succeeds.

Keep other staged elements uncreatable until their writers reach the default branch.
Do not claim this sequence ran from a local manifest or an approved document.

## Definition after enablement

Define one role with `plan_role`. Its block id is the role's name.
`type` specifies its work type. `model` names one model that the deployment lists.
The body is its prompt. A task's step names that role.

```markdown
:::plan_role{#prober type="testing" model="<listed-model>"}
Prove the task's changed surface with its named checks.
Read the task's testing skill before the first run.
Report the observed head and result.
:::
```

Write the goal first. Add only context that changes the agent's work.
Name each required skill, its load condition and any difference from Legion's procedure.
The role knows its prompt, task and skills. Do not repeat its task or add incident history.
Use short, unambiguous instructions.

An enabled plan role runs in phase `step` on Oh My Pi, with its prompt and model.
Its task includes the task block and preceding reports.
Its records retain role, type and answering model.
It reports pass or fail and the read commit. Read `skill://legion-pr-state/references/step-protocol.md` before reporting.
An implementation-type plan role uses the implement App. Other plan roles use the review App.
A deployment role instead uses its declared `github_app`.
No role can borrow another agent's credential.
The shared pod guidance supplies the `SEPARATE-POD` request form.

## Refusals

A role name matches `[a-z][a-z0-9-]*` and has at most 32 characters.
It cannot duplicate a built-in or deployment role, or occupy another role's numbered-agent name.
A nonempty type uses the same name grammar. An unlisted work type alone is not invalid.
The model must be listed by the deployment. A model refusal names the model and the allowed models.
One keyed agent cannot require two models or two harnesses.

Kubernetes checks the actual assigned physical slot names, including retained names.
A physical slot name must end in a letter or digit.
The shared grammar can accept a final hyphen, and tmux can accept that name. Kubernetes cannot.
Its volume names and annotation keys cannot end in a hyphen.
`legion config check` and daemon boot also refuse an invalid deployment slot before pod creation.
Keep the existing collision checks for the operator's volumes and each slot's volumes.
Slot prefixes include `launcher`, `private`, `state`, `gh` and `agent-secrets-key`.

Under tmux, `<name>-gh` can collide with another agent's GitHub directory.
Refuse a plan role or deployment-role combination that creates that collision.
Do not apply that runtime-specific cause under a runtime that has no such directory layout.
Do not delete a pod to bypass a slot refusal.

## Changes and review history

Changing a role's type, model or prompt changes every task that names it.
Stop an affected running task before registering that change. Waiting or stopped tasks can take it.
A later start uses the new prompt, model and App.
A new generation clears review history. A new task inherits none from another task.

After custom-review history support is enabled, a review-type step gets its agent's newest review on that task and role.
`Last reviewed commit: <sha>.` names that baseline.
Without its own history, `Commit another agent's review read: <sha>.` gives context only.
That new agent reads the whole change, not only the difference from another agent's head.
With neither history, neither sentence appears. Other work types receive neither sentence.
Changing back to review restores that agent's history.
Another agent's intervening review does not erase it. Entries order only within one role.
The built-in reviewer's own baseline remains distinct. Read its task's final review sentences.

## Prompt bound

A role prompt has no separate size limit.
An issue-pod launch sends the complete system prompt in one message, at most 1 MiB.
An oversized launch fails its claim immediately and holds the issue.
The owner uses `stop_task`, then registers a later version with a shorter role prompt.
A shorter prompt must preserve the task's required outcomes.
