#!/usr/bin/env bash
set -o pipefail
git apply  "$RT_INPUTS/old-behavior.patch" && git apply  --numstat -z "$RT_INPUTS/old-behavior.patch" | cut -z -f3 | git add -f --pathspec-from-file=- --pathspec-file-nul && tree=$(git write-tree) && echo "TREE $tree" && test "$tree" = fc9457875a10f05c973c620934dcd6bc5c30fefb || exit 92
(cd packages/envoy && go test -v -count=1 -run '^TestAV2ProjectArtifactListAfterACursorSkipsNoRowADeletionMoves$' ./internal/dispatch/api); echo API_CONTROL=$?
git apply  "$RT_INPUTS/corrected.patch" && git apply  --numstat -z "$RT_INPUTS/corrected.patch" | cut -z -f3 | git add -f --pathspec-from-file=- --pathspec-file-nul && tree=$(git write-tree) && echo "TREE $tree" && test "$tree" = c951ef6016731613c2afd7371061aa51a758a49e || exit 92
cd packages/envoy || exit 90
go test -v -count=1 -run '^TestAV2(ProjectArtifactList|ArtifactListsThatTakeNoCursor)|^TestAnAgentCredentialReadsAPrivateProjectsDocumentWhereItsListCoversIt$|^TestTheProjectReferenceFilter' ./internal/dispatch/api && go run ./cmd/dispatch openapi --check
