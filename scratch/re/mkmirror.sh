set -eu
C=/legion/scratch/cache/legion-remote-test/legion.git; N=$TMPDIR/re/mirror.git; G="git --git-dir=/legion/repos/github.com/cybermonklabs/legion/.git"
rm -rf $N; git init -q --bare $N; cp $C/config $N/config; printf '%s\n' $C/objects > $N/objects/info/alternates
$G ls-remote origin 'refs/tags/legion-envoy-v*' | grep -v '\^{}' > $TMPDIR/re/tags.list; wc -l < $TMPDIR/re/tags.list
export GIT_NO_LAZY_FETCH=1
cut -f1 $TMPDIR/re/tags.list | git -C $N cat-file --batch-check | awk '$2!="missing"{print $1}' | sort -u > $TMPDIR/re/have.list; wc -l < $TMPDIR/re/have.list
{ echo "# pack-refs with: sorted "; { echo "$(cat $C/refs/heads/main 2>/dev/null || awk '$2=="refs/heads/main"{print $1}' $C/packed-refs) refs/heads/main"; awk 'NR==FNR{h[$1]=1;next} h[$1]{print $1" "$2}' $TMPDIR/re/have.list $TMPDIR/re/tags.list; } | LC_ALL=C sort -k2; } > $N/packed-refs
git -C $N for-each-ref | wc -l
date -u
git --git-dir=$TMPDIR/re/mirror.git config core.alternateRefsCommand "true #"
