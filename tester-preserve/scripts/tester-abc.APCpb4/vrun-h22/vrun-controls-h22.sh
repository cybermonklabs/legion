#!/usr/bin/env bash
set -u
B=49c6a355c8d3758573cd917e23fd7599fdb0198b
H=4d76fddc5d589b3f763b508db52242142f0d3952
REPO=/legion/scratch/tmp/tester-newsctl.t7Frlo/repo
S=$(mktemp -d /legion/scratch/tmp/vruncontrols-h22.XXXXXX) || exit 1
trap 'rm -rf -- "$S"' EXIT
echo "scratch $S head $H base $B"
git -C "$REPO" archive "$H" packages/daemon | tar -x -C "$S" || { echo "archive failed"; exit 1; }
cd "$S" || exit 1
git init -q . && git add -A && git -c user.name=t -c user.email=t@example.invalid commit -q -m head || exit 1
BASE_TREE=$(git rev-parse HEAD^{tree})
echo "scratch tree $BASE_TREE"

s6()  { git grep --no-index -n -E '(StepRef|TaskID)[[:space:]]*[{(]' -- packages/daemon ':!*_test.go'; }
r6()  { awk '/^type (StepRef|TaskID) struct \{/{f=1;print FILENAME": "$0;next} f&&/^\}/{f=0} f&&$1 ~ /^[A-Z]/{print "EXPORTED FIELD "FILENAME": "$0}' packages/daemon/internal/record/*.go; }
s7a() { git grep --no-index -n -E '\.NextChangeFollows([[:space:]]*,[^=]*)?[[:space:]]*\+?=([^=]|$)' -- 'packages/daemon/*.go' ':!*_test.go'; }
s7b() { git grep --no-index -n -E 'merge_(number|head|sha|base|repo)|merged_at' -- packages/daemon/internal/record/ ':!*_test.go' ':!*/migrations/*' | grep -E 'update issues'; }
s7c() { git grep --no-index -n -E '\.ChildrenWait[[:space:]]*=' -- 'packages/daemon/*.go' ':!*_test.go'; }
o1()  { git grep --no-index -n -E 'part_of|owner_role|parent_ref' -- 'packages/daemon/*.go' ':!*_test.go' ':!*/migrations/*'; }
o2()  { git grep --no-index -n -E 'func (\([^)]*\) )?SetHeldStart\(|HeldStart ' -- packages/daemon/internal/plan/ packages/daemon/internal/record/ ':!*_test.go'; }
o3()  { for f in $(git -C "$REPO" diff --name-only --diff-filter=A "$B" "$H" -- 'packages/daemon/internal/store/migrations/*.up.sql') $(git ls-files --others -- 'packages/daemon/internal/store/migrations/*.up.sql'); do
          grep -n -i -E 'add column[^,;]*(held_start|parent|part_of|owner_role|tree)|create table[^(]*(tree|held)' "$f" | sed "s|^|$f:|"; done; }

run() { local name=$1; shift; echo "--- $name"; "$@"; echo "exit $?"; }
restore() { git checkout -q -- . && git clean -q -fd packages && [ "$(git status --porcelain)" = "" ] && [ "$(git write-tree)" = "$BASE_TREE" ] && echo "RESTORED $1" || { echo "NOT RESTORED $1"; exit 1; }; }

echo "=== head unchanged"
run r6 r6; run s7a s7a; run s7b s7b; run s7c s7c; run o1 o1; run o2 o2; run o3 o3

echo "=== control 6a: exported func NewStepRef(issue string, place int) record.StepRef"
printf 'package record\n\nfunc NewStepRef(issue string, place int) StepRef {\n\treturn StepRef{task: TaskID{issue: issue}, place: place}\n}\n' > packages/daemon/internal/record/zz_control.go
run s6_6a bash -c 'git grep --no-index -n -E "(StepRef|TaskID)[[:space:]]*[{(]" -- packages/daemon ":!*_test.go" | grep zz_control.go'
restore 6a

echo "=== control 6b: exported field on record.StepRef"
sed -i 's/^\tstarts int64$/\tstarts int64\n\tExported string/' packages/daemon/internal/record/step_starts.go
run r6 r6; restore 6b

echo "=== control 6c: exported NewTaskID from raw issue, generation and task"
printf 'package record\n\nfunc NewTaskID(issue string, generation uint64, task string) TaskID {\n\treturn TaskID{issue: issue, generation: generation, id: task}\n}\n' > packages/daemon/internal/record/zz_control.go
run s6_6c bash -c 'git grep --no-index -n -E "(StepRef|TaskID)[[:space:]]*[{(]" -- packages/daemon ":!*_test.go" | grep zz_control.go'
restore 6c

echo "=== control 7a: second assignment of NextChangeFollows outside followKeptMerge"
printf 'package workflow\n\nimport "github.com/sjawhar/legion/daemon/internal/record"\n\nfunc zzControl(issue *record.Issue) {\n\tissue.NextChangeFollows = 7\n}\n' > packages/daemon/internal/workflow/zz_control.go
run s7a s7a; restore 7a

echo "=== control 7b: update of issues.merge_sha outside the three writers"
printf 'package record\n\nconst zzControlSQL = `update issues set merge_sha = $2 where key = $1`\n' > packages/daemon/internal/record/zz_control.go
run s7b s7b; restore 7b

echo "=== control 7c: second assignment of ChildrenWait"
printf 'package workflow\n\nimport "github.com/sjawhar/legion/daemon/internal/record"\n\nfunc zzControl(issue *record.Issue) {\n\tissue.ChildrenWait = nil\n}\n' > packages/daemon/internal/workflow/zz_control.go
run s7c s7c; restore 7c

echo "=== control b1: write of plan_tasks.parent_ref in record"
printf 'package record\n\nconst zzControlSQL = `update plan_tasks set parent_ref = $3 where issue = $1 and task = $2`\n' > packages/daemon/internal/record/zz_control.go
run o1 o1; restore b1

echo "=== control b2: HeldStart field and SetHeldStart on record.PlanTask"
printf 'package record\n\ntype zzHeld struct{ HeldStart string }\n\nfunc (t *PlanTask) SetHeldStart(s string) {}\n' > packages/daemon/internal/record/zz_control.go
run o2 o2; restore b2

echo "=== control b3: held_start column in a new migration"
printf 'alter table plan_tasks add column held_start text not null default '"''"';\n' > packages/daemon/internal/store/migrations/29991231000000_zz_control.up.sql
run o3 o3; restore b3

echo "ALL-9-CONTROLS-DONE"
