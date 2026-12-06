# A root under an approved ancestor

Part of `skill://legion-architect`, section 1, beside `skill://legion-architect/references/design-gate.md`.
Read it before you write a root under an approved ancestor, register its gate on the ancestor's approval, or accept it.
The ancestor is the nearest reviewed one, as the view bullet of "The armed gate" in design-gate.md says.
A route request is an approval request of an ancestor version that adds, revises, restores or takes out a requirement a root sent up.
Sending a requirement up, a route request, and the `basis-ended`, `basis-changes-requested` and `resting-root` notices: `skill://legion-architect/references/route.md`.

## When the root asks its own approval

Beyond the cases `register_gate` refuses, ask for the root's own approval (steps 4 to 6 of "The armed gate") and register it with no basis where:

- the ancestor's text says the root's kind asks its own approval;
- the ancestor's approval request is open and names no root.

Where a root under an approved ancestor asks its own approval, its spec says in its own words why: a pointer to a list or to another passage does not count.
When a person asks for the root's own approval, request it first, then register that version with no basis: their request wins over a basis.

## Writing the view

- One line under `## Requirements` starts `Delivers:` and names each ancestor block it delivers as `dispatch://<ANCESTOR>/spec#b-<id>@v<N>`.
  Where it delivers only part of one, it says which part, for example the part in one repository.

- A check the deployment asks of every change, such as an after-merge production check, serves the requirement whose change it deploys.
  When work leaves the spec, its check leaves the Verification document.

- The Design decides how the root builds each requirement, also where it changes a Design line a person approved before: such a line is no requirement and does not go up.
  A requirement the root needs that the ancestor does not state goes into the ancestor's spec by `skill://legion-architect/references/route.md`, never into the root's.

- A root that runs with requirements of its own becomes a view at its next spec change, unless a case above holds: each requirement the ancestor states becomes checks that serve the ancestor's block, and each one it does not state goes up.

## Registering on the basis

These steps take the place of steps 4 to 6 of "The armed gate". File every child before them.

1. Run steps 1 to 3 of it, with both of step 3's reviews: no person approves the root's own version.
   Give the `plan-reviewer` the ancestor's approved version too, and send up each new service, credential, outside dependency or cost over a bound of that version that it finds the root's delivery brings in.

2. Register each gated step's own document at its latest version, with `basis` (the ancestor's document for the same step), `basisVersion`, and a `reason` that names the ancestor's requirements the checks serve and the reviews' result:

   ```ts
   legion({ op: "register_gate", issue: "<root>", step: "spec", artifactId: "<UUID>", version: <N>,
     basis: "dispatch://<ANCESTOR>/spec", basisVersion: <M>, reason: "<requirements served; reviews>" })
   ```

3. In the same turn, retract any open approval request of the root's own document for that step: `dispatch resolve-ask --ask <id> --kind retracted --reason '<registered on the basis>'`.

4. Where a step then reads `pending_on_basis`, end your turn.

After relaunch, do not register a step again in the same generation if it opened on a basis.

A condition the deployment's instructions put on an approval request, such as an owner's approval link, also holds for a basis registration.
After a new version of the root's own spec, run both reviews again and register again with the basis, or request a person's approval.

## Accepting a view

Dispatch's Coverage line for a view reads "the spec marks no requirements": that is no gap, since its requirements are the parts its `Delivers:` line names at the pinned version.
Read them so in your acceptance, and tell `goal-red-team` so too.
