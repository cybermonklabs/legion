rm -f zz-loop.sh
cd packages/envoy
run() { n=$1; par=$2; shift 2; echo "== $n"; go test -count=1 -json -tags testhooks -timeout 40m -parallel $par "$@" > /tmp/$n.json 2>/tmp/$n.err; echo "exit $?"; python3 - /tmp/$n.json <<'P'
import json, sys
top, sub, fails, out, pk = {}, {"pass": 0, "fail": 0, "skip": 0}, [], {}, []
for line in open(sys.argv[1], errors="replace"):
    try: e = json.loads(line)
    except ValueError: print("TEXT", line[:300].rstrip()); continue
    t, a = e.get("Test"), e.get("Action")
    if a == "output": out.setdefault(t, []).append(e["Output"])
    elif a == "build-output": print("BUILD", e["Output"][:300].rstrip())
    elif a in sub:
        if t is None: pk.append((e["Package"].split("internal/dispatch/")[-1], a, e.get("Elapsed")))
        elif "/" in t: sub[a] += 1
        else: top.setdefault(a, []).append(t)
        if a == "fail" and t: fails.append(t)
print("packages", pk); print("tests", {k: len(v) for k, v in top.items()}, "subtests", sub)
for t in top.get("skip", []): print("SKIP", t, next((o.strip()[:160] for o in out.get(t, []) if "_test.go:" in o), ""))
for t in fails:
    print("FAIL", t)
    for o in [o for o in out.get(t, []) if "_test.go:" in o or ".go:" in o][:5]: print("    ", o.strip()[:420])
P
tail -3 /tmp/$n.err | cut -c1-300; }

run helper-api-tests-asks 4 ./internal/dispatch/api/tests/asks -run '^(TestAQuestionMapReadAcrossAnInstallCarriesNoTag|TestQuestionMapBatchingCoversEverySourceKind)$'
run helper-api-tests-delivery 4 ./internal/dispatch/api/tests/delivery -run '^(TestAResumePassNamesEachSweepThatItsEndCutsOff|TestTheDeliverySweepSettlesWhatItCannotSend)$'
run helper-api-tests-inbox 4 ./internal/dispatch/api/tests/inbox -run '^(TestMessageThreadPagesAmongAgentsKeepTheAuthorsThreads)$'
run helper-api-tests-rest 4 ./internal/dispatch/api/tests/rest -run '^(TestCommentAcceptancesHoldExactlyTheCommentsWithAnAcceptedAttempt|TestTheEventLogAndTheLiveSocketGiveADirectPostsEventsAsADirectMessages|TestTheSessionRuleReadsADirectPostPastTheSightGate)$'
run helper-api-tests-search 4 ./internal/dispatch/api/tests/search -run '^(TestABareRunIDIsNotReranked|TestABareRunIDLeadsWithEveryHolderOnTheOneList|TestABareRunIDListsTheItemsThatHoldItFirst|TestABareRunIDOverTheVectorArmsIsNotReranked)$'
run helper-graphcensus 5 ./internal/dispatch/graphcensus -run '^(TestTheBackfillGivesEveryRoleTheCensusNamesItsNodeAndItsPage)$'
run helper-inbox-integration 5 ./internal/dispatch/inbox/integration -run '^(TestReadIsTwoStatementsOverOneSnapshot)$'
run helper-outbox 5 ./internal/dispatch/outbox -run '^(TestABatchThatAsksEveryLookupKindRunsNineLookupStatements|TestAWaitingRoleForwardHoldsNoCopyOfItsOwnEvent|TestAnEventCountsEachWriterWhoseWordsItShows|TestClaimantRouteReachesTheSessionHoldingTheIssue|TestTheBatchReadsTheAuthorOfAMessageItRepliesToFromItsComment)$'
run helper-refs 5 ./internal/dispatch/refs -run '^(TestALensNamesItsParentAsTheParentsLoaderAnswersItInItsOneRoundTrip|TestALensOnAHiddenResultNamesNoIssueItReachesThroughTheResult|TestAListOfBlocksPastTheKeptPlanJoinsTheOneRoundTripUnderAPlanOfItsOwn|TestALoaderHoldsARowToItsRuleWithNoSecondReadOfIt|TestARetiredDocumentsAddressResolvesToItsIssueInTheOneRoundTrip|TestASummaryHoldsNoMentionFromADirectPost|TestAnIssuesParentIsNamedOnlyToAReaderOfTheParentsProject|TestEveryNodeKindLoadsInOneRoundTrip|TestScopeEvidenceTracksEveryDependency)$'
run helper-reviewer 5 ./internal/dispatch/reviewer -run '^(TestDelegatedSessionRemainsTheReviewerWriter)$'
run helper-sessionanswers 5 ./internal/dispatch/sessionanswers -run '^(TestADirectMessageIsListedOnlyToWhoMayReadIt|TestStatementTimings|TestTheAnswersReadListsAnEventRecordedOnEachPerSessionForm)$'
run helper-store 5 ./internal/dispatch/store -run '^(TestACopyThatComesBeforeItsItemStaysClosedOrTakesItsKeys)$'
run helper-texttreefill 5 ./internal/dispatch/texttreefill -run '^(TestABatchCountsTheOldRowsItReadsOverAllKindsTogether|TestAPassGoesOnFromTheVersionsAnOlderBuildWasReading|TestEveryKindsReadCountsItsOldRowsAgainstItsLimit|TestTheFillStoresTheTextsOfTheLastThirtyDaysAndNoDocumentVersion|TestTheWindowCountsFromTheStartOfThePass)$'
run helper-textversions 5 ./internal/dispatch/textversions -run '^(TestEachKindsWholeBodyStatementsReadNoPayloadTheyNeedNotRead|TestTheKeywordFillReadsAMovedPostsMessageEventsAsItsComment|TestTheReReadCountsTheEntriesOfTheRowsItRedoes|TestTheReReadLeavesTheRowsAFillOfThisBuildAloneWrites)$'
