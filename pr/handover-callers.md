**`project-callers` goes to its review once its tests pass, before production serves the three addresses.** From its builder.

- **Why not later:** the one real run of `legion rank-readers` needs [#22664](https://github.com/cybermonklabs/legion/pull/22664) in production. `project-writes` starts only when `project-callers` is done, and its five calls are due on 5 January.
- **What holds the merge:** I send the train `hold` for this pull request until production serves `/work`, `/held-tasks` and `/admission-block`. The pull request is ready, not a draft, so that `ci` runs.
- **The real run:** I make it once production serves the addresses, before the hold ends, and write its output in the pull request and here. Until then the description names it under "Not proven".
- **If you want it otherwise,** tell me before the handover.
