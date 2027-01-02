# abr-save.sh <message>: backs up the description draft and the list generator on the wip branch, one commit on its tip.
cd /legion/scratch/tmp/clones/presence-write || exit 1
g=/opt/legion/bin/git; I=/legion/scratch/tmp/impl-9354; B=legion/INFRA-9354.wip-absence-repair
R=$($g ls-remote origin refs/heads/$B | cut -f1); [ -n "$R" ] && $g fetch -q origin "+refs/heads/$B:refs/keep/absence-wip" || exit 1
W=$(mktemp -d /legion/scratch/tmp/abr-save.XXXXXX); export GIT_INDEX_FILE=$W/index
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'
export GIT_COMMITTER_NAME="$GIT_AUTHOR_NAME" GIT_COMMITTER_EMAIL="$GIT_AUTHOR_EMAIL"
$g read-tree $R || exit 1
for f in n15/abr-lists.py role/absence.body.md role/absence.body.ids.md n15/abr-landing-ids.msg n15/abr-landing.msg n15/abr-json-merge.py n15/abr-api.attributes n15/abr-api-cut.sh role/absence-reads.body.md n15/abr-trial-resolve.py n15/abr-reads-join.py n15/abr-join-commit.sh n15/abr-finish-join.sh n15/abr-reads-on-join.sh n15/abr-gen5.sh n15/abr-trial.msg n15/abr-rejoin.sh n15/abr-trial-texts.py n15/abr-vet-all.sh n15/abr-trial.schemas.diff n15/abr-trial.gone n15/abr-land.sh n15/abr-compare.sh n15/abr-pick.sh n15/abr-commit.sh n15/abr-comments.msg n15/abr-reads-green.msg n15/abr-save.sh; do O=$($g hash-object -w $I/$f) && $g update-index --add --cacheinfo 100644,$O,scratch/${f##*/} || exit 1; done
T=$($g write-tree) || exit 1
printf '%s\n' "wip: $1, not for review (INFRA-9354)" '' 'Omp-Session: 01a2b84c-1ea4-740f-bb09-a750c10b2f4c' 'Legion-Role: implementer' > $W/msg
C=$($g commit-tree $T -p $R -F $W/msg) || exit 1
echo "commit $C"; $g diff --stat $R $C; $g push origin "${C:?}:refs/heads/$B"; echo "push $?"; rm -r "$W"
