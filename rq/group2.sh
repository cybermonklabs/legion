#!/bin/bash
# group2.sh <D|E|F> <name>: every shard of the packages whose tests the change touches, at the head in $D/head
D=/legion/scratch/tmp/rq; export REF=$(cat $D/head)
E=packages/envoy/internal/dispatch; C=packages/envoy/cmd/dispatch
all() { python3 -I $D/labels.py $REF "$@" || exit 9; }
case $1 in
D) L=$(all $E/docs | grep -E ':docs_(test(_shard_[0-9]+)?|untagged_test)$');;
E) L=$(all $E/store | grep -v calibration; for n in 1 2 3 4 5 6 7 8; do echo //$E/store:store_down_files_${n}_test; done; all $E/upkeep;
   all $C | grep -E ':(dispatch_test(_shard_[0-9]+)?|dispatch_memory_test|dispatch_multiprocess_test)$'; echo //$C:dispatch_alone_test; all $C-seed);;
F) L=$(all $E/api/tests/{asks,conversations,documents,rest,routes,search,roundtrips}; all $E/asks
   echo //packages/envoy/loadtest:loadtest_test; echo //packages/envoy/loadtest:loadtest_dispatch_db_test; echo //packages/envoy/scripts:card_questions_launcher_test);;
G) L=$(all $E/{graphcensus,outbox,embedqueue,routes,versions,mergebot,asof,textversions,texttreefill,push,mergewindow,issuetree,inbox/integration,goingrun,deliveryrank/integration,deliveryaudit,decisionread,dashboard,delivery,workflowstore,sidebyside/generate,store/storetest,store/projectowners,store/storetest/issuelistseed} $E/api/tests/{issuestate,checks,delivery,access,issues,issuelists,going,legion,plain,inbox});;
esac
mapfile -t a < <(for l in $L; do printf -- '--bazel\n%s\n' "$l"; done)
echo "ref $REF targets $(( ${#a[@]} / 2 ))"; [ "$3" = list ] && { printf '%s\n' $L; exit; }
exec $D/rt.sh $2 --tail 300 "${a[@]}"
