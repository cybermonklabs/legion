set -uo pipefail
W=/legion/workspaces/cybermonklabs/legion/infra-8402.reading-words; G=$(git -C $LEGION_WORKSPACE rev-parse --path-format=absolute --git-common-dir)
A=$(cat $TMPDIR/rw/asks2.sha); [ -f $TMPDIR/rw/quotes.files ] || git --git-dir=$G diff --name-only $A $(cat $TMPDIR/rw/quotes.sha) > $TMPDIR/rw/quotes.files
q=$(FORCE=1 bash $TMPDIR/gitcommit.sh $W $A $TMPDIR/rw/msg-quotes.txt infra-8402/words-quotes-3 $(cat $TMPDIR/rw/quotes.files) | tail -1)
[ ${#q} = 40 ] && echo $q > $TMPDIR/rw/quotes.sha && echo "quotes $q"
