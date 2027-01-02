# wide.sh <1|2> <commit>
P=//packages/envoy/internal/dispatch; a=()
if [ $1 = 1 ]; then L="$P/refs:refs_test $P/docs:docs_test $P/textversions:textversions_test $P/upkeep:upkeep_test $P/embedqueue:embedqueue_test $P/asks:asks_test $P/asks:asks_answer_test"; for d in conversations documents asks issuestate search requests delivery rest; do L="$L $P/api/tests/$d:${d}_test"; done
else L="$P/itemblocks:itemblocks_test $P/doctext:doctext_test $P/text:text_test $P/text/mentions:mentions_test $P/pmdoc:pmdoc_test $P/api/core:core_test $P/api/going:going_test $P/api/issues:issues_test //packages/envoy/cmd/dispatch:openapi_check //packages/envoy/cmd/dispatch:openapi_hooks_check //packages/envoy/cmd/dispatch-seed:dispatch-seed_test //packages/envoy/checks/dead-code:deadcode_test //packages/envoy/checks/dead-code:unused_test //packages/envoy/checks/subject-order:subject_order_test //packages/envoy/checks/subject-order:subject_order_test_files_test //:gazelle_test //:changelog_fragments_test //packages/envoy/cmd/architecture-check:architecture-check_test"; for d in graph routes issues inbox access; do L="$L $P/api/tests/$d:${d}_test"; done; fi
for l in $L; do a+=(--bazel $l); done
$TMPDIR/st/rtq.sh w$1 --ref $2 "${a[@]}"
grep -E '(FAILED|TIMEOUT|NO STATUS|FAILED TO BUILD) ' $TMPDIR/st/w$1.txt | grep '^//' | sort -u | cut -c1-200
grep -hE '^\s*--- FAIL' $TMPDIR/st/w$1.txt | sort -u | cut -c1-200 | head -40
