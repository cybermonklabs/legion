cd packages/envoy || exit 1
pair=internal/dispatch/agentstream/pair.go
steps=internal/dispatch/api/issues/steps.go
pages=internal/dispatch/api/tests/conversations
cp $pair /tmp/pair.new
cp $steps /tmp/steps.new
new=TestStepsLinksALiveAgentBehindManySessionsThatNobodyServes

play() {
  echo "=== $1"
  shift
  go test -tags testhooks -count=1 -v "$@" > /tmp/play.txt 2>&1
  echo "exit $?"
  grep -aE '^ *--- |^ok|^FAIL|^panic|\.go:[0-9]+:|USE ' /tmp/play.txt | cut -c1-600
}

cp zz_lv/zz_use_test.go.txt $pages/zz_use_test.go
play "both repairs: how each question ends" -timeout 80s -run '^TestZZEnded$' ./$pages
rm $pages/zz_use_test.go
play "both repairs: the new test" -timeout 80s -run "^$new\$" ./$pages
cp zz_lv/pair.go.txt $pair
cp zz_lv/steps.go.txt $steps
play "neither repair: the new test" -timeout 80s -run "^$new\$" ./$pages
play "neither repair: the pair's silent set" -timeout 80s -run '^TestASetWhoseServerIsSilentHoldsNoCallOnTheOther$' ./internal/dispatch/agentstream
cp /tmp/steps.new $steps
play "the repair of steps.go alone: the new test" -timeout 80s -run "^$new\$" ./$pages
cp /tmp/pair.new $pair
cp zz_lv/steps.go.txt $steps
play "the repair of pair.go alone: the new test" -timeout 80s -run "^$new\$" ./$pages
cp zz_lv/zz_use_test.go.txt $pages/zz_use_test.go
cp zz_lv/pair.go.txt $pair
play "neither repair: the page in use" -timeout 240s -run '^TestZZUseTheStepsPage$' ./$pages
cp /tmp/pair.new $pair
cp /tmp/steps.new $steps
play "both repairs: the page in use" -timeout 240s -run '^TestZZUseTheStepsPage$' ./$pages
echo "LV-DONE"
