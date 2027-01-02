# run in packages/envoy on a build machine: vets, the comparison with the form of #22566, and both whole packages
go vet -tags testhooks ./internal/dispatch/docs ./internal/dispatch/pmdoc; echo "vet tagged $?"; go vet ./internal/dispatch/docs ./internal/dispatch/pmdoc; echo "vet plain $?"
cp ../../scratch/notes/zz_pr_form.go.txt internal/dispatch/pmdoc/zz_pr_form.go; cp ../../scratch/notes/zz_pr_form_test.go.txt internal/dispatch/docs/zz_pr_form_test.go
go test -tags testhooks -count=1 -v -run TestZZ ./internal/dispatch/docs 2>&1 | grep -aE "^ *---|^(ok|FAIL|panic)|seed|compared|undefined|zz_" | cut -c1-3000 | head -60
rm internal/dispatch/pmdoc/zz_pr_form.go internal/dispatch/docs/zz_pr_form_test.go
go test -tags testhooks -count=1 -v -timeout 60m ./internal/dispatch/pmdoc ./internal/dispatch/docs > /tmp/all.log 2>&1; echo "all exit $?"
grep -aE "^ *--- FAIL|^(ok|FAIL|panic)" /tmp/all.log | cut -c1-300 | head -60
grep -aE "(kept_places|edit_places|edits|kept_places_cost_hooks|batch_cost_hooks|batch_generated|batch_table_read_back)_test.go:[0-9]+:" /tmp/all.log | grep -v "storetest\|RESULT orphaned" | cut -c1-700 | head -150
echo "tests of more than 10 s:"; grep -aE "^--- PASS: .*\([1-9][0-9]+\.[0-9]+s\)" /tmp/all.log | sed 's/.*PASS: //' | grep -E "Places|Words|RowsAndChildren|Batch|Item" | head -40
