# joint.sh <package> <src>: two copies of src, `src-j22544` with #22544 alone and `src-jboth` with this change too
set -eu; P=$1 S=$1/$2; W=$(cd "$(dirname "$0")" && pwd)
for n in j22544 jboth; do
  D=$P/src-$n; rm -rf $D; mkdir $D; cp -r $S/. $D/; rm -f $D/*--*.ts
  cp $W/empty-list-paragraph.22544.ts $D/empty-list-paragraph.ts
  from=$([[ $n == jboth ]] && echo $S/markdown-writer.ts || echo $W/markdown-writer.before.ts)
  sed -e 's#import { nonInterruptingSublistJoin } from#import { blankBeforeClosingFenceJoin, nonInterruptingSublistJoin } from#' -e 's#join: \[nonInterruptingSublistJoin#join: [nonInterruptingSublistJoin, blankBeforeClosingFenceJoin#' $from > $D/markdown-writer.ts
  grep -q 'blankBeforeClosingFenceJoin\(, quotedListJoin\)\?\]' $D/markdown-writer.ts
done
