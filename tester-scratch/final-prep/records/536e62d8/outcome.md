# Qualification at fixture repair536e62d8981a05621c8c19cc490bc4d9f44821fb

Own32named command c-order cases plus2edited command regressions passed; no skips, missing roots, data race or timeout. j01 control failed its named ordering assertion as required, rc1; native run20261229T074856Z-536e62d8981a-dfec. Positive native run20261229T074856Z-536e62d8981a-4006.

All3previously failed Envoy vet targets passed uncached: go_vet_linux, go_vet_darwin, code_rules_vet. Native run20261229T074742Z-536e62d8981a-2418. Other8module/tag-set vet passes stay at1d6e245b.

Command remainder targets:51of53pass. Four groups of6ordinary shards:22pass; shard15fails TestTheProductionSettingsNameEveryGitHubLoopSetting because testdata/production-github-loops.env lacks DISPATCH_MERGE_WINDOW_CONTENTS_BROKER_PROFILE; shard9fails TestEveryGitHubCallerCountsUnderItsOwnKind/github_intake after60s waiting for ack+nonempty counter. Both failures observed; neither is silently passed. Exact logs cmd-3.log2257 and cmd-4.log1011. Fixture/test and delivery sources match currentmain0d96bd3e012; cause classification remains separate from observation.25changed small targets and4special targets pass. Every target result read from own full log, not wrapper shell's aggregate exit0.

No two-build roll ran successfully yet. Recipient join modifies runtime paths and needs its own affected runs. No final head pass or handoff claimed.
