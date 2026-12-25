#!/usr/bin/env bash
# Round 5a's whole check, run at the repository root in a builds Job (or any machine with bash, curl, git and python3):
# the pinned Quint 0.35.0 and its Rust evaluator 0.8.0, each held to the digest of .github/ci-tools.yaml; the
# typechecks; the scripted runs (round 4's 73, the cap-2 run, round 4b's carried runs and round 5a's 18); the focused
# starts (each checked against its scripted run's state) and their simulations; the global witness run and the
# coverage gate; each planted fault and control in a patched tree (its scripted run, then the simulator at rising
# bounds); the variant with no id record for role copies; the expected violation; and the passing runs at caps 1 and 2.
# Independent runs go in parallel, JOBS at a time. Summary lines go to $OUT/summary.txt and standard output; every
# quint output to $OUT/logs/<label>.out; at the end the evidence goes to standard output as a base64 tar between two
# marker lines, so the Job's log carries it.
# Usage: OUT=<dir> JOBS=<n> tests/models/mark-protocol-r5/tools/r5a-job.sh [stage...]   (stages: all by default)
set -u
M=tests/models/mark-protocol-r5
T=$M/tools
OUT=${OUT:-$PWD/r5a-out}
JOBS=${JOBS:-6}
mkdir -p "$OUT/logs" "$OUT/itf" "$OUT/traces" "$OUT/trees" "$OUT/quint"
summary=$OUT/summary.txt
say() { printf '%s\n' "$*" | tee -a "$summary"; }
command -v python3 >/dev/null || { say "r5a-job: no python3"; exit 2; }

# ----- the pinned tools -----
Q=$OUT/quint/quint-linux-amd64
export QUINT_HOME=$OUT/quint/home
if [[ ! -x $Q ]]; then
  curl -fsSL --retry 3 -o "$Q" https://github.com/quint-co/quint/releases/download/v0.35.0/quint-linux-amd64 || exit 3
  echo "97168714b661bda7383383f1104e1482d2fc5bda245ac8f49d292c17464c0b39  $Q" | sha256sum -c - || exit 3
  chmod 0755 "$Q"
  curl -fsSL --retry 3 -o "$OUT/quint/ev.tar.gz" \
    'https://github.com/quint-co/quint/releases/download/evaluator%2Fv0.8.0/quint_evaluator-x86_64-unknown-linux-gnu.tar.gz' || exit 3
  echo "774020b648a887f511d040fd564a8223c62a996b80f8dc50ea24d8630235be51  $OUT/quint/ev.tar.gz" | sha256sum -c - || exit 3
  mkdir -p "$QUINT_HOME/rust-evaluator-v0.8.0" && tar -xzf "$OUT/quint/ev.tar.gz" -C "$QUINT_HOME/rust-evaluator-v0.8.0"
fi
say "r5a-job: quint $("$Q" --version) at $(git rev-parse HEAD 2>/dev/null), nproc $(nproc), jobs $JOBS"

# q <label> <dir> <quint arguments...>: one quint process in <dir>, its output to logs/<label>.out.
q() {
  local label=$1 dir=$2 start status
  shift 2
  start=$(date +%s)
  (cd "$dir" && "$Q" "$@") >"$OUT/logs/$label.out" 2>&1
  status=$?
  printf '%s\t%s\texit=%d\t%ds\tquint %s\n' "$(date -u +%FT%TZ)" "$label" "$status" "$(($(date +%s) - start))" "$*" \
    >>"$OUT/logs/commands.tsv"
  return "$status"
}
res() { grep -o -E '\[ok\][^.]*|\[violation\][^.]*|❌ [A-Za-z]+|[0-9]+ passing|[0-9]+ failing|QNT[0-9]+' "$OUT/logs/$1.out" | sort -u | tr '\n' ' '; }
pool() { while (($(jobs -rp | wc -l) >= JOBS)); do wait -n; done; }
mapfile -t INV < <(python3 "$T/lists5a.py" invariants)
mapfile -t WIT < <(python3 "$T/lists5a.py" witnesses)
# sim <label> <dir> <main> <seed> <samples> <steps> [invariant...]: with every hold invariant unless named.
sim() {
  local label=$1 dir=$2 main=$3 seed=$4 samples=$5 steps=$6 status
  shift 6
  local inv=("${INV[@]}")
  (($# > 0)) && inv=("$@")
  q "$label" "$dir" run mark_protocol.qnt --main "$main" --invariants "${inv[@]}" --max-samples "$samples" --max-steps "$steps" \
    --seed "$seed" --out-itf "$OUT/traces/$label.itf.json"
  status=$?
  [[ $status -eq 0 ]] && rm -f "$OUT/traces/$label.itf.json"
  return "$status"
}
stages=("$@")
((${#stages[@]} == 0)) && stages=(tests focus witnesses faults variant violation passing)
want() { printf '%s\n' "${stages[@]}" | grep -qx "$1"; }

# ----- typechecks and scripted runs -----
if want tests; then
  for f in mark_protocol.qnt mark_protocol_test.qnt mark_protocol_cap2_test.qnt mark_protocol_r4b_test.qnt mark_protocol_r5a_test.qnt; do
    pool
    (q "tc-${f%.qnt}" "$M" typecheck "$f"; say "typecheck $f exit=$?") &
  done
  wait
  (q test-r4 "$M" test mark_protocol_test.qnt --main mark_protocol_test --max-samples 1 --seed 0x51a7; say "test-r4 exit=$? $(res test-r4)") &
  (q test-cap2 "$M" test mark_protocol_cap2_test.qnt --main mark_protocol_cap2_test --max-samples 1 --seed 0x51a7; say "test-cap2 exit=$? $(res test-cap2)") &
  (q test-r4b "$M" test mark_protocol_r4b_test.qnt --main mark_protocol_r4b_test --match '(Test|Assertion)$' --max-samples 1 \
    --seed 0x51a7 --out-itf "$OUT/itf/{test}.itf.json"; say "test-r4b exit=$? $(res test-r4b)") &
  (q test-r5a "$M" test mark_protocol_r5a_test.qnt --main mark_protocol_r5a_test --max-samples 1 --seed 0x51a7 \
    --out-itf "$OUT/itf/{test}.itf.json"; say "test-r5a exit=$? $(res test-r5a)") &
  wait
fi

# ----- focused starts -----
if want focus; then
  python3 "$T/mkfocus5a.py" "$OUT/itf" >"$OUT/logs/mkfocus5a.out" 2>&1 || { say "mkfocus5a failed"; cat "$OUT/logs/mkfocus5a.out"; }
  q tc-focus "$M" typecheck mark_protocol_r5a_focus.qnt; say "typecheck mark_protocol_r5a_focus.qnt exit=$?"
  mapfile -t INITS < <(python3 -c 'import json,sys; print("\n".join(json.load(open(sys.argv[1]))))' "$OUT/itf/focus-starts.json")
  seed=11
  for init in "${INITS[@]}"; do
    pool
    (
      q "start-$init" "$M" run mark_protocol_r5a_focus.qnt --main mark_protocol_r5a_focus --init "$init" --max-samples 1 \
        --max-steps 0 --seed 1 --out-itf "$OUT/itf/start-$init.itf.json"
      say "start $init exit=$? $(python3 "$T/samestate5a.py" "$OUT/itf" "$init")"
      q "r5a-focus-$init" "$M" run mark_protocol_r5a_focus.qnt --main mark_protocol_r5a_focus --init "$init" \
        --invariants "${INV[@]}" --witnesses "${WIT[@]}" --max-samples 1000 --max-steps 60 --seed "$seed" \
        --out-itf "$OUT/traces/r5a-focus-$init.itf.json"
      st=$?
      [[ $st -eq 0 ]] && rm -f "$OUT/traces/r5a-focus-$init.itf.json"
      say "focus $init seed=$seed exit=$st $(res "r5a-focus-$init")"
    ) &
    seed=$((seed + 1))
  done
  wait
fi

# ----- the global witness run and the coverage gate -----
if want witnesses; then
  q r5a-witnesses-c1 "$M" run mark_protocol.qnt --main mark_protocol_c1 --max-samples 1000 --max-steps 100 --seed 7 \
    --witnesses "${WIT[@]}"
  say "r5a-witnesses-c1 exit=$? $(res r5a-witnesses-c1)"
  python3 "$T/gate5a.py" "$OUT" >"$OUT/gate.md" 2>&1
  say "$(tail -1 "$OUT/gate.md")"
fi

# ----- faults and controls: name|scripted run|base patch -----
FAULTS=(
  "store-outside-gate|gateBlocksSecondCopyTest|"
  "store-outside-gate-no-id-record|gateBlocksSecondCopyTest|variants/no-copy-id-record.patch"
  "refusal-close-owed-stale-revision|refusalCloseOwedRaceTest|"
  "purge-before-window|purgeWindowTest|"
  "owed-close-rewrites-outcome||"
  "purge-on-certified-read|concurrentPurgeTest|"
  "serve-before-m46-after-marks-repair|marksRepairAfterEndTest|"
  "serve-without-reconcile-after-mailboxes-repair|mailboxesRepairAcceptingTest|"
  "v13-no-o-record-ignores-gate|f1NoORecordAdoptsGateTest|"
)
if want faults; then
  for row in "${FAULTS[@]}"; do
    IFS='|' read -r name run base <<<"$row"
    pool
    (
      patches=()
      [[ -n $base ]] && patches+=("$M/$base")
      fp=$M/faults/${name%-no-id-record}.patch
      patches+=("$fp")
      tree=$OUT/trees/$name
      rm -rf "$tree" && mkdir -p "$tree/tests/models" && cp -r "$M" "$tree/tests/models/"
      ok=yes
      for p in "${patches[@]}"; do git -C "$tree" init -q 2>/dev/null; (cd "$tree" && git apply "$OLDPWD/$p") || ok=no; done
      [[ $ok == yes ]] || { say "fault $name: patch does not apply"; exit 0; }
      md=$tree/$M
      q "tc-fault-$name" "$md" typecheck mark_protocol.qnt; say "typecheck fault $name exit=$?"
      if [[ -n $run ]]; then
        q "scripted-$name" "$md" test mark_protocol_r5a_test.qnt --main mark_protocol_r5a_test --match "^$run\$" --max-samples 1 \
          --seed 0x51a7 --verbosity 3
        say "scripted $name: --match $run exit=$? $(res "scripted-$name")"
      fi
      caught=no
      for a in "7 500 40" "8 1000 70" "9 1000 100"; do
        read -r seed samples steps <<<"$a"
        sim "fault-$name" "$md" mark_protocol_c1 "$seed" "$samples" "$steps"
        st=$?
        v=$(grep -o -E '❌ [A-Za-z]+' "$OUT/logs/fault-$name.out" | sed 's/❌ //' | sort -u | tr '\n' ' ')
        if [[ $st -ne 0 && -n $v ]]; then
          caught=yes
          say "fault $name: caught, ${v}violated (seed $seed, samples $samples, steps $steps)"
          break
        fi
        say "fault $name: not found at seed $seed samples $samples steps $steps (exit $st)"
      done
      [[ $caught == no ]] && say "fault $name: NOT CAUGHT by simulation"
      rm -rf "$tree"
    ) &
  done
  wait
fi

# ----- the variant, the expected violation and the passing runs -----
if want variant; then
  (
    tree=$OUT/trees/variant && rm -rf "$tree" && mkdir -p "$tree/tests/models" && cp -r "$M" "$tree/tests/models/"
    git -C "$tree" init -q && (cd "$tree" && git apply "$OLDPWD/$M/variants/no-copy-id-record.patch")
    md=$tree/$M
    q variant-scripted "$md" test mark_protocol_r5a_test.qnt --main mark_protocol_r5a_test --max-samples 1 --seed 0x51a7
    say "variant-scripted exit=$? $(res variant-scripted)"
    sim variant-c1-seed5 "$md" mark_protocol_c1 5 1000 100; say "variant-c1-seed5 exit=$? $(res variant-c1-seed5)"
    rm -rf "$tree"
  ) &
fi
if want violation; then
  pool
  (sim violate-noCharge "$M" mark_protocol_c1 1 1000 60 noChargeWithoutMessage; say "violate-noCharge exit=$? $(res violate-noCharge)") &
fi
if want passing; then
  for row in "pass-c1-seed1 mark_protocol_c1 1 1000 100" "pass-c1-seed2 mark_protocol_c1 2 1000 100" \
    "pass-c1-seed3 mark_protocol_c1 3 2000 60" "pass-c2-seed4 mark_protocol_c2 4 1000 100"; do
    read -r label main seed samples steps <<<"$row"
    pool
    (sim "$label" "$M" "$main" "$seed" "$samples" "$steps"; say "$label exit=$? $(res "$label")") &
  done
fi
wait
say "r5a-job: done"

# ----- the evidence, into the log -----
rm -rf "$OUT/trees" "$OUT/quint/ev.tar.gz"
cp "$M/mark_protocol_r5a_focus.qnt" "$OUT/" 2>/dev/null
echo "=====BEGIN-EVIDENCE====="
tar -C "$OUT" --exclude=quint -czf - . | base64 -w 0
echo
echo "=====END-EVIDENCE====="
