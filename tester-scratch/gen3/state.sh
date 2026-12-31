#!/usr/bin/env bash
# state.sh <suffix>: one line for each run at the head: how far, and what did not do as it should.
G=$(cd "$(dirname "$0")" && pwd); x=$1; date -u +%T
for f in $G/logs/ctl-*$x.launch; do k=$(basename $f .launch); L=$G/logs/$k.log; [ -s $L ] || { echo "$k: $(tail -1 $f | cut -c1-90)"; continue; }
  echo "$k: $(grep -cE '^tester: [^ ]+ exit=[1-9]' $L) failed as planted of $(grep -c '' $G/parts/$(echo $k | sed "s/^ctl-//; s/$x\$//").tsv); $(grep -oE 'CONTROLS DONE.*|TREE NOT CLEAN' $L | tail -1)"
  grep -E '^tester: head-.* exit=[1-9]|DOES NOT APPLY|build failed' $L | cut -c1-200; awk '/^tester: control/{c=1} c' $L | grep -E '^tester: [^ ]+ exit=0' | sed 's/^/  CAUGHT NOTHING /' | cut -c1-160; done
for f in $G/logs/pos-*$x.launch; do k=$(basename $f .launch); L=$G/logs/$k.log; [ -s $L ] || { echo "$k: $(tail -1 $f | cut -c1-90)"; continue; }
  echo "$k: $(grep -oE 'pass=[0-9]+ of [0-9]+' $L | awk -F'[= ]' '{p+=$2;n+=$4} END{print p+0" of "n+0}') $(grep -oE 'POSITIVES DONE.*' $L)"; grep -E '^tester: .* exit=' $L | grep -vE "exit=0 .*fail=\[\] skip=\[\] missing=\[\] others=0" | cut -c1-400; done
for k in roll$x labels$x; do echo "$k: $(grep -oE 'ROLL27 DONE.*|LABELS DONE.*' $G/logs/$k.log 2>/dev/null | tail -1)"; done
for f in $G/logs/drive$x*.launch; do k=$(basename $f .launch); echo "$k: $(grep -oE 'MIXED DONE.*' $G/logs/$k.log 2>/dev/null)"; grep -E '[0-9] BAD ' $G/logs/$k.log 2>/dev/null | cut -c1-220; done
