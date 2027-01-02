set -u
cd /legion/workspaces/cybermonklabs/legion/infra-10516.talks
bazel --output_user_root="$TMPDIR/bazel" --host_jvm_args=-Xmx1536m run --sandbox_default_allow_network --jobs=2 --local_resources=cpu=2 --local_resources=memory=2048 //:gazelle > /legion/scratch/tmp/talks/gazelle.log 2>&1; echo "gazelle exit $?"
bazel --output_user_root="$TMPDIR/bazel" --host_jvm_args=-Xmx1536m shutdown
grep -n 'ERROR\|rror:' /legion/scratch/tmp/talks/gazelle.log | head -5 | cut -c1-500; git status --short | head; git diff --stat
