. .github/scripts/ci-tools.sh; tools=$(mktemp -d); ci_tools_fetch bazel "$tools/bazel" || exit "$?"; chmod +x "$tools/bazel"
"$tools/bazel" --output_user_root="$TMPDIR/bazel" --host_jvm_args=-Xmx3g run --noshow_progress --jobs=6 --spawn_strategy=local //:gazelle; echo "LINK_GAZELLE_EXIT $?"; echo LINK_DIFF_BEGIN; git diff -- '*BUILD.bazel'; echo LINK_DIFF_END
