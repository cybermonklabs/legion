#!/usr/bin/env bash
# The --live controls of the directory rules a listing on the runner judges, on a fixture job whose
# test spawn opens three directories of a fixture output base:
#   $OB/external                         rule (d), an ancestor in the output base, holding a package.json
#   $OB/external/+fixture+tree           rule (d), an external repository's directory, no resolver name
#   $OB/external/+fixture+tree/share/timezone   rule (b), a tree of declared runfiles
# Judged without --live (all unverified), with --live while $OB/external/package.json is undeclared,
# with it declared, and after an undeclared file is added to the tree. Builds everything in a fresh
# directory and removes it.
#
#   controls/live-fixture.sh
set -u
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
host=/legion/scratch/tmp/i8856/ttrace/t-trace-host
f=$(mktemp -d "$here/live.XXXXXX")
external=$f/ob/external
repo=$external/+fixture+tree
tree=$repo/share/timezone
sandbox=$f/ob/sandbox/linux-sandbox/1
manifest=$f/job/fixture/runfiles-MANIFEST

mkdir -p "$f/job/host-runtime" "$f/job/fixture" "$tree/Etc" "$f/install" "$f/ws"
printf '%s\n' "output_base=$f/ob" "install_base=$f/install" "identity_file=$f/identity" "GITHUB_WORKSPACE=$f/ws" > "$f/job/info.txt"
cp "$host/mountinfo.txt" "$host/name-service.txt" "$f/job/"
echo '{"files": {}, "executables": {}, "identity": "fixture", "equal": true}' > "$f/job/runner-files.json"
tar -czf "$f/job/dpkg-db.tar.gz" -T /dev/null
: > "$f/job/dpkg-query.tsv"
: > "$f/job/dpkg-conffiles.txt"
: > "$f/job/realpaths.tsv"

# UTC is a declared file, Etc a declared directory with GMT in it, and Zulu a link whose real
# path is UTC. $OB/external/package.json is a resolver name in an ancestor of the repository.
echo utc > "$tree/UTC"
echo gmt > "$tree/Etc/GMT"
ln -s UTC "$tree/Zulu"
echo '{}' > "$external/package.json"
printf '%s\n' "+fixture+tree/share/timezone/UTC $tree/UTC" "+fixture+tree/share/timezone/Etc $tree/Etc" > "$manifest"

cat > "$f/trace.txt" << EOF
100<jspawnhelper> 1.000001 execve("$f/install/linux-sandbox", ["$f/install/linux-sandbox", "-T", "60", "-w", "$sandbox/execroot/_main", "-M", "$sandbox/_hermetic_tmp", "-m", "/tmp", "--", "external/bazel_tools/tools/test/test-setup.sh", "fixture"], 0x1 /* 1 vars */) = 0
100<linux-sandbox> 1.000002 clone(child_stack=NULL, flags=SIGCHLD) = 101<linux-sandbox>
101<linux-sandbox> 1.000003 execve("$sandbox/execroot/_main/external/bazel_tools/tools/test/test-setup.sh", ["external/bazel_tools/tools/test/test-setup.sh", "fixture"], 0x1 /* 1 vars */) = 0
101<test-setup.sh> 1.000004 openat(AT_FDCWD</>, "$external", O_RDONLY|O_CLOEXEC|O_DIRECTORY) = 3<$external>
101<test-setup.sh> 1.000005 openat(AT_FDCWD</>, "$repo", O_RDONLY|O_CLOEXEC|O_DIRECTORY) = 3<$repo>
101<test-setup.sh> 1.000006 openat(AT_FDCWD</>, "$tree", O_RDONLY|O_CLOEXEC|O_DIRECTORY) = 3<$tree>
101<test-setup.sh> 1.000007 +++ exited with 0 +++
100<linux-sandbox> 1.000008 +++ exited with 0 +++
EOF

judge() {
  echo "== $1"
  shift
  python3 "$here/../ckey-trace.py" --trace "$f/trace.txt" --opens-tsv "$f/opens.tsv" "$@" "$f/job" fixture > "$f/report.txt"
  echo "   exit $?: $(grep '^result:' "$f/report.txt")"
  awk -F'\t' -v f="$f/" '$5 == "openat" { sub(f, "$F/", $10); sub(f, "$F/", $4); print "   " $10 ": " $3 " / " $4 }' "$f/opens.tsv"
}
judge "without --live"
judge "--live, \$OB/external/package.json undeclared" --live
echo "+fixture+tree/../package.json $external/package.json" >> "$manifest"
judge "--live, \$OB/external/package.json declared in the fixture MANIFEST" --live
echo undeclared > "$tree/extra"
judge "--live, an undeclared file added to the tree" --live
rm -r -- "$f"
