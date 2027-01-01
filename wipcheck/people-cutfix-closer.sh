#!/usr/bin/env bash
# people-cutfix-closer.sh: the planted faults of the closer, after its first pauses got shorter
F=(nats-closer-client-name-as-user nats-closer-inquiry-believes-a-name nats-closer-inquiry-cuts nats-closer-inquiry-loses-a-late-answer nats-closer-inquiry-takes-a-part-of-a-list nats-closer-late-answer-cuts-nothing nats-closer-late-answer-finishes nats-closer-level-tag-as-a-label nats-closer-long-pause-at-once nats-closer-one-connection nats-closer-question-for-each-connection nats-closer-short-list-counts nats-closer-silent-server-finishes nats-closer-unfinished-sign-in-cut nats-closer-unnamed-server-ignored nats-closer-younger-cut )
echo "CUTFIX_CLOSER ${#F[@]}"; bash wipcheck/why.sh "${F[@]}"; rc=$?; echo "CUTFIX_CLOSER_EXIT $rc"; exit $rc
