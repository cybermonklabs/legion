set -u
J=$(git -C w-lossj rev-parse refs/keep/alone2-s4join)
rm -rf alone/s4/j alone/s4/a && mkdir -p alone/s4/j alone/s4/a
E=packages/envoy
while read -r f; do for d in j a; do mkdir -p "alone/s4/$d/$(dirname "$f")"; done; git -C w-lossj show "$J:$f" > "alone/s4/j/$f" && cp "alone/s4/j/$f" "alone/s4/a/$f"; done <<LIST
$E/ARCHITECTURE.md
$E/cmd/cipherd/connection_cut.go
$E/cmd/cipherd/connection_cut_test.go
$E/internal/cipher/ends/ends.go
$E/internal/cipher/ends/ends_test.go
$E/internal/cipher/ends/testdata/mutants/nats-loss-names-stop-the-look.patch
$E/internal/cipher/ends/testdata/mutants/nats-loss-names-take-the-whole-look.patch
$E/internal/cipher/ends/testdata/mutants/nats-loss-row-names-the-loss.patch
$E/internal/cipher/ends/testdata/mutants/nats-cut-answers-kept-in-memory.patch
$E/internal/cipher/ends/testdata/mutants/nats-cut-row-closes-at-the-logins-end.patch
$E/internal/cipher/enroll/enroll.go
$E/internal/cipher/enroll/service_end_test.go
$E/internal/cipher/oauthstore/store.go
$E/internal/cipher/oauthstore/session_bindings.go
docs/site/src/content/docs/broker/operate.md
CONTRIBUTING.md
.github/scripts/ci-required.py
.github/scripts/ci_selector_guards_test.py
LIST
for f in internal/cipher/enroll/enroll.go internal/cipher/enroll/service_end_test.go internal/cipher/ends/ends.go; do
  git -C w-lossj show 2742677020f3:$E/$f > alone/s4/anc; git merge-file alone/s4/a/$E/$f alone/s4/anc s11/$E/$f; echo "$f conflicts $?"; done
for p in ci-required.py:.github/scripts/ci-required.py ci_selector_guards_test.py:.github/scripts/ci_selector_guards_test.py CONTRIBUTING.md:CONTRIBUTING.md; do
  f=${p#*:}; git -C w-lossj show a81f3478b34d:$f > alone/s4/anc; git merge-file alone/s4/a/$f alone/s4/anc s12/new-${p%%:*}; echo "$f conflicts $?"; done
mkdir -p alone/s4/a/$E/.changes/unreleased && cp s11/$E/.changes/unreleased/INFRA-9351-small-repairs-4-Fixed-20270102-090000.yaml alone/s4/a/$E/.changes/unreleased/
git -C w-lossj grep -l "AwaitKept" $J -- $E/.changes $E/CHANGELOG.md
git -C w-lossj grep -l "connection_cut.go\|ends/ends.go\|enroll/enroll.go\|loginroutes.go\|handlers_nats_hold.go\|handlers_nats_ends.go\|oauthstore/store.go\|session_bindings.go" $J -- '*.patch'
date -u
