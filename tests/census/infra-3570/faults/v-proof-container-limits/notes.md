1 split: 1.1 is the six image reads (host-records-pod-kind.sh), 1.2 is the cleanup container (first-message-pod-kind.sh); each is its own original command with its own failing assertion.
2 split: 2.1 CPU limit, 2.2 memory limit, 2.3 shared-memory limit, 2.4 the tmpfs memory mount, 2.5 the 1039-connection setting, each omitted separately.
2.1 other_test: TestAValidStartPassesEveryCheckAndTheRemovalTakesTheFinalEvidence proves with the Docker stand-in that an omitted skew Postgres limit fails the start; the map's //scripts:daemon_dispatch_skew_docker_test label no longer exists, the stand-in moved into the skewpostgres Go package.
2.2 other_test: as 2.1, for the memory limit.
2.3 other_test: as 2.1, for the shared-memory limit.
2.4 existing_case: the no_mount case of TestEachWrongDockerRecordFailsTheStartAndRemovesTheContainer makes the stand-in record no memory mount, and the start is refused.
2.5 existing_case: daemon-dispatch-skew.test.sh plants a driver copy that starts Postgres with max_connections=100 in place of 1039 and checks that the six-server-settings check fails on it; an omitted setting fails the same check, so no second product change was written.
3 mutant: the driver puts the generated password in psql's connection URL argument; the argv check of every case that starts Postgres fails, PGPASSWORD is still set.
4 existing_case: the Memory case of TestEachWrongDockerRecordFailsTheStartAndRemovesTheContainer makes the stand-in record 4294967296, twice the required 2147483648, and the start is refused.
5 existing_case: the omitted-read part of host-records-pod-kind.test.sh plants a preflight that drops one read, and the preflight is refused.
6 mutant: the cleanup moves the run's own credential file postgres.env out of the scratch directory before it removes that directory; every case that wrote the file fails the scratch check.
7 existing_case: the wrong-image part of host-records-pod-kind.test.sh supplies an image from another commit, and the preflight refuses it before any read.
runs: daemon-dispatch-skew.test.sh was run as a whole (it has no parts) with a real /bin/bash, TEST_SRCDIR and SKEW_TEST_TEST2JSON naming a local test2json, and a fresh TMPDIR; the shell-harness rows name the failing check in the subtests column, spaces as underscores.
