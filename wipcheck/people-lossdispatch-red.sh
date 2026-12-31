#!/usr/bin/env bash
# people-lossdispatch-red.sh: the tests of the notes and of each table's lists
bash wipcheck/people-gotest.sh -run '^(TestEachWayToLoseAProjectWritesItsNote|TestProjectOwnerCommandGivesTheProject)$' ./internal/dispatch/access ./cmd/dispatch
bash wipcheck/people-gotest.sh -run 'TestEveryTable|TestTheReadRoleReadsNoWithheldColumn|TestTheRolesHold|Migration' ./internal/dispatch/store
