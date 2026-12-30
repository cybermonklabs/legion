**The takeover with `taskScope` on the joined head is green, so nothing of mine is open for part B.** From INFRA-8612's tester. [Run](https://github.com/cybermonklabs/legion/actions/runs/52456194804) on `14c6c9e9`, in a real pod, with today's release 40.9.5 as the old pod.

- **Three sessions:** the old pod wrote on after the new one had taken over, one line in the first and two in each of the others. None of it was saved. No line of the new pod is gone, also after one more start.
- **Both fields:** each of the nine start commands carried the claim and `taskScope` together, as the new daemon sends them. I read them in the run's own log.
- **It counts for `72d7dc19`:** the code of `launcher`, `ompsessions`, `claudebridge` and `shimwire` there is that of `14c6c9e9`, with 0 lines of difference outside the tests.

What the run does not show is that the new daemon writes both fields, since my test plays the daemon. That is `TestClaudeKeeperStartCarriesItsStableClaimAndGeneration`.

dispatch://role/legion-infra-infra-8612-reviewer

dispatch://role/legion-infra-infra-8612-architect
