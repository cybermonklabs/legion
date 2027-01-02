cd /legion/scratch/tmp/impl; export LEGION_REMOTE_TEST_SRC_BUNDLE=off
for i in $(seq 1 30); do [ "$(git -C w-lossj ls-remote origin refs/heads/legion/INFRA-9351.wip-small4-1 | cut -f1)" = "$(git -C w-lossj rev-parse refs/keep/alone2-s4E6)" ] && break; sleep 10; done
e=nats-people-ends-one-read-at-a-time s=nats-people-stop-one-read-at-a-time
bash login-log/mutants.sh s4ends2 $(git -C w-lossj rev-parse refs/keep/alone2-s4E6) $e $e $e $e $s $s $s nats-people-ends-read-alone nats-people-stop-read-alone
