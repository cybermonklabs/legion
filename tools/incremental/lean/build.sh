#!/usr/bin/env bash
# build.sh TOOLCHAIN: builds the programs of this package with the Lean of sjawhar/lean4 at TOOLCHAIN, the only one that
# records what a compile asked. They link its shared libraries, since the plug-in is written on Lake's own code.
set -euo pipefail
tc=$(cd "${1:?usage: build.sh TOOLCHAIN}" && pwd)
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
		-L"$tc/lib/lean" -lLake_shared -lleanshared -Wl,-rpath,"$tc/lib:$tc/lib/lean" -Wl,-rpath-link,"$tc/lib" -Wl,--allow-shlib-undefined
done
