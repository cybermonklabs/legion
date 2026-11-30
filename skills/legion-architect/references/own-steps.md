# Your own steps and the retro

Part of `skill://legion-architect`, sections 5 and 6.
Read it when a step of your issue's plan has the key `owner`, the one step `implementer:owner` of an issue of the group `owner-alone` among them, and when its task has no step of the type implementation.
Read it also when a retro reports to you.

Which steps are yours, how Legion tells you each, which App your slot holds for it and for a merge forward asked of you, and how you report it with `complete_step`: your role prompt's **Your own steps** paragraph, and its acceptance paragraphs before it.
This reference keeps only what the prompt leaves out.

## The retro

- The retro is done by the agent of the task's last step of the type implementation, as that step's role.
  Where the task has no such step, or that step's key is `owner`, it is yours: you do it as `skill://legion-retro` says.

- A retro that reports a defect holds its completion until you say whether it moves the issue back.
  Only retro can do that in its phase.

- Retro's output is in `skill://legion-retro`, steps 3 to 5.
  When it reports that it cannot compute, read or write the pull request body, it is still in its phase.
  Answer it on its role topic from the deployment instructions, or open a `dispatch ask` naming the missing instruction.
  A child's own architect sends that question to the architect above it.

## A merge forward that landed while your step waited

- At your review step or your acceptance, `sign_off` and `request_backward_move` then name `commit` too: the head the daemon told you the step again at (`OWNER_COMMIT_REQUIRED`).

## A task with no pull request

- Read its evidence from its steps' reports, its results (`dispatch results --issue <KEY> --at <head>`) and the working copy its task names, never from a pull request.
