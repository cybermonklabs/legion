# tag-of.sh <commit>: the first published legion-envoy release that holds the commit, as "<tag> <commit of the tag>". Exit 1 where there is none yet.
set -eu
cd /legion/workspaces/cybermonklabs/legion/infra-10514.old-gone
C=$(git rev-parse --verify "$1^{commit}"); git fetch -q origin 'refs/tags/legion-envoy-v*:refs/tags/legion-envoy-v*' 2>/dev/null || { echo "tags not fetched" >&2; exit 2; }
for t in $(git tag --list 'legion-envoy-v*' --sort=v:refname --contains $C); do
  a=$(curl -sSI -m 30 -o /dev/null -w '%{http_code}' "https://github.com/cybermonklabs/legion/releases/download/$t/SHA256SUMS")
  case $a in 302) echo "$t $(git rev-parse "$t^{commit}")"; exit 0;; 404) echo "$t holds it and is not published" >&2;; *) echo "$t: GitHub answers $a" >&2; exit 2;; esac
done
echo "no published release holds ${C:0:12} yet" >&2; exit 1
