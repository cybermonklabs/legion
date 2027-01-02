# blobs.sh <from> <to>...: fetches, in one call under the fetch lock, the file contents that each <to> changes against <from> and that the store lacks
# usage: blobs.sh <base> <commit> [<base> <commit>]...
L=/legion/scratch/tmp/git.lock; U=https://github.com/cybermonklabs/legion; cd /legion/scratch/tmp/clones/me || exit 1; export GIT_NO_LAZY_FETCH=1
D=$(mktemp -d /legion/scratch/tmp/waiting/blobs.XXXX) || exit 1
while [ $# -ge 2 ]; do git diff-tree -r --no-renames "$1" "$2" | awk '$5!="D"{print $4} $5!="A"{print $3}' >> $D/all; shift 2; done
sort -u $D/all | grep -v '^0*$' > $D/uniq; git cat-file --batch-check < $D/uniq | awk '$2=="missing"{print $1}' > $D/missing; echo "contents $(wc -l < $D/uniq), missing $(wc -l < $D/missing)"
if [ -s $D/missing ]; then flock -w 3000 $L timeout 900 git -c fetch.negotiationAlgorithm=noop fetch -q $U --no-tags --no-write-fetch-head --recurse-submodules=no --filter=blob:none --stdin < $D/missing; echo "fetch $?"; git cat-file --batch-check < $D/missing | grep -c missing | sed 's/^/still missing /'; fi
rm -f $D/all $D/uniq $D/missing; rmdir $D
