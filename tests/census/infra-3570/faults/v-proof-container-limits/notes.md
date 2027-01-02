1 split: 1.1 is the six image reads (host-records-pod-kind.sh), 1.2 is the cleanup container (first-message-pod-kind.sh); each is its own original command with its own failing assertion.
2 split: 2.1 CPU limit, 2.2 memory limit, 2.3 shared-memory limit, 2.4 the tmpfs memory mount, 2.5 the 1039-connection setting, each omitted separately.
2.1 other_test: TestAValidStartPassesEveryCheckAndTheRemovalTakesTheFinalEvidence proves with the Docker stand-in that an omitted skew Postgres limit fails the start; the map's //scripts:daemon_dispatch_skew_docker_test label no longer exists, the stand-in moved into the skewpostgres Go package.
2.2 other_test: as 2.1, for the memory limit.
2.3 other_test: as 2.1, for the shared-memory limit.
2.4 existing_case: the no_mount case of TestEachWrongDockerRecordFailsTheStartAndRemovesTheContainer makes the stand-in record no memory mount, and the start is refused.
2.5 open: the connection setting is passed by daemon-dispatch-skew.sh and checked by daemon-dispatch-skew.test.sh; that test did not finish in this pod (a run hung at a stand-in stat call and was stopped), so no red or green run exists.
3 open: the password-in-an-argument check is in daemon-dispatch-skew.test.sh; not run here for the reason given in 2.5. TestTheStartRefusesThePasswordInAnArgument in the skewpostgres package is a candidate existing case, not yet run.
4 existing_case: the Memory case of TestEachWrongDockerRecordFailsTheStartAndRemovesTheContainer makes the stand-in record 4294967296, twice the required 2147483648, and the start is refused.
5 existing_case: the omitted-read part of host-records-pod-kind.test.sh plants a preflight that drops one read, and the preflight is refused.
6 open: the scratch-file cleanup check is in daemon-dispatch-skew.test.sh; not run here for the reason given in 2.5.
7 existing_case: the wrong-image part of host-records-pod-kind.test.sh supplies an image from another commit, and the preflight refuses it before any read.
