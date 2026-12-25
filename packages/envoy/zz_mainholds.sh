#!/bin/bash
# INFRA-7437 throwaway, never merged: runs main's owner-lock hold harness for the Job rows that hold
# a write to main's hold and 250 ms, prints its ZZMAIN lines on stderr and the figures on stdout as
# SPELLINGJOB_MAIN_HOLDS takes them, writes main's whole answer to the unreadable-block row's two
# planted uploads to /work/out/main-upload-answers.json, which SPELLINGJOB_MAIN_UPLOAD_ANSWERS
# names to the head's rows, and main's answer to the held edit row's two edits through the edits
# route to /work/out/main-edit-answers.json, which SPELLINGJOB_MAIN_EDIT_ANSWERS names to them.
set -o pipefail
cd "$(dirname "$0")" || exit 1
log=$(mktemp)
if ! GOWORK=off go test -count=1 -v -timeout 30m -run '^TestZZMainHold' ./internal/dispatch/docs/ >"$log" 2>&1; then
	cat "$log" >&2
	exit 1
fi
if ! ZZ_UPLOAD=$PWD/internal/dispatch/api/testdata/zz_crafted_upload.md GOWORK=off go test -count=1 -v -timeout 30m -run '^TestZZMainHoldOfTheCommentRowWrites$' ./internal/dispatch/api/ >>"$log" 2>&1; then
	cat "$log" >&2
	exit 1
fi
mkdir -p /work/out || exit 1
if ! ZZ_MAIN_UPLOAD_ANSWERS=/work/out/main-upload-answers.json GOWORK=off go test -count=1 -v -timeout 30m -run '^TestZZMainUploadAnswers$' ./internal/dispatch/docs/ >>"$log" 2>&1; then
	cat "$log" >&2
	exit 1
fi
if ! ZZ_MAIN_EDIT_ANSWERS=/work/out/main-edit-answers.json GOWORK=off go test -count=1 -v -timeout 30m -run '^TestZZMainEditAnswers$' ./internal/dispatch/api/ >>"$log" 2>&1; then
	cat "$log" >&2
	exit 1
fi
grep '^ZZMAIN' "$log" >&2
awk '
/^ZZMAIN decode-cap room_open=false/ { key = "decode-cap/closed" }
/^ZZMAIN decode-cap room_open=true/ { key = "decode-cap/open" }
/^ZZMAIN comment-while-spelling path=room / { key = "comment/room" }
/^ZZMAIN comment-while-spelling path=upload / { key = "comment/upload" }
/^ZZMAIN renderer-12 / { for (i = 1; i <= NF; i++) if ($i ~ /^paragraphs=/) { n = $i; sub(/^paragraphs=/, "", n); key = "renderer-12/" n } }
key != "" {
	for (i = 1; i <= NF; i++) {
		if ($i ~ /^hold_ms=/) {
			sub(/^hold_ms=/, "", $i)
			out = out (out == "" ? "" : ",") key "=" $i
		}
	}
	key = ""
}
END { print out }
' "$log"
