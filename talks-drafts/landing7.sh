# landing7.sh [commit:path ...]: landing 6 with near's repairs of tests, and each green test file named
set -e
cd /legion/scratch/tmp/join; S=/legion/scratch/tmp/talks; B=$(cat $S/landing6.txt); N=df8dda144c76ad87c2182760be30ed6b7f7b160f
export GIT_INDEX_FILE=$S/l7.index; rm -f $GIT_INDEX_FILE; git read-tree $B
D=packages/envoy/internal/dispatch
take() { [ "$(git rev-parse "$(git merge-base $B $1):$2")" = "$(git rev-parse "$B:$2")" ] || { echo "the landing head changed $2 too" >&2; exit 1; }; printf '100644 %s\t%s\n' "$(git rev-parse "$1:$2")" "$2"; }
{ for f in $D/inbox/integration/read_test.go $D/inbox/integration/BUILD.bazel $D/store/row_security_materialize_test.go $D/store/row_security_leaving_migrations.go; do take $N $f; done
for a in "$@"; do take "${a%%:*}" "${a#*:}"; done
printf '100644 %s\t%s\n' "$(git hash-object -w "$S/m/past_conversations_test.go")" $D/store/key_fill_past_conversations_test.go
printf '100644 %s\t%s\n' "$(git hash-object -w "$S/m/envoy-architecture.md")" packages/envoy/ARCHITECTURE.md
printf '100644 %s\t%s\n' "$(git hash-object -w "$S/m/generated_functions_test.go")" $D/store/row_security_generated_functions_test.go
printf '100644 %s\t%s\n' "$(git hash-object -w "$S/m/conversations_in_threads_test.go")" $D/store/conversations_in_threads_test.go
printf '100644 %s\t%s\n' "$(git hash-object -w "$S/m/threads.go")" $D/inbox/threads/threads.go
printf '100644 %s\t%s\n' "$(git hash-object -w "$S/m/inbox_read.go")" $D/api/inbox/inbox_read.go; } > $S/l7.list
git update-index --index-info < $S/l7.list
git commit-tree "$(git write-tree)" -p $B -F $S/l7.msg | tee $S/landing7.txt
git diff --stat 1e71b79d3f0709fc8993155ae4b265244fa59d98 "$(cat $S/landing7.txt)" | cat
