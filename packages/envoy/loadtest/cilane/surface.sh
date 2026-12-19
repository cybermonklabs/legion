#!/usr/bin/env bash
# surface.sh <set.json>: the CI lane's real surface for one set (sets/, README.md). The listener
# under test (HEAD_ROOT), on a three-server nats-server 2.15.4 hub admitted through the auth
# callout, takes the set's bodies, each once and then each again as GitHub's redelivery, and the
# real envoy-infra topology applies and checks the topology on the stream it made; the base's
# listener and envoy-infra (BASE_ROOT, the Job's --second-ref) are the controls. The set's
# surface.parts name the parts that run; they run in PARTS' order, each part_<name> of parts.sh.
# Each verdict is one "CHECK <set>-<name>: PASS|FAIL|UNKNOWN" line; it exits with the count of
# failed checks.
source "$(dirname "$0")/common.sh"
source "$(dirname "$0")/parts.sh"
[ $# = 1 ] && [ -f "$1" ] || {
  echo "usage: surface.sh <set.json>" >&2
  exit 64
}

# PARTS: name | the surface keys of the set file it reads | the builds it needs beyond the head's
# listener (infra: envoy-infra of the head and, with base, of the base; base: the base's listener;
# base-callout: hub-base, a callout that grants the base's natsgrant) | the hub it runs on (a: the
# one hub and listener under test the parts marked a share; own: one it starts itself; none).
PARTS=(
  "list|ci_events_max_bytes file_store_rise ci_events_consumers|infra base|none"
  "lane-on|ci_events_max_bytes ci_events_consumers||a"
  "topology||infra|a"
  "deliveries|lane_kinds lane_subjects github_lane_payload_kinds||a"
  "failed-publish|fail_body|infra|a"
  "fresh-mode||infra base|a"
  "order-control|order_control||own"
  "base-control|base_lane_kinds|base|own"
  "raise|raise.base_max_bytes raise.head_max_bytes raise.head_log raise.base_log|infra base base-callout|own"
)

SETFILE=$(realpath "$1")
SET=$(jq -r .name "$SETFILE")
refuse() {
  echo "surface.sh: $SETFILE $*" >&2
  exit 64
}
jq -e '.surface.parts | type == "array" and length > 0' "$SETFILE" > /dev/null || refuse "names no surface.parts: a set with no part would judge nothing"
mapfile -t WANTED < <(jq -r '.surface.parts[]' "$SETFILE")
mapfile -t LANE_KINDS < <(jq -r '.surface.lane_kinds[]?' "$SETFILE")
KINDS=$(IFS=,; echo "${LANE_KINDS[*]}")
wanted() {
  local w
  for w in "${WANTED[@]}"; do [ "$w" = "$1" ] && return 0; done
  return 1
}
known=" "
for row in "${PARTS[@]}"; do known+="${row%%|*} "; done
for w in "${WANTED[@]}"; do
  case $known in *" $w "*) ;; *) refuse "names part $w, which is none of surface.sh's:$known" ;; esac
done

# The parts to run, in table order, each with the keys it reads checked and its builds asked for.
RUN=()
for row in "${PARTS[@]}"; do
  IFS='|' read -r name keys builds hub <<< "$row"
  wanted "$name" || continue
  for key in $keys; do
    jq -e ".surface.$key | . != null and . != \"\" and . != [] and . != {}" "$SETFILE" > /dev/null || refuse "runs part $name and names no surface.$key"
  done
  case " $builds " in *" infra "*) WITH_INFRA=1 ;; esac
  case " $builds " in *" base "*) WITH_BASE=1 ;; esac
  case " $builds " in *" base-callout "*) WITH_BASE_CALLOUT=1 ;; esac
  RUN+=("$name|$hub")
done
if wanted deliveries; then
  for kind in "${LANE_KINDS[@]}"; do
    jq -e --arg k "$kind" '.surface.lane_subjects[$k] | type == "string"' "$SETFILE" > /dev/null || refuse "names lane kind $kind and no surface.lane_subjects.$kind"
  done
fi

log "==== SETUP: set $SET, parts ${WANTED[*]}"
own_outputs "$SET" || exit 64
fetch_tools || exit 70
build_all || exit 70
"$BIN/hub" bodies -fixtures "$FIX" -set "$SETFILE" -out "$DATA/bodies" || exit 70
if wanted failed-publish; then
  mkdir -p "$DATA/fail" && cp "$DATA/bodies/$(jq -r '.surface.fail_body' "$SETFILE").json" "$DATA/fail/" || exit 70
fi
ls -l "$DATA/bodies"

# HUB_A: down, up, or failed (its setup was reported, and the parts on hub a are skipped).
HUB_A=down
for entry in "${RUN[@]}"; do
  name=${entry%%|*}
  hub=${entry##*|}
  if [ "$hub" = a ]; then
    if [ "$HUB_A" = down ]; then
      if hub_a_start; then HUB_A=up; else HUB_A=failed; fi
    fi
    [ "$HUB_A" = up ] || continue
  elif [ "$HUB_A" = up ]; then
    hub_a_stop
    HUB_A=down
  fi
  "part_${name//-/_}"
done
[ "$HUB_A" = up ] && hub_a_stop
finish
