# pushr.sh <commit> <branch>: pushes until origin holds it
cd /legion/repos/github.com/cybermonklabs/legion
for i in 1 2 3 4 5 6; do
  [ "$(git ls-remote origin refs/heads/$2 | cut -f1)" = "$1" ] && { echo "$2 ${1:0:10}"; exit 0; }
  git push -q origin $1:refs/heads/$2 2>&1 | grep -v '^remote' | tail -1; sleep $((i*3))
done
echo "NOT PUSHED $2"; exit 1
