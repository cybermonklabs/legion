#!/bin/bash
# same.sh: programs give the same with the page as without it
D=$1; bad=0
try() { a=$("$@" 2>&1); x=$?; b=$(timeout 60 ./trial -m page $EXTRA -o same.table -- "$@" 2>&1); y=$?; s=$(grep -c '^stopped' same.table); if [ "$a" = "$b" ] && [ $x = $y ]; then echo "same ($x, $(echo "$a" | wc -l) lines): $*" | cut -c1-110; else echo "OTHER ($x, $y): $*"; diff <(echo "$a") <(echo "$b") | head -n 6; bad=1; fi; }
try ls -lR $D/observer/src
try find $D -name '*.rs' -newer $D/engine/Cargo.toml
try /usr/bin/git -C $D log --oneline -n 5 --stat -- observer/src
try /usr/bin/git -C $D ls-files observer
try /usr/local/bin/jj --version
try /usr/bin/python3 -I -c 'import os,sys,json; print(sorted(os.listdir(sys.argv[1])), os.stat(sys.argv[1]).st_ino, os.getcwd()); print([os.path.exists(p) for p in ["/nope","/etc/hosts",""]])' $D
try bash -c 'cd '$D'; for f in *; do [ -d $f ] && echo "$f dir"; done; [ -e /nope ] || echo no; ls /nope; cat /nope/x; (exit 3); trap "echo hi" USR1; kill -USR1 $$; echo done'
try /opt/node/bin/node -e 'const fs=require("fs");console.log(fs.readdirSync(process.argv[1]), fs.existsSync("/nope"), fs.statSync(process.argv[1]).ino)' $D
try /usr/local/bin/bun -e 'const fs=require("fs");console.log(fs.readdirSync(process.argv[1]), fs.existsSync("/nope"))' $D
try gcc -xc -fsyntax-only -v /dev/null
exit $bad
