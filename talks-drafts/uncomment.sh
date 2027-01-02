# comment check of the files that talks changes, in a small repository of its own
set -e
cd /legion/scratch/tmp/join; W=$(mktemp -d -p /legion/scratch/tmp/talks); M=9ee91449d6cab0f1054dfed2b7e6ec6689d8a308
git diff --diff-filter=d --name-only e17bcb10a88532d5c18b34716755733866d788c1 $M -- '*.go' '*.ts' '*.sh' > $W.list
xargs -a $W.list git archive $M | tar -x -C $W
cd $W; git init -q .; git add -A >/dev/null
/legion/scratch/tmp/talks/uncomment -check $(cat $W.list); echo "uncomment exit $?"
