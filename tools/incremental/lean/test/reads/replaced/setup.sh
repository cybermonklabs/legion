set -e
cc -O1 -DNUMBER=3 -DSWAP=1 -o tool/cc.orig tool/wrap.c
cc -O1 -DNUMBER=4 -DSWAP=0 -o tool/cc.next.orig tool/wrap.c
cp tool/cc.orig tool/cc
cp tool/cc.next.orig tool/cc.next
