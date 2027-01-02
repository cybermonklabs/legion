#!/bin/bash
# usage: wip.sh <message> ; commits new2 and root onto infra-8402/uploads-real in the small clone "lean" and pushes it
set -euo pipefail
U="$TMPDIR/up"; cd "$U/lean"; [ "$(git rev-parse --absolute-git-dir)" = "$U/lean/.git" ]
P=$(cat "$U/base"); git cat-file -e "$P^{commit}"
export GIT_INDEX_FILE="$U/index.lean"; rm -f "$GIT_INDEX_FILE"
git read-tree "$P"
(cd "$U/new2" && find . -type f | sed 's|^\./||' | sort) > "$U/files"
sed "s|^|$U/new2/|" "$U/files" | git hash-object -w --stdin-paths | paste - "$U/files" | awk -F'\t' '{print "100644 "$1"\tpackages/envoy/internal/dispatch/"$2}' | git update-index --index-info
(cd "$U/root" && find . -type f | sed 's|^\./||' | sort) > "$U/rootfiles"
sed "s|^|$U/root/|" "$U/rootfiles" | git hash-object -w --stdin-paths | paste - "$U/rootfiles" | awk -F'\t' '{print "100644 "$1"\t"$2}' | git update-index --index-info
[ -s "$U/deleted" ] && git update-index --force-remove --stdin < "$U/deleted"
t=$(git write-tree --missing-ok); [ "$t" = "$(git rev-parse "$P^{tree}")" ] && { echo "nothing new"; exit 0; }
c=$(printf '%s\n\nOmp-Session: 01a2d44d-957b-78ca-803d-8a3687662dd9\nLegion-Role: implementer\n' "$1" | git commit-tree "$t" -p "$P")
unset GIT_INDEX_FILE
git push origin "$c:refs/heads/infra-8402/uploads-real" 2>&1 | tail -3 || true
[ "$(git ls-remote origin refs/heads/infra-8402/uploads-real | cut -f1)" = "$c" ] || { echo "not pushed: $c"; exit 1; }
git update-ref refs/heads/work "$c"; echo "$c" > "$U/base"; : > "$U/deleted"; echo "$c"
