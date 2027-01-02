# tabs7.sh <label> <dist>: the two lists of Priorities that go down to the foot, WebKit
cd $TMPDIR/t2/prod; wk() { ENGINE=webkit PLAYWRIGHT_BROWSERS_PATH=/legion/scratch/tmp/pw SCRIPT=height.mjs bash draw.sh $1 $2 200 2>&1 | grep -v '^dispatch proxy\|pid=\|^exit 0' | cut -c1-400; }
TOUCH=1 LISTS=none,backlog SIZES=820x1180,390x844 wk $1 $2; LISTS=none,backlog SIZES=1440x900 wk $1 $2
