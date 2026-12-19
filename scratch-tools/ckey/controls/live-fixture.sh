#!/usr/bin/env bash
# The --live control of "a listing of declared files": a fixture job whose test spawn opens one
# directory of an external repository, judged three times: without --live (unverified), with
# --live while every file under it is a declared runfile (passes), and with --live after one
# undeclared file is added (fails). Builds everything in a fresh directory and removes it.
#
#   controls/live-fixture.sh
set -u
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
host=/legion/scratch/tmp/i8856/ttrace/t-trace-host
f=$(mktemp -d "$here/live.XXXXXX")
tree=$f/ob/external/+fixture+tree/share/timezone
sandbox=$f/ob/sandbox/linux-sandbox/1

mkdir -p "$f/job/host-runtime" "$f/job/fixture" "$tree/Etc" "$f/install" "$f/ws"
printf '%s\n' "output_base=$f/ob" "install_base=$f/install" "identity_file=$f/identity" "GITHUB_WORKSPACE=$f/ws" > "$f/job/info.txt"
cp "$host/mountinfo.txt" "$host/name-service.txt" "$f/job/"
echo '{"files": {}, "executables": {}, "identity": "fixture", "equal": true}' > "$f/job/runner-files.json"
tar -czf "$f/job/dpkg-db.tar.gz" -T /dev/null
: > "$f/job/dpkg-query.tsv"
: > "$f/job/dpkg-conffiles.txt"
: > "$f/job/realpaths.tsv"

# UTC is a declared file, Etc a declared directory with GMT in it, and Zulu a link whose real
# path is UTC.
echo utc > "$tree/UTC"
echo gmt > "$tree/Etc/GMT"
ln -s UTC "$tree/Zulu"
printf '%s\n' "+fixture+tree/share/timezone/UTC $tree/UTC" "+fixture+tree/share/timezone/Etc $tree/Etc" \
  > "$f/job/fixture/runfiles-MANIFEST"

cat > "$f/trace.txt" << EOF
100<jspawnhelper> 1.000001 execve("$f/install/linux-sandbox", ["$f/install/linux-sandbox", "-T", "60", "-w", "$sandbox/execroot/_main", "-M", "$sandbox/_hermetic_tmp", "-m", "/tmp", "--", "external/bazel_tools/tools/test/test-setup.sh", "fixture"], 0x1 /* 1 vars */) = 0
100<linux-sandbox> 1.000002 clone(child_stack=NULL, flags=SIGCHLD) = 101<linux-sandbox>
101<linux-sandbox> 1.000003 execve("$sandbox/execroot/_main/external/bazel_tools/tools/test/test-setup.sh", ["external/bazel_tools/tools/test/test-setup.sh", "fixture"], 0x1 /* 1 vars */) = 0
101<test-setup.sh> 1.000004 openat(AT_FDCWD</>, "$tree", O_RDONLY|O_CLOEXEC|O_DIRECTORY) = 3<$tree>
101<test-setup.sh> 1.000005 +++ exited with 0 +++
100<linux-sandbox> 1.000006 +++ exited with 0 +++
EOF

judge() {
  python3 "$here/../ckey-trace.py" --trace "$f/trace.txt" --opens-tsv "$f/opens.tsv" "$@" "$f/job" fixture > "$f/report.txt"
  local status=$?
  echo "== $* exit $status: $(grep '^result:' "$f/report.txt")"
  awk -F'\t' -v dir="$tree" '$10 == dir { print "   line " $2 ": " $3 " / " $4 }' "$f/opens.tsv"
}
judge
judge --live
echo undeclared > "$tree/extra"
judge --live
rm -r -- "$f"
