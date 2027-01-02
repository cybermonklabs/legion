# cmd.sh: the checks c-whole, c-readers and c-serves and the refusal of migrate, on real server processes.
# Runs in a loop pod at the root of a tree that holds packages/envoy/cmd/dispatch/tchecks_scratch_test.go. PARTS limits it.
# At another head: check that commit out detached in the worktree, keep these two files, and run
#   loop-run.sh <worktree> <pod> "$(cat cmd.sh)"   (about 15 minutes)
# A control that cannot be built any more (drop.go has changed) fails and names the text that it did not find.
set -u
for name in ${PARTS:-}; do
  case $name in whole|readers|serves|refusal) ;; *) echo "TCHECKS: PARTS names $name; the parts are whole, readers, serves and refusal"; exit 2 ;; esac
done
rm -f zz-loop.sh; export GIT_TERMINAL_PROMPT=0
P=${TCHECKS_RELEASE_ONE:-abbb4dc7d8bb6ac1cc62ce4c52d19fb46431d551}
if [ "$(cat /tmp/prev/COMMIT 2>/dev/null)" != "$P" ]; then
  rm -rf /tmp/prev; git fetch -q --depth=1 https://github.com/cybermonklabs/legion.git "$P" && git archive "$P" > /tmp/prev.tar
  /work/bin/rt-npm-cache packages/envoy/scripts/build-dispatch-build.sh --commit "$P" --archive /tmp/prev.tar --out /tmp/prev > /tmp/pb.txt 2>&1; echo "build of release 1: exit $?"
fi
echo "TCHECKS tree $(git rev-parse HEAD), made on $(git cat-file -p HEAD | sed -n 's/^parent //p' | tr '\n' ' '), the build before is $(cat /tmp/prev/COMMIT)"
cd packages/envoy || exit 1
all=0; codes=
part() {
  case " ${PARTS:-whole readers serves refusal} " in *" $1 "*) ;; *) return ;; esac
  local log=/tmp/tchecks-$1.log s=$SECONDS rc
  DISPATCH_PREVIOUS_BUILD=/tmp/prev go test -tags testhooks,twobuild,upkeepbuild ./cmd/dispatch -run "^$2\$" -v -count 1 -timeout 50m > "$log" 2>&1; rc=$?
  if grep -qE '^ *--- SKIP|no tests to run' "$log" || ! grep -qE "^--- PASS: $2 " "$log"; then [ $rc = 0 ] && rc=99; fi
  echo "######## PART $1 exit $rc in $((SECONDS-s)) s"
  grep -E '^ *(tchecks_scratch_test\.go:[0-9]+:|--- (PASS|FAIL|SKIP))|^(ok|FAIL|panic)|^#|^[a-z/_]+\.go:[0-9]+:[0-9]+:' "$log" | cut -c1-1800
  if [ $rc != 0 ]; then echo "---- other lines of $1"; grep -E '_test\.go:[0-9]+:|^panic|SQLSTATE' "$log" | grep -vE 'tchecks_scratch_test\.go|storetest:|base64=|"schema":1' | cut -c1-900 | head -40; fi
  codes="$codes $1=$rc"; [ $rc = 0 ] || all=1
}
part whole TestTChecksWhole
part readers TestTChecksReaders
part serves TestTChecksServes
part refusal TestTChecksRefusal
echo "TCHECKS exit codes:$codes"
exit $all
