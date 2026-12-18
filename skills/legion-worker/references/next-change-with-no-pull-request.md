# Independent results for a next change with no pull request

Read `skill://legion-worker/references/results.md#what-a-result-is` first: step 3 below records each result at a counting commit as that section defines one.

## A next change with no pull request

Use only after a retained merge, with no own pull request and only an external record corrected.

1. The implementer sends the exact changed record, version and evidence to the architect, then stops.
   Create no empty commit or pull request.
   Claim no completion, close no issue and move no phase.

2. The architect asks the issue tester through its role topic, without moving the phase.
   The tester must not have made the record change.
   Otherwise, appoint another independent checker and record its identity.

3. The checker runs the carried checks on exactly that record version.
   Record `dispatch result` at a counting commit under *What a result is*, above.
   Include the record version, surface, command, observed evidence and negative control.
   A comment alone never counts.

4. The checker inspects conflicting results at that counting commit.
   Send evidence of any earlier result disproved for the changed record to an authorized retractor:
   the recording session, the current Dispatch claimant of the recording issue, or a person.
   The recording issue is not necessarily the check's issue.
   A replacement checker has no implied authority.
   The authorized actor runs `dispatch result --retract <id> --reason '<old/new versions and why disproved>'`.
   Preserve every failure that still applies.
   If no authorized session can act, the architect asks a person for the retraction.

5. The checker returns evidence, without a `test` handoff or `handoff_complete` outside its assigned phase.
   The architect reads `dispatch results --issue <issue>` and confirms standing passes for the carried checks.
   Missing, unread, unknown, conflicting or failing results, or an invalidated sole pass, keep the change open.
   Defects and requests retain their withdrawal requirements.

6. Once every carried reason resolves, Legion ends every task and returns to `verifying`.
   No fresh reviewer or acceptance step follows.
   Remaining close conditions and any new production check apply.

7. Repository work needs a new pull request and normal task steps.
   A change's own pull request merged before `merging` also keeps those steps.
   Keep the initial code-free root's empty-commit/pull-request procedure.
   Old PR approval certifies no changed external evidence.
