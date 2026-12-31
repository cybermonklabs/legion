#!/usr/bin/env bash
# people-final813n-faults.sh closer|answers: the planted faults of the closer, or those of the answers that both sides of the join change and those that the join brings anew
case $1 in
closer) mapfile -t F < <(ls packages/envoy/internal/cipher/closer/testdata/mutants | sed 's/\.patch$//') ;;
answers) F=(nats-people-list-body-is-unbounded nats-people-list-question-is-get nats-people-redirect-followed nats-people-list-empty-answer-counts nats-people-list-lock-is-outage
  nats-callout-reads-a-bad-request-as-an-outage nats-callout-reads-a-forged-token nats-callout-reads-an-unread-binding-as-ok nats-callout-reads-an-unread-claim-of-another-readers-token-as-ok nats-callout-takes-a-token-bound-to-others
  nats-introspection-emits-eight nats-people-answer-names-nobody-for-the-hold nats-people-hold-person-is-told-over-http nats-session-path-first-side-counts-from-the-signing-keys nats-session-path-first-side-for-another-listeners-token nats-session-path-first-side-spares-a-listeners-token
  nats-session-path-asked-before-the-name-is-claimed nats-session-path-number-missing-in-a-check-as-zero nats-session-path-registration-of-the-whole-machine nats-session-path-registration-of-the-whole-pod nats-session-path-renewal-names-no-path) ;;
*) exit 2 ;;
esac
echo "N_FAULTS ${#F[@]} $1"; bash wipcheck/why.sh "${F[@]}"; rc=$?; echo "N_FAULTS_EXIT $rc"; exit $rc
