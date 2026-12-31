#!/usr/bin/env bash
# Scratch runner for way_a.hours: TLC visits every state of each module that a row names. Never merged.
# Usage: run-hours.sh [hours|tens|wide|all]. "hours" has a clock of whole hours, "tens" one of ten minutes.
# FILE is the model. TOOLS is a directory with bin/quint, jre and home; without it the pinned tools are fetched.
# ONLY keeps the rows whose module matches it. WORKERS and HEAP go to TLC, LIMIT is each row's limit in seconds.
# TRACE is how many lines of a red row's order go out. A state takes some 15 lines.
# A row is right when TLC gives its colour. A compile error, a full heap and the limit are no colour: "undecided".
set -uo pipefail
HOURS='green hoursForm NoSilentLoss and GapReachesBack and WellFormed
red hoursForm NeverWroteSpared
red hoursForm NeverToldByOwnAge
green hoursSpare47 NoSilentLoss and WellFormed
red hoursSpare48 NoSilentLoss
green hoursBack119 GapReachesBack and WellFormed
red hoursBack118 GapReachesBack'
TENS='green tensForm NoSilentLoss and GapReachesBack and WellFormed
red tensForm NeverWroteSpared
red tensForm NeverToldByOwnAge
red tensSpare47 NoSilentLoss
red tensBack119 GapReachesBack
red tensBehind20 NoSilentLoss
green tensBehind20 GapReachesBack and WellFormed
red tensBehind30 GapReachesBack
red tensAhead10 NoSilentLoss
green tensAhead10 GapReachesBack and WellFormed
red tensAhead20 GapReachesBack
green tensAnswer20 NoSilentLoss and GapReachesBack and WellFormed
red tensAnswer30 NoSilentLoss
green tensAnswer30After NoSilentLoss and GapReachesBack and WellFormed
green tensLate20After NoSilentLoss and GapReachesBack and WellFormed
red tensLate20After NeverWroteSpared
red tensLate20Before NoSilentLoss
red tensLate40After NoSilentLoss'
WIDE='green wide40Before NoSilentLoss and GapReachesBack and WellFormed
red wide40Before NeverWroteSpared
red wide40Before NeverToldByOwnAge
green wide40BeforeBehind NoSilentLoss and GapReachesBack and WellFormed
green wide40After NoSilentLoss and GapReachesBack and WellFormed
red wide40After NeverWroteSpared
red wide41Before NoSilentLoss
green wide42After NoSilentLoss and GapReachesBack and WellFormed
red wide43After NoSilentLoss'

case ${1:-all} in
  hours) rows=$HOURS ;; tens) rows=$TENS ;; wide) rows=$WIDE ;; all) rows=$HOURS$'\n'$TENS$'\n'$WIDE ;;
  *) echo "unknown part: $1"; exit 64 ;;
esac
here=$(cd -- "$(dirname -- "$0")" && pwd)
file=$(realpath -- "${FILE:-$here/way_a.hours.qnt}") || exit 70
work=$(mktemp -d "${RUNNER_TEMP:-/tmp}/hours.XXXXXX") || exit 70
get() { curl -fsSL --retry 3 --max-time 300 -o "$2" "$1" && echo "$3  $2" | sha256sum -c - || exit 70; }
if [ -z "${TOOLS:-}" ]; then
  TOOLS=$work/tools; home=$TOOLS/home
  mkdir -p "$TOOLS/bin" "$TOOLS/jre" "$home/rust-evaluator-v0.8.0" "$home/apalache-dist-0.62.4" || exit 70
  quint=https://github.com/quint-co/quint/releases/download
  get $quint/v0.35.0/quint-linux-amd64 "$TOOLS/bin/quint" 97168714b661bda7383383f1104e1482d2fc5bda245ac8f49d292c17464c0b39
  get $quint/evaluator%2Fv0.8.0/quint_evaluator-x86_64-unknown-linux-gnu.tar.gz "$work/ev.tgz" 774020b648a887f511d040fd564a8223c62a996b80f8dc50ea24d8630235be51
  get https://github.com/apalache-mc/apalache/releases/download/v0.62.4/apalache.tgz "$work/ap.tgz" 8ac8488422c30d552735bae11b92a2d014d8e02e8608702acc08f9a2d8a9abb2
  get https://github.com/adoptium/temurin21-binaries/releases/download/jdk-21.0.13.1%2B2/OpenJDK21U-jre_x64_linux_hotspot_21.0.13.1_2.tar.gz "$work/jre.tgz" 18f44fab9065217f3ba61d0eef8a7b5f3c3713aa7293001b0d4ac10ede3850f0
  chmod +x "$TOOLS/bin/quint"
  tar -xzf "$work/ev.tgz" -C "$home/rust-evaluator-v0.8.0" || exit 70
  tar -xzf "$work/ap.tgz" -C "$home/apalache-dist-0.62.4" || exit 70
  tar -xzf "$work/jre.tgz" --strip-components=1 -C "$TOOLS/jre" || exit 70
fi
export QUINT_HOME=$TOOLS/home JAVA_HOME=$TOOLS/jre PATH=$TOOLS/jre/bin:$PATH
q=$TOOLS/bin/quint jar=$QUINT_HOME/apalache-dist-0.62.4/apalache/lib/apalache.jar
[ -x "$q" ] && [ -x "$JAVA_HOME/bin/java" ] && [ -f "$jar" ] || { echo "a tool is missing under $TOOLS"; exit 70; }
sha256sum "$file"
"$q" typecheck "$file" || { echo "the typecheck failed, so no row ran"; exit 1; }

ran=0 wrong=0
row() {
  local want=$1 module=$2 op=$3 got=undecided t=$SECONDS out
  ran=$((ran + 1)); out=$work/out/$ran-$module; mkdir -p "$out"
  if "$q" compile --target=tlaplus --main "$module" --init init --step step --invariant "$op" \
      --server-endpoint "localhost:$((20000 + RANDOM % 20000))" "$file" > "$out/$module.tla" 2> "$out/compile.err"; then
    printf 'INIT q_init\nNEXT q_step\nINVARIANT q_inv\n' > "$out/$module.cfg"
    (cd "$out" && timeout -k 10 "${LIMIT:-3000}" java "-Xmx${HEAP:-8g}" -XX:+UseParallelGC -cp "$jar" tlc2.TLC \
      -deadlock -workers "${WORKERS:-auto}" -metadir "$out/meta" "$module.tla" > tlc.out 2>&1)
    if grep -q 'No error has been found' "$out/tlc.out"; then got=green
    elif grep -q 'Invariant q_inv is violated' "$out/tlc.out"; then got=red; fi
    rm -rf "$out/meta"
  else tail -c 3000 "$out/compile.err"; fi
  [ "$got" = "$want" ] && echo "right  $module: $got as expected, $op, $((SECONDS - t)) s" ||
    { wrong=$((wrong + 1)); echo "WRONG  $module: $got, expected $want, $op, $((SECONDS - t)) s"; }
  [ -f "$out/tlc.out" ] || return 0
  grep -E '^[0-9,]+ states generated|^The depth of' "$out/tlc.out"
  # A red row shows its whole order, since a wrong reason makes the colour worth nothing.
  if [ "$got" = red ]; then sed -n '/^State 1:/,/states generated/p' "$out/tlc.out" | cut -c1-1500 | sed -n "1,${TRACE:-4000}p"; fi
  if [ "$got" = undecided ]; then tail -n 25 "$out/tlc.out" | cut -c1-600; fi
}

while read -r want module op; do
  [[ $module =~ ${ONLY:-.} ]] && row "$want" "$module" "$op" < /dev/null
done <<< "$rows"
echo "=== $ran rows ran of $(wc -l <<< "$rows"), $wrong wrong"
[ "$ran" -gt 0 ] && [ "$wrong" -eq 0 ]
