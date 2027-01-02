import sys
p=sys.argv[1]; s=open(p).read()
def r(a,b):
    global s
    assert s.count(a)==1,(s.count(a),a[:70]); s=s.replace(a,b)
r('''while each line of the daemon's Go and SQL files that holds one of the words is the same as in the audited release. It prints how many lines it compared, or each line that differs.
''','''while each line of the daemon's Go and SQL files that holds one of the words is the same as in the audited release. It prints how many lines it compared, or each line that differs.
- **The description of Dispatch's API no longer lists the step in two answers,** the design gates of an issue and the advice about a superseded approval. No row can hold it. The two writes still take it and drop it.
''')
r('''- **The suites that this change reaches:** 235 of 239 test targets passed at this head. The four others are tests of `internal/daemon` that fail without this change too, as "Not proven" says. Each target of `internal/store`, `internal/record`, `internal/workflow`, `internal/platform/pg`, `internal/api`, `legion-store-check` and `migration-rollback-check` passed.
''','''- **A patch of another project setting keeps the gated steps:** `TestAPatchOfAnotherProjectSettingKeepsTheGatedSteps` reads them in the answer, in the event and in the project list. It fails when the write of `proven_sessions` or of `default_repository` also clears them (two controls).
- **The suites that this change reaches:** @SUITES@
''')
a=s.index('- **Four tests of `internal/daemon` that fail without'); b=s.index('Chain: based on')
s=s[:a]+'@KNOWN@\n\n'+s[b:]
r('at `3649c04d487fed345185a6fe4882faab882979d1`. This pull request stays a draft until #20252 is on `main`.','at `b4296b2d794783998767776180981f49d06bbb2b`, its final head. This pull request stays a draft until #20252 is on `main`.')
a=s.index('So the record now names 60.0.1. Releases have'); b=s.index('## What the check cannot see')
s=s[:a]+'''So the record now names 60.0.1. @RELEASES@

## The small findings of the review of #20252

They are from [that review](https://github.com/cybermonklabs/legion/pull/20252#pullrequestreview-6588843656). Done here:

- The reviewer's record reads the primary document of an issue only when it does not already hold the document that the text stands in.
- The name of the old step stands with the API's two writes that take it, and no longer in the Inbox's SQL.
- `DocumentRole` is a plain type, and the view of a gated step uses `legionDesignStep`.
- The comment and the title in the two tests say what is true now, and the lost case about a patch of another setting is back.
- The two answers no longer list the step.

Not done, and why:

- **A past project event that names the step.** A read of a past time would then miss the gate of the spec. Production has no such event among 338, as the review counted, and no build that can serve now writes one. A repair would add again a reader of the old form, which INFRA-10507 removes.
- **The hint and the advice in `20270101052003_artifacts_decisions_role_cleared.up.sql`.** That migration must not change once it is on `main`.

'''+s[b:]
r('''- **Rollout:** any order,''','''- **The answers `IssueDesignGate.step` and `SupersededApprovalGate.step` of Dispatch's API** name `criteria` and `spec` alone. Readers: the `dispatch` command (`advice.ts` and `dispatch-write-rows.ts` in `packages/envoy-client/src`), which takes any string, and the types of the web page. Search: `git grep -n "design_gates\\|SupersededApprovalGate\\|IssueDesignGate" -- packages plugins`. None needs a change.
- **`DocumentRoleSchema`** of `packages/contracts` is gone. Nothing used it: `git grep -n DocumentRoleSchema`.
- **Rollout:** any order,''')
s=s[:s.index('## Verification')]+'@VERIFICATION@\n'
open(p,'w').write(s)
