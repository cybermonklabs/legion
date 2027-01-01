#!/usr/bin/env bash
# people-sess3-live.sh: vet, then the live tests of the sessions on both sets
set -uo pipefail; export GOMAXPROCS=12
go -C packages/envoy vet ./cmd/cipherd ./internal/cipher/config ./internal/cipher/natscallout 2>&1 | grep -v downloading | head -30
bash wipcheck/people-sets-live.sh '^(TestEachSetLetsInItsOwnPaths|TestWithoutTheListTodaysServersLetInBoth|TestASessionThatWasInIsRefusedOnceTheListChanges|TestARefusalByTheListStoresNothing|TestAProgramTooOldForNativeStillRegisters|TestASessionThatMovesSignsInOnTheOtherSet)$'
