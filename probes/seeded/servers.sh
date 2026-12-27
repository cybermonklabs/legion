# At the final head: the tests of the changed servers that a pull request's ci leaves out for their size.
flags=(--config=ci --remote_download_outputs=toplevel --noshow_progress --jobs=8 --local_resources=cpu=4 --local_resources=memory=7992)
d=//packages/envoy/cmd/dispatch
start=$(date +%s) code=0
bz 7200 test "${flags[@]}" --keep_going "$d:dispatch_merge_bot_runtime_test" "$d:dispatch_twobuild_same_test" "$d:dispatch_checkout_builds_test" > "$out/servers.log" 2>&1 || code=$?
say "servers: exit $code in $(($(date +%s) - start)) s: $(grep -E 'processes:|Executed [0-9]+ out' "$out/servers.log" | tr '\n' ' ')"
grep -E '^//|^--- FAIL' "$out/servers.log" | grep -E 'PASSED|FAILED|TIMEOUT|FAIL' | tr -s ' ' | while IFS= read -r line; do say "$line"; done
