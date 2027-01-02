# pushl.sh <commit> <branch>: the same push with a smaller pack step, until origin holds it
cd /legion/repos/github.com/cybermonklabs/legion
for i in $(seq 12); do
  [ "$(git ls-remote origin refs/heads/$2 | cut -f1)" = "$1" ] && { echo "$2 ${1:0:10}"; exit 0; }
  git -c pack.threads=1 -c pack.windowMemory=8m -c pack.window=2 -c pack.deltaCacheSize=1m -c core.deltaBaseCacheLimit=4m push -q --no-thin origin $1:refs/heads/$2 2>&1 | grep -v '^remote' | tail -1
done
echo "NOT PUSHED $2"; exit 1
