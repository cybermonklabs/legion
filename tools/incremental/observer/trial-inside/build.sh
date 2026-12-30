#!/bin/bash
# build.sh OUT: the page and the trial recorder
set -e; cd "$(dirname "$0")"; out=$1; mkdir -p $out
len=$(printf '#include "inside.h"\n#include <stdio.h>\nint main(void){printf("%%lu", sizeof(struct shared));}' | gcc -I. -xc - -o $out/len && $out/len)
gcc -O2 -mgeneral-regs-only -ffreestanding -fno-stack-protector -fno-pic -fcf-protection=none -mno-red-zone -fno-asynchronous-unwind-tables -fno-tree-loop-distribute-patterns -Wall -c page.c -o $out/page.o
gcc -DX -Wa,--defsym,SHAREDLEN=$len -c page.S -o $out/head.o
ld -static -nostdlib -T page.ld $out/head.o $out/page.o -o $out/page.elf
objcopy -O binary $out/page.elf $out/page.bin
[ $(stat -c %s $out/page.bin) -le 16384 ]
[ -f trial.c ] && gcc -O2 -Wall -pthread trial.c -o $out/trial
for one in price raw starts low turns times order; do [ ! -f $one.c ] || gcc -O2 -Wall -pthread $one.c -o $out/$one; done
ls -la $out/page.bin
