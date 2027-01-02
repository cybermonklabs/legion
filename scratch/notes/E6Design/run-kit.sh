#!/usr/bin/env bash
# run-kit.sh <kit> <ref> <title>
cd /legion/scratch/tmp/arch-7430/kept-tree
bash /legion/scratch/tmp/version-text-scratch/m1/pack.sh "$1" "$2" "$3" "$PWD/$1.log" "$1.sh" && bash "$1.sh"
