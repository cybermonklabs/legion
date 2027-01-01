#!/usr/bin/env bash
# people-apply-only.sh: every planted fault applies to this tree
set -uo pipefail
bash packages/envoy/scripts/airlock-mutants.sh --apply-only >/tmp/apply.log 2>&1; rc=$?
echo "APPLIES $(grep -c '^APPLIES' /tmp/apply.log)"; grep -v '^APPLIES' /tmp/apply.log | cut -c1-300 | tail -15; grep -E '(cut-login-refused-by-an-unread-end|cut-login-without-its-pod|role-stores-unread-as-released|role-stores-listener-deletes)' /tmp/apply.log | cut -c1-160; echo "APPLY_EXIT $rc"; exit $rc
