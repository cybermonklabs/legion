INFRA-8350 implementer work in progress, kept here because a pod release lost the scratch directory once.
Not for merge: drop this scratch/ directory before head N.
- Base: 9581188c (legion/INFRA-8350). 2e2aac8d adds the native clock unit, 13080e2d its --local_resources policy.
- Next commits: the three regression cases (tests.diff, sha256 5158c43b at 2026-12-20T06:18Z), then the not-slow/named-opt-in/row change (layout 3).
- Still to redo after #10889 lands: merge main once (check 9960559b's four resolutions and Select(globs, later.Writes)), then the git-judged glob destination check in tools/moves/internal/transform/split.go (checkSplitMap(ctx, r, m), Rejoin passes ctx and r), its two split_test.go cases (docs/[!e]*.md, docs/[[:lower:]]uide.md) and the README line in tools/moves/README.md's file_split destinations.
- scratch/native-clock-proof.yaml.tmpl is the one-job proof workflow; put the head in HEAD_SHA and commit it alone on legion/INFRA-8350.native-clock-<sha12>.
- Measurement runs: uncached 50600222786 (904.7 s), read-only 50602677192, 1b 50604657548 a1, warm --jobs=2 a2 (766.9 s), lever warm 50609469246 (369.8 s), cold no cache 50610834252 (909.2 s), cold scratch prefix 50615147866 (914.1 s).
- Conflict list: dispatch://INFRA-8350/artifact/open-prs-touching-ci-selection-md v2 (22 PRs for layout 3).
