set -uo pipefail
W=/legion/workspaces/cybermonklabs/legion/infra-8402.reading-words
again() { local n; for n in 1 2 3 4 5; do "$@" && return 0; echo "attempt $n of $2 $3 $4 failed" >&2; sleep 4; done; return 1; }
again jj -R $W describe -r @ -m "$(cat $TMPDIR/rw/msg-asks.txt)" || exit 1
again jj -R $W bookmark set infra-8402/words-asks -r @ --allow-backwards || exit 1
again jj -R $W git push --remote origin --bookmark exact:infra-8402/words-asks --allow-new || again jj -R $W git push --remote origin --bookmark exact:infra-8402/words-asks || exit 1
sha=$(jj --ignore-working-copy -R $W log --no-graph -r 'bookmarks(exact:"infra-8402/words-asks")' -T commit_id)
got=$(git -C /legion/repos/github.com/cybermonklabs/legion ls-remote origin refs/heads/infra-8402/words-asks | cut -f1)
[ "$got" = "$sha" ] || { echo "origin at $got, not $sha"; exit 1; }
echo "$sha" > $TMPDIR/rw/asks.sha; echo "PUSHED $sha"
"$LEGION_REMOTE_TEST" --ref $sha --sh "$(cat $TMPDIR/rw/job/asks.sh)" --cpus 8 --mem 24Gi --out $TMPDIR/rw/asks-${sha:0:8}.log > $TMPDIR/rw/asks-${sha:0:8}.out 2>&1
echo "job exit $?"; grep -aE '^== |exit|^(ok|FAIL|---|#)|\.go:[0-9]+:[0-9]+:|--- FAIL|no skip|panic' $TMPDIR/rw/asks-${sha:0:8}.log | cut -c1-260 | head -120
