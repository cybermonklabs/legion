set -uo pipefail
S=$PWD; O=/work/tmp/omp; B=$(cat omp/base); export HOME=/work/tmp/home; mkdir -p $HOME /work/tmp/b15 /work/tmp/rel
say() { echo "CTL $*"; }
(cd /work/tmp/b15 && echo '{"name":"x","private":true}' > package.json && /work/bin/rt-npm-cache bun add @oven/bun-linux-x64@1.5.0 > add.log 2>&1); BUN=$(ls /work/tmp/b15/node_modules/@oven/bun-linux-x64/bin/bun 2>/dev/null); say "bun $($BUN --version 2>&1 | head -1)"; [ -n "$BUN" ] || tail -5 /work/tmp/b15/add.log
export PATH=$(dirname $BUN):$PATH
git init -q $O && cd $O && git fetch -q --depth 1 https://github.com/cybermonklabs/oh-my-pi.git $B && git checkout -q FETCH_HEAD; say "clone exit $? $(git rev-parse HEAD)"
V=19.9.0-sami.20270102-130540; curl -fsSL -o /work/tmp/rel/o.tgz https://github.com/cybermonklabs/oh-my-pi/releases/download/v$V/omp-v$V-linux-x64.tar.gz; say "release exit $?"; tar tzf /work/tmp/rel/o.tgz | head -8 | sed 's/^/CTL tar /'; tar xzf /work/tmp/rel/o.tgz -C /work/tmp/rel
X=$(find /work/tmp/rel -type f -name 'omp*' -size +50M | head -1); chmod +x $X; (cd /work/tmp/rel && PI_NATIVES_DIR=/work/tmp/nat $X grep nothing . > grep.log 2>&1); say "omp grep exit $?"
find /work/tmp/nat -name '*.node' 2>/dev/null | head -6 | sed 's/^/CTL node /'; N=$(find /work/tmp/nat -name 'pi_natives*.node' 2>/dev/null | head -1)
[ -n "$N" ] && for v in "" -modern -baseline; do cp "$N" packages/natives/native/pi_natives.linux-x64$v.node; done
/work/bin/rt-npm-cache bun install --frozen-lockfile > /work/tmp/inst.log 2>&1; r=$?; say "install exit $r"; [ $r = 0 ] || tail -8 /work/tmp/inst.log | sed 's/^/CTL inst /'
run() { # <label> <file> [pattern]
  local l=$1 f=$2 p=${3:-}; (cd packages/coding-agent && timeout -k 5 ${LIMIT:-900} bun test --timeout=${TMO:-60000} ${p:+-t "$p"} $f > /work/tmp/$l.log 2>&1); local r=$?
  say "$l $f exit $r $(grep -aE '^ *[0-9]+ (pass|fail)' /work/tmp/$l.log | tr '\n' ' ')"; grep -aE '^\(fail\)|^error:|SyntaxError|Cannot find' /work/tmp/$l.log | sort | uniq | head -20 | sed "s/^/CTL | $l /"; }
. $S/omp/do.sh
