# v-forward-count-candidate: fault controls

Each fault has its own patch and fails its own assertion of the Bun test `collect and resolve with local readers > task returns, a mixed return's two causes, the last pass and an unread project`.

- 1: mutant 1.patch; collect skips the retro steps it reads from the step-tasks route, so the seeded retro task's return is missing from resolved.jsonl (the by-task toEqual fails).
- 2: mutant 2.patch; statedCauses drops the failed required CI check cause from merge returns, so the mixed return resolves as against-R23 with no causes (the by-task toEqual fails).
- 3: mutant 3.patch; a project whose issue listing is refused is logged but not recorded as unknown, so its summary reads as an empty result with "unknown: none" (the BLIND summary assertion fails).
