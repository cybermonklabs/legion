# landing2.sh: the member with the repairs of tests that come after it
set -e
cd /legion/scratch/tmp/join; S=/legion/scratch/tmp/talks; B=1e71b79d3f0709fc8993155ae4b265244fa59d98
export GIT_INDEX_FILE=$S/l2.index; rm -f $GIT_INDEX_FILE; git read-tree $B
put() { printf '100644 %s\t%s\n' "$(git hash-object -w "$S/m/$1")" "$2"; }
{ put twobuild.go packages/envoy/cmd/dispatch/twobuild_conversation_marks_test.go; } | git update-index --index-info
printf 'test(dispatch): both builds may differ in the field muted, which one of them does not know\n\nINFRA-10516\n\nOmp-Session: 01a2d4f8-22db-729e-ae87-f78dd9d1dcfa\nLegion-Role: implementer\n' > $S/l2.msg
git commit-tree "$(git write-tree)" -p $B -F $S/l2.msg | tee $S/landing2.txt
