#!/usr/bin/env bash
set -euo pipefail
root=$PWD
out=${TASK66_OUTPUT:?Set TASK66_OUTPUT}
mkdir -p "$out"
cd "$root/packages/dispatch"
cat > "$out/words.patch" <<'WORDS'
--- a/packages/dispatch/web/src/features/issue-page/page-words.ts
+++ b/packages/dispatch/web/src/features/issue-page/page-words.ts
@@ -321,8 +321,8 @@
 export const STATE_LINES = joinWords("STATE_LINES", {
   advances_at_cap: `An issue advances at most ${MAX_ISSUE_ADVANCES} priorities.`,
   closed: "This issue is closed.",
-  header_pin_failed: "Could not save pin status.",
-  header_update_failed: "Could not update this issue.",
+  header_pin_failed: "Sidebar words 66: refused to mark the pin.",
+  header_update_failed: "Sidebar words 66: refused the title change.",
   no_pull_request_on_branches: NO_PULL_REQUEST_ON_BRANCHES_REASON,
   github_unreadable: "Details are unavailable for this repository.",
   subscription_wider:
WORDS
cat > "$out/pin.patch" <<'CONTROL'
--- a/packages/dispatch/web/src/features/issue/IssueHeader.tsx
+++ b/packages/dispatch/web/src/features/issue/IssueHeader.tsx
@@ -834,7 +834,7 @@
       {updateState.isError ? (
         <QueryError
           message={
-            stoppedNote(updateState, "the pin status", "saved") ?? STATE_LINES.header_pin_failed
+            stoppedNote(updateState, "the pin status", "saved") ?? "Could not save pin status."
           }
           onRetry={() => pinGuard.retryLast(updateState)}
           retrying={updateState.isPending}
--- a/packages/dispatch/web/src/features/issue-page/IssueHeader.tsx
+++ b/packages/dispatch/web/src/features/issue-page/IssueHeader.tsx
@@ -197,7 +197,7 @@
         <RefusalLine
           failed={writes.pin.isError}
           message={
-            stoppedNote(writes.pin, "the pin status", "saved") ?? STATE_LINES.header_pin_failed
+            stoppedNote(writes.pin, "the pin status", "saved") ?? "Could not save pin status."
           }
           onRetry={() => writes.pinGuard.retryLast(writes.pin)}
           pending={writes.pin.isPending}
CONTROL
cat > "$out/update.patch" <<'CONTROL'
--- a/packages/dispatch/web/src/features/issue/IssueHeader.tsx
+++ b/packages/dispatch/web/src/features/issue/IssueHeader.tsx
@@ -886,7 +886,7 @@
                 ? stoppedWriteNote("this change to the issue", "saved", {
                     anew: "Retry sends what the field holds now as a new write.",
                   })
-                : STATE_LINES.header_update_failed
+                : "Could not update this issue."
             }
             onRetry={drafts.retry}
             retrying={updateIssue.isPending}
--- a/packages/dispatch/web/src/features/issue-page/IssueHeader.tsx
+++ b/packages/dispatch/web/src/features/issue-page/IssueHeader.tsx
@@ -214,7 +214,7 @@
               ? stoppedWriteNote("this change to the issue", "saved", {
                   anew: "Retry sends what the field holds now as a new write.",
                 })
-              : STATE_LINES.header_update_failed
+              : "Could not update this issue."
           }
           onRetry={drafts.retry}
           pending={updateIssue.isPending}
CONTROL
mutant=
restore() {
  if [[ -n $mutant ]]; then git -C "$root" apply --reverse "$out/$mutant.patch"; fi
  git -C "$root" apply --reverse "$out/words.patch"
}
git -C "$root" apply "$out/words.patch"
trap restore EXIT
for check in pin update candidate; do
  if [[ $check != candidate ]]; then
    git -C "$root" apply "$out/$check.patch"
    mutant=$check
  fi
  bun run build:web:test
  sha256sum web/dist/index.html > "$out/$check-web-digest"
  result=0
  env -u DATABASE_URL SIDEBAR_PIN_WORDS='Sidebar words 66: refused to mark the pin.' SIDEBAR_UPDATE_WORDS='Sidebar words 66: refused the title change.' \
    PLAYWRIGHT_JSON_OUTPUT_FILE="$out/$check.json" bun x --no-install playwright test \
    --config=e2e/playwright.config.ts --project=chromium --workers=1 --retries=0 --reporter=line,json \
    --output="$out/$check" e2e/issue-header-sidebar.e2e.ts -g 'header failure' || result=$?
  python3 - "$out/$check.json" "$check" "$result" <<'CHECK'
import json,re,sys
path,mode,rc=sys.argv[1:]
words={'pin': ('Could not save pin status.', 'Sidebar words 66: refused to mark the pin.'), 'update': ('Could not update this issue.', 'Sidebar words 66: refused the title change.')}
def rows(s):
    for f in s.get('suites',[]):yield from rows(f)
    for spec in s.get('specs',[]):
        for case in spec['tests']:yield spec['title'],case['results']
obj=json.load(open(path))
assert not obj.get('errors') and int(rc)==int(mode!='candidate'),(mode,rc,obj.get('errors'))
seen=set()
for name,results in rows(obj):
    reader,subject=name.split(': ',1)
    kind='pin' if 'to pin' in subject else 'update'
    assert (reader,kind) not in seen and len(results)==1
    seen.add((reader,kind)); row=results[0]
    if mode==kind:
        assert row['status']=='failed',row
        message=re.sub(r'\x1b\[[0-9;]*m','',row['error']['message'])
        old,sentinel=words[kind]
        assert f'Expected: {json.dumps(sentinel)}' in message and f'Received: {json.dumps(old)}' in message,message
    else: assert row['status']=='passed',row
    print('WORD_LIST',mode,reader,kind,row['status'])
assert seen=={(reader,kind) for reader in ['tabs','outline'] for kind in words},seen
CHECK
  if [[ -n $mutant ]]; then git -C "$root" apply --reverse "$out/$mutant.patch"; mutant=; fi
done
