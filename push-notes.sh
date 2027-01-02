#!/usr/bin/env bash
# push-notes.sh <message>: puts the text, the note and this script on top of the notes branch; every other file there stays.
cd /legion/scratch/tmp/impl-9354 || exit 1; export XDG_CACHE_HOME=$TMPDIR/cache
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com' GIT_COMMITTER_NAME='legion-implementer[bot]' GIT_COMMITTER_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'
G=/opt/legion/bin/git D=/legion/scratch/tmp/clones/presence-write W=ap2.z0Oz B=refs/heads/legion/INFRA-9354.wip-pages-notes
grep -nE 'gs:/[/]|tailne[t]|\.interna[l]|iam[.]g|theorem-buil[d]' $W/left.md $W/push-notes.sh role/absence-pages.body.md && { echo "a private name"; exit 1; }
P=$($G -C $D ls-remote origin $B | cut -f1); [ -n "$P" ] || { echo "no parent"; exit 1; }
$G -C $D fetch -q --no-tags origin "$B:refs/keep/pages-notes" || exit 1
e() { printf '%s blob %s\t%s\n' "$1" "$($G -C $D hash-object -w "$PWD/$2")" "$3"; }
T=$( { $G -C $D ls-tree "$P" | grep -vE $'\t(left\\.md|push-notes\\.sh|absence-pages\\.body\\.md)$'; e 100644 $W/left.md left.md; e 100755 $W/push-notes.sh push-notes.sh; e 100644 role/absence-pages.body.md absence-pages.body.md; } | $G -C $D mktree) || exit 1
C=$(printf '%s (INFRA-9354)\n\nOmp-Session: 01a2b84c-1ea4-740f-bb09-a750c10b2f4c\nLegion-Role: implementer\n' "$1" | $G -C $D commit-tree "${T:?}" -p "$P"); echo "commit $C"
$G -C $D diff --stat "$P" "${C:?}" | cat
$G -C $D push origin "${C:?}:$B"; echo "push $?"; $G -C $D ls-remote origin $B
