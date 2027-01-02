# landing5.sh: the member with the repairs of tests that come after it
set -e
cd /legion/scratch/tmp/join; S=/legion/scratch/tmp/talks; B=$(cat /legion/scratch/tmp/talks/landing4.txt)
export GIT_INDEX_FILE=$S/l5.index; rm -f $GIT_INDEX_FILE; git read-tree $B
put() { printf '100644 %s\t%s\n' "$(git hash-object -w "$S/m/$1")" "$2"; }
D=packages/envoy/internal/dispatch/store
{ put kept_decisions_test.go $D/key_fill_leaves_kept_decisions_test.go; put past_conversations_test.go $D/key_fill_past_conversations_test.go
put conversations_agree.up.sql $D/migrations/20270102112005_conversations_agree.up.sql; } | git update-index --index-info
printf 'test(dispatch): the key fills of the release before meet every later migration\n\nThe step of a dismissed conversation ends before the migration that moves it, so its test opens that step again. The test of the kept decisions runs the later migrations before it asks which steps are left.\n\nINFRA-10516\n\nOmp-Session: 01a2d4f8-22db-729e-ae87-f78dd9d1dcfa\nLegion-Role: implementer\n' > $S/l5.msg
git commit-tree "$(git write-tree)" -p $B -F $S/l5.msg | tee $S/landing5.txt
