set -e; K=$(cd "$(dirname "$0")" && pwd); G=/legion/repos/github.com/cybermonklabs/legion/.git; export GIT_INDEX_FILE=$(mktemp -u)
for f in README.md zz.go.txt onto.sh push-kit.sh evidence-run3.txt $(cd $K; ls extra-* 2>/dev/null); do b=$(git -C $G hash-object -w --stdin < $K/$f); git -C $G update-index --add --cacheinfo 100644,$b,tester-8/$f; done
c=$(printf 'scratch: tests and evidence of tester-8 for ref-queues, not for merge\n\nLegion-Role: tester\n' | git -C $G -c user.name=legion-tester -c user.email=legion-tester@users.noreply.github.com commit-tree $(git -C $G write-tree)); rm -f $GIT_INDEX_FILE
git -C $G push -q origin +$c:refs/heads/scratch/INFRA-10507-tester-8-kit; echo $c
