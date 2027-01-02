#!/bin/bash
# kindsrun.sh <log> "<ENV>"
cd $TMPDIR/t10504/drive
bash go-cluster.sh $1 ${HEAD:-b5a633fe724bb32827e24bff5bead6b779e3412f} ${BEFORE:-c3f0dbe61b91e9116dc010645fc560b9b7e8f92c} "DRIVE=kinds.ts SCALE=1 WORKERS=6 $2" --deadline 2400 >/dev/null 2>&1
grep -E "^\[[0-9.]+s\] (ok|FAIL|VERDICT|==|NOT|migrate|both|comments|even)|   kind |on the issues of|long questions|the large comments|held save|spread of|   slow [a-z.]+ on [a-z]+ [0-9]+ ms in|^\[[0-9.]+s\]       [0-9]+ ms:|during migrate|the copies|holds of the two|about [0-9]+ ms under|   line of |   a step of the |   the fill of the links ended|   saves on the two large|LONGHOLDS|table-copies|^CRASHES|TEST_EXIT|rror:" ../$1 | cut -c1-380 | tail -130
