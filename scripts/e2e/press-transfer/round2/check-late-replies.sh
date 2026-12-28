#!/usr/bin/env bash
set -euo pipefail
out=${1:?artifact directory}
arm=${2:?prior-red or chromium}
config="$out/late-replies-check.json"
report="$out/$arm.json"
expected=passed
if [[ $arm == prior-red ]]; then
  expected=failed
elif [[ $arm != chromium ]]; then
  exit 64
fi

jq -ce --arg arm "$arm" --arg expected "$expected" --slurpfile settings "$config" '
  $settings[0] as $check |
  def need($ok; $why): if $ok then . else error($why) end;
  need((.errors | length) == 0; "Playwright reported an error outside the test case") |
  need(.stats.skipped == 0 and .stats.flaky == 0; "skipped or flaky selected cases") |
  need(if $arm == "prior-red" then .stats.unexpected == 1 and .stats.expected == 0
       else .stats.unexpected == 0 and .stats.expected == $check.chromium_count end;
       "wrong Playwright result population") |
  [.. | objects | select(has("tests") and has("title"))] |
  need(if $arm == "prior-red" then (map(.tests | length) | add) == 1 else true end;
       "the predecessor arm ran more than the one selected case") |
  map(select(.title == $check.title and (.file | split("/")[-1]) == "margin.e2e.ts")) |
  need(length == 1; "UNKNOWN the exact margin case is missing or duplicated") |
  .[0].tests |
  need(length == 1 and .[0].projectName == "chromium"; "the case did not register once in Chromium") |
  .[0].results |
  need(length == 1 and .[0].retry == 0 and .[0].status == $expected;
       "the chosen case did not give the required outcome on its first attempt") |
  .[0] |
  need(if $expected == "failed" then ((.error.message // "") | contains($check.release_assertion))
       else true end; "predecessor failed before the intended same-target release assertion") |
  [.attachments[] | select(.name == $check.attachment and .contentType == "application/json")] |
  need(length == 1; "expected exactly one measured late-replies attachment") |
  .[0].body | @base64d | fromjson
' "$report" > "$out/$arm.late-replies-raw.json"

normalize=$(jq -er .normalization "$config")
jq -c "$normalize" "$out/$arm.late-replies-raw.json" > "$out/$arm.late-replies-measurements.jsonl"
jq -sce --arg expected "$expected" '
  def need($ok; $why): if $ok then . else error($why) end;
  need(length == 1; "one attachment must produce one normalized measurement") |
  .[0] |
  need((.reply_read | test("^http://127\\.0\\.0\\.1:[0-9]+/api/v1/asks/[a-f0-9-]{36}(\\?|$)"));
       "the completed read must be the isolated ask details request") |
  need(all([.origin_before_ask, .origin_after_ask, .origin_after_replies][]; type == "number" and isfinite);
       "missing measured origin before asks, after the ask, or after its replies") |
  . + {first_shift_px: (.origin_after_ask - .origin_before_ask),
       second_shift_px: (.origin_after_replies - .origin_after_ask)} |
  need(.first_shift_px > 80 and .second_shift_px > 80 and .ask_growth_px > 80;
       "missing measured movement after ask arrival and reply arrival") |
  need(.scroll_before == .scroll_after_ask and .scroll_after_ask == .scroll_after_replies;
       "the measured margin or window scroll offset changed during the press") |
  need(.hit_before == true and .hit_after_ask == true; "the press must first keep its target through ask arrival") |
  need(if $expected == "passed" and .focused_before == true
       then .focused_after_ask == true and .focused_after_replies == true else true end;
       "the focused toggle lost focus while pressed") |
  need(.closed_before_release == true; "the comment was not witnessed closed before release") |
  need(.held_target == ($expected == "passed"); "the pre-release hit target does not support the recorded result")
' "$out/$arm.late-replies-measurements.jsonl" | tee "$out/$arm.late-replies-verified.json"
