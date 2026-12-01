#!/bin/bash
# Runs TLC checks of the merge-window model with the models pipeline's flags, one after another. For each run it
# prints TLC's progress every 5 minutes, then the result lines, then the whole log gzipped in base64.
# Inputs (environment): PIPE and MODEL (commit SHAs on cybermonklabs/legion), MAIN, MODULE, WORKERS, HEAP,
# BOUND (seconds per run), CHECKS (lines "label|fault|flags").
set -uo pipefail
export DEBIAN_FRONTEND=noninteractive TMPDIR=/scratch/tmp
mkdir -p "$TMPDIR"
stamp() { date -u +%FT%TZ; }
echo "=== SETUP $(stamp) nproc=$(nproc) mem=$(awk '/MemTotal/ {print $2}' /proc/meminfo)kB"
apt-get update -qq >/dev/null && apt-get install -y -qq --no-install-recommends \
  python3 python3-yaml git curl ca-certificates patch procps >/dev/null 2>&1 || { echo "apt failed"; exit 2; }
mkdir -p /scratch/repo && cd /scratch/repo && git init -q
git fetch -q --depth 1 https://github.com/cybermonklabs/legion.git "$PIPE" "$MODEL" || { echo "fetch failed"; exit 2; }
git checkout -q --detach "$PIPE"
git checkout "$MODEL" -- tests/models/merge-window
export MODELS_TOOLS_DIR=/scratch/tools
tools=$(python3 tests/models/models.py tools --java 2>/dev/null) || { echo "tools failed"; exit 2; }
while IFS='=' read -r key value; do
  case "$key" in QUINT|QUINT_HOME|JAVA_HOME|APALACHE_VERSION|QUINT_VERSION) export "$key=$value" ;; esac
done <<< "$tools"
export PATH="$JAVA_HOME/bin:$PATH"
echo "=== TOOLS $(stamp) quint=$QUINT_VERSION apalache=$APALACHE_VERSION java=$("$JAVA_HOME/bin/java" -version 2>&1 | head -1)"
printf '{"workers": %s, "maxHeap": "-Xmx%s"}' "$WORKERS" "$HEAP" > /scratch/tlc-config.json
dir=tests/models/merge-window
result='^(Error:|error:|State [0-9]+:|Model checking|[0-9,]+ states generated|The depth|Finished|Progress|Checking|Implied|Starting\.\.\.|Running |\[|[ ]*❌|Fetching|Downloading|Back to state|Stuttering|Step [0-9]+:|The outcome|.*Ran out|.*heap)'
if [ "${BACKEND:-tlc}" = apalache ]; then
  export JVM_ARGS="-Xmx$HEAP"
  backend=(--backend=apalache)
else
  backend=(--backend=tlc --tlc-config /scratch/tlc-config.json)
fi
while IFS='|' read -r label fault flags; do
  [ -n "$label" ] || continue
  if [ -n "$fault" ]; then
    patch -p1 --batch --forward -s -i "$dir/faults/$fault.patch" || { echo "=== END $label patch failed"; continue; }
  fi
  echo "=== BEGIN $label $(stamp) workers=$WORKERS heap=$HEAP bound=${BOUND}s fault=${fault:-none} flags=$flags"
  start=$(date +%s)
  log=/scratch/$label.log
  # shellcheck disable=SC2086
  (cd "$dir" && exec setsid "$QUINT" verify "${backend[@]}" --apalache-version "$APALACHE_VERSION" \
      --verbosity=3 "$MAIN" --main "$MODULE" $flags) > "$log" 2>&1 &
  pid=$!
  ( sleep "$BOUND"; echo "=== BOUND $label reached $(stamp)"; kill -KILL -- "-$pid" 2>/dev/null ) &
  timer=$!
  ( while sleep 300; do echo "--- $(stamp) $(grep -E '^(Progress|Checking|Finished checking)|^Step|^State [0-9]+: Checking|I@' "$log" | tail -1 | cut -c1-200)"; done ) &
  ticker=$!
  wait "$pid"; code=$?
  kill "$timer" "$ticker" 2>/dev/null
  wait "$timer" "$ticker" 2>/dev/null
  echo "=== END $label exit=$code seconds=$(( $(date +%s) - start )) $(stamp) disk=$(df -h /scratch | awk 'NR==2 {print $3"/"$2}')"
  grep -E "$result" "$log" | cut -c1-300
  echo "=== LOG $label gzip-base64 $(wc -c < "$log") bytes"
  gzip -9c "$log" | base64 -w0; echo
  echo "=== ENDLOG $label"
  rm -rf "$dir/_apalache-out" "$TMPDIR"/quint-tlc-* "$log" 2>/dev/null
  if [ -n "$fault" ]; then git checkout -q "$MODEL" -- "$dir/merge_window.qnt"; fi
done <<< "$CHECKS"
echo "=== DONE $(stamp)"
