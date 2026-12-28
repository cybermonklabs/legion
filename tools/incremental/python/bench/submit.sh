#!/usr/bin/env bash
# submit.sh NAME ROUNDS: runs job.sh in a build Job. The environment of Python is that of the earlier trial (its name is its content).
set -euo pipefail
D=/work/tmp/lib-or-prog.OdI0dz C=/work/tmp/pivot-cut
name=$1 rounds=$2
shift 2
mkdir -p $D/jobs
tmp=$(mktemp -d $D/pack.XXXXXX)
trap 'rm -rf "$tmp"' EXIT
below_root() { printf '%s\n' "${@#/}"; }
tar -cf - -C / --exclude=__pycache__ --exclude=.venv --exclude=.codegraph --exclude=.git --exclude=base/packages/pivot/tests \
	$(below_root $C/base $C/frozen/j $C/pivot/incremental $C/pivot/packages/pivot/src $C/pivot/packages/pivot-tui/src $C/pivot/pyproject.toml \
		$D/pivot/packages/pivot/src $D/pivot/packages/pivot-tui/src $D/bin $D/tools $D/lean-out $D/elan/toolchains/*/lib/lean/*.so) | gzip -1 >"$tmp/tree.tgz"
sum=$(sha256sum "$tmp/tree.tgz" | cut -d' ' -f1)
object=infra-9656-library-or-program/tree-${sum:0:16}.tgz
gcloud storage cp --quiet --no-clobber "$tmp/tree.tgz" "gs://theorem-build-io/in/$object" >&2
gen=$(gcloud storage objects describe "gs://theorem-build-io/in/$object" --format='value(generation)')
bash /work/bin/legion-remote-test.sh --ref d5ae4d9f6fa3ea2a61db1d4fb285045fbb1f37c9 \
	--owner sami --project infra --class build-nosandbox --cpus "${CPUS:-30}" --mem "${MEM:-64Gi}" --work-disk 64Gi --deadline 10800 \
	--artifacts /work/evidence --title "INFRA-9656 library or program: $name" \
	--input "venv.tgz=$(<$C/venv.input)" --input "tree.tgz=$object#$gen@$sum" \
	--out "$D/jobs/$name.log" --tail 15 --keep-job "$@" \
	--sh 'tar -xzf "$RT_INPUTS/venv.tgz" -C / && tar -xzf "$RT_INPUTS/tree.tgz" -C / && bash /work/tmp/lib-or-prog.OdI0dz/tools/job.sh '"$rounds"
