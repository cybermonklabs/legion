cd /legion/scratch/tmp/rev14615r5/mut/src/packages/envoy/internal/session; export GOMEMLIMIT=4GiB GOMAXPROCS=4 ENVOY_EXPIRY_ORDER_STATES=9000000
i=0; while read -r row; do for m in nowaits; do i=$((i+1)); timeout 200 /legion/scratch/tmp/rev14615r5/mut/$m.test -test.parallel 1 -test.run "TestNoOrderOfEventsLeavesALossUntold/^$row\$" -test.v > /legion/scratch/tmp/rev14615r5/mut/w-$i.log 2>&1; echo "$m | $row | $(grep -oE 'WHOLE, [0-9]+ states|after [0-9]+ states, [^:]{0,150}|panic.*|no tests to run' /legion/scratch/tmp/rev14615r5/mut/w-$i.log | head -1)"; done; done <<'R'
two_sets_of_access
another_session's_mail_between
the_listener_restarts,_one_message_at_a_time
the_session_stops
a_restart_and_a_stop
answers_beside_the_judgement's_write,_behind_an_open_set
the_relay_restarts_beside_its_judgement,_one_message_at_a_time
the_walk's_clock_runs_ahead,_one_message_at_a_time
three_messages,_one_at_a_time
R
