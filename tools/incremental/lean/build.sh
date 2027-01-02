#!/usr/bin/env bash
# build.sh TOOLCHAIN [PROGRAM.lean...]: builds the programs of this package with the Lean of sjawhar/lean4 at TOOLCHAIN,
# the only one that records what a compile asked. They link its shared libraries, since the plug-in is written on Lake's
# own code.
# LEANPLUG_RUNPATH: where the programs look for those libraries when they start, as the linker's `-rpath` takes it. By
# default the toolchain's `lib` and `lib/lean`. A pack gives '$ORIGIN/toolchain/lib:$ORIGIN/toolchain/lib/lean' (in
# single quotes): the programs then find them through a link `toolchain` in their own directory, wherever that lies.
set -euo pipefail
tc=$(cd "${1:?usage: build.sh TOOLCHAIN [PROGRAM.lean...]}" && pwd)
runpath=${LEANPLUG_RUNPATH:-$tc/lib:$tc/lib/lean}
cd "$(dirname "${BASH_SOURCE[0]}")"
"$tc/bin/lake" build LeanPlug
mkdir -p .lake/build/bin
for main in "${@:2}"; do
	name=${main##*/}
	name=${name%.lean}
	"$tc/bin/lake" env "$tc/bin/lean" -c ".lake/build/ir/$name.main.c" "$main"
	# -fPIC: without it a program that names a constant of the shared libraries gets a copy of it that they never
	# initialize (a copy relocation), and reads NULL before `main`.
	cc -O2 -fPIC -DNDEBUG -I"$tc/include" -o ".lake/build/bin/$name" ".lake/build/ir/$name.main.c" \
		-Wl,--whole-archive .lake/build/lib/libleanplug_LeanPlug.a -Wl,--no-whole-archive \
		-L"$tc/lib/lean" -lLake_shared -lleanshared -Wl,-rpath,"$runpath" -Wl,-rpath-link,"$tc/lib" -Wl,--allow-shlib-undefined
done
