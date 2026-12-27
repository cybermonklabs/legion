"""The negative controls of the run sheet (final-checks.md) that need a scratch change.

  controls.py check              each old text stands exactly once in the workspace's file (run it again at the final head)
  controls.py overlay <dir>      write the changed copies and overlay.json, for one `go test -c -overlay` per package
  controls.py sql <id>           print the SQL of one control
  controls.py list               id, package, test and message, tab separated

A Go change is switched on by DISPATCH_CONTROL=<id> when the test binary runs, so all of them share one build and none
hides another. An SQL change is applied to each database that the run clones (DISPATCH_CONTROL_SQL=<file>), so it needs no
build at all. Nothing here touches the workspace.
"""
import json, os, re, sys

W = os.environ.get('CONTROLS_TREE', '/legion/workspaces/cybermonklabs/legion/infra-10019')
D = 'packages/envoy/internal/dispatch/'
WRITER10 = 'public.dispatch_writer_keys(jsonb,text,text,boolean,text,text,boolean,text,text,text)'


def go(id, file, old, new, package, test, message): return dict(id=id, kind='go', file=D + file, old=old, new=new, package=package, test=test, message=message)
def start(id, package, body, test, message, file=None, old=None, new=None): return dict(id=id, kind='init', package=package, body=body, test=test, message=message, file=file and D + file, old=old, new=new)
def fn(id, function, old, new, package, test, message): return dict(id=id, kind='fn', function=function, old=old, new=new, package=package, test=test, message=message)
def sql(id, statement, package, test, message): return dict(id=id, kind='sql', statement=statement, package=package, test=test, message=message)
def edit(id, file, old, new, package, test, message): return dict(id=id, kind='edit', file=file if file.startswith('packages') or file.startswith('.') else D + file, old=old, new=new, package=package, test=test, message=message)


CONTROLS = [
    # c-content-keys-and-policies
    go('c1-owner-pool', 'store/request_pool.go', '\tconfig := system.Config()\n\tconfig.MaxConns = size\n',
       '\tif control("c1-owner-pool") {\n\t\tform = asOwnerForTest\n\t}\n\tconfig := system.Config()\n\tconfig.MaxConns = size\n',
       'store', 'TestRequestPoolRunsAsNoBypassRLSRoleAndFailsClosed', 'a request runs as … want dispatch_app with none of them'),
    sql('c1-unset-viewer', "create or replace function public.dispatch_viewer_open() returns boolean language sql stable parallel safe as $$ select coalesce(current_setting('dispatch.viewer_open', true) <> 'false', true) $$",
        'store', 'TestRequestPoolRunsAsNoBypassRLSRoleAndFailsClosed', 'a connection with no viewer read … want no row'),
    start('c1-unkeyed', 'store', 'changeClass("handoffs", func(t *RowSecurityTable) { t.Unkeyed = true })',
          'TestEveryContentRelationHasItsRequiredPolicy', 'allocated content relation handoffs remains unkeyed'),
    start('c1-other-class', 'store', 'changeClass("handoffs", func(t *RowSecurityTable) { t.Class = RowSecurityNone })',
          'TestEveryContentRelationHasItsRequiredPolicy', "content relation handoffs is classed as holding no project's rows"),
    start('c1-no-entry', 'store', 'delete(RowSecurityClasses, "handoffs")',
          'TestEveryTableIsClassedForRowSecurity', 'handoffs has no entry in RowSecurityClasses'),
    start('c1-family', 'store', 'changeClass("design_gates", func(t *RowSecurityTable) { t.Surface = "relationships" })',
          'TestEveryContentRelationHasItsRequiredPolicy', 'allocated content relation design_gates has canonical surface "relationships", want content'),
    sql('c1-policy-open', 'alter policy dispatch_row_security on public.handoffs using (true)',
        'store', 'TestEveryContentRelationHasItsRequiredPolicy', 'handoffs installed policies differ from PostgreSQL-normalized canonical metadata; the marker probe names handoffs too'),
    sql('c1-cache-open', 'grant select on public.podview_metric_cache to dispatch_app; alter policy dispatch_row_security on public.podview_metric_cache using (true)',
        'store', 'TestContentServerRowsExposeNoUnauthorizedData|TestARequestsReadOfEveryClosedTableIsRefused', "a request's read of podview_metric_cache returned <nil>, want it refused with SQLSTATE 42501"),
    sql('c1-cache-unclassed', 'create table public.control_cache (words text)',
        'store', 'TestEveryTableIsClassedForRowSecurity', 'control_cache has no entry in RowSecurityClasses'),
    sql('c1-no-stamp', 'drop trigger zz_row_security_stamp on public.comments; drop trigger if exists zz_row_security_stamp_unfilled on public.comments',
        'store', 'TestEveryKeyIsItsParents', 'comments holds … rows with other keys than their sources give them, or without a complete key'),
    go('c1-fill-entry', 'store/key_fill.go', 'func rowSecurityKeyFills() []keyFill { return RowSecurityClasses.keyFills() }',
       'func rowSecurityKeyFills() []keyFill {\n\tfills := RowSecurityClasses.keyFills()\n\tif !control("c1-fill-entry") {\n\t\treturn fills\n\t}\n\tvar left []keyFill\n\tfor _, fill := range fills {\n\t\tif fill.table != "comments" {\n\t\t\tleft = append(left, fill)\n\t\t}\n\t}\n\treturn left\n}',
       'store', 'TestTheKeyFillFillsEveryStoredRow', 'comments holds … rows with other keys than their sources give them, or without a complete key'),
    fn('c1-fill-writes', 'public.comments_row_security_stamp()', 'return new;\nend', "if tg_op = 'UPDATE' and was_unfilled then new.body := new.body || '.'; end if;\nreturn new;\nend",
       'store', 'TestTheKeyFillChangesNothingElse', 'the fill changed more than the keys of comments'),
    sql('c1-public', 'grant execute on function public.dispatch_session_reader_person(text, timestamptz, boolean) to public',
        'store', 'TestNoOwnerRunFunctionIsOpenToTheReadLogin', 'PUBLIC may run the owner-run functions'),
    sql('c1-required-key', 'alter table public.messages add constraint control_key check (project_key is not null or owner is not null) not valid',
        'store', 'TestAnUnfilledRowTakesTheOldWritersUpdates', 'violates check constraint "control_key"'),
    fn('c1-chain', 'public.messages_row_security_propagate()', ' and not ((p.project_key is null and p.owner is null) or p.target_project_keys is null)', '',
       'store', 'TestTheKeyFillFinishesAChainOfAnswersInWhateverOrderItIsStored', 'fill the chain: … could not finish within half the server\'s deadlock_timeout (at 500 answers; see "Gaps")'),

    # c-session-writers-and-versions
    start('c2-limited-not-placed', 'store', 'recordSessionUse = strings.ReplaceAll(recordSessionUse, "member.member_kind = \'restricted\'", "false")',
          'TestALimitedMembersSingleProjectTokenGivesItsSessionItsProject', "the session's stored project is empty, want the token's (placement, not the mint)",
          'store/session_use.go', 'const recordSessionUse = `', 'var recordSessionUse = `'),
    sql('c2-sessions-open', 'alter policy dispatch_row_security on public.agent_sessions using (true); create or replace function public.session_clause_visible(session_id text, viewer jsonb, filled boolean) returns boolean language sql stable as $$ select true $$',
        'api', 'TestASessionOfAHiddenProjectIsHidden', 'outsider reading … want no hidden session or title'),
    sql('c2-no-owner-arm', 'alter policy dispatch_row_security on public.agent_sessions using (project_key = any((select public.dispatch_viewer_projects())::text[])); create or replace function public.session_clause_visible(session_id text, viewer jsonb, filled boolean) returns boolean language sql stable security definer set search_path = pg_catalog, public, pg_temp as $$ select coalesce((select held.project_key is not null and ($2->\'sees\') ? held.project_key from public.agent_sessions held where held.id = $1), false) $$',
        'api', 'TestASessionOfNoProjectIsReadAfterItWritesInAPrivateProject', 'unplaced identity at … want the session'),
    fn('c2-session-project', WRITER10, 'if project_key is null and writer_session is not null then', 'if writer_session is not null then',
       'api', 'TestALimitedMembersWordsStayInTheirProjectAfterAColleagueUsesTheSession', 'the reply … is stored in project …'),
    fn('c2-session-names-reader', WRITER10, 'writer_project := case when recorded', "writer_person := coalesce((select s.person from public.agent_sessions s where s.id = writer_session), writer_person);\n    writer_project := case when recorded",
       'api', 'TestNoLimitedMemberReadsWhatAnotherPersonWroteAsTheirSession|TestNoLimitedMemberReadsWhatACredentialWithNoPersonWroteAsTheirSession', "requireHiddenFromBob: the stored parties hold person:bob"),
    fn('c2-no-thread-party', WRITER10, 'unnest(array[writer_person, recipient_person,', 'unnest(array[writer_person,',
       'api', 'TestALimitedMemberReadsTheReplyToTheirMessage', 'reply ownership project=… parties=…; want no project and the original person party'),
    sql('c2-old-versions-move', "create function public.control_move() returns trigger language plpgsql security definer as $$ begin update public.artifact_versions set authors = new.authors where artifact_id = new.artifact_id and number < new.number; return null; end $$; create trigger zzz_control_move after insert on public.artifact_versions for each row execute function public.control_move()",
        'api', 'TestEachVersionOfAConversationFileIsItsWritersOwn', 'stored parties = [person:bob] … want [person:alice]'),
    fn('c2-title-first-writer', 'public.session_titles_row_security_stamp()', "if tg_op = 'INSERT' or replacing then\n  new.writer_origin := null;", "if tg_op = 'INSERT' then\n  new.writer_origin := null;",
       'api', 'TestASessionTitleFollowsTheCredentialThatWroteItLast', 'alice reads title "Bob\'s replacement"; want ""'),
    sql('c2-quote-open', "select pg_temp.control_function('public.messages_row_security_stamp()', 'if ((t.replies_to_quote is not null or t.replies_to_block is not null)) and (t.in_reply_to) is not null then', 'if false then')",
        'api', 'TestAReplyThatQuotesAPrivateMessageIsHiddenOutsideItsProject', "raw quoted rows: … want visible=false"),
    go('c2-address-as-caller', 'api/artifacts.go', '\tif target.Session == "" {\n\t\terr = allocate(q)\n', '\tif target.Session == "" || control("c2-address-as-caller") {\n\t\terr = allocate(q)\n',
       'api', 'TestAnUploadUnderAHiddenFilesNameMakesTheCallersOwnFile', "the same-name upload is no 201 with the address notes-txt-2"),
    fn('c2-limited-project-stays', WRITER10, 'where held.id = writer_session and held.placed_by_broker', 'where held.id = writer_session',
       'api', 'TestNoLimitedMemberReadsWhatAnotherPersonWroteAsTheirSession', 'requireHiddenFromBob: the row holds the project that a limited token gave the session'),
    fn('c2-error-writer', 'public.message_deliveries_row_security_stamp()', 'if new.error is not null then', 'if false then',
       'api', 'TestWhatARecipientWritesOnADeliveryStaysInItsProject', "delivery project=… targets=[] …; want original project plus the error writer's project"),
    go('c2-title-from-session', 'store/session_titles_fill.go', 'tx.QueryRow(ctx, fillSessionTitlesBatchQuery, cursor, SessionTitlesFillBatch)',
       'tx.QueryRow(ctx, controlledText("c2-title-from-session", fillSessionTitlesBatchQuery, "set writer_actor = source.actor", "set writer_actor = jsonb_build_object(\'kind\', \'session\', \'id\', title.session_id)"), cursor, SessionTitlesFillBatch)',
       'api', 'TestTheBackfillGivesAStoredTitleAndSessionTheirProjects', "… title project=… actor project=… want the latest matching title event's private project and unchanged title"),
    go('c2-proven-use-only', 'api/session_use.go', 'past || credentialProvesSession(caller) {', 'past || credentialProvesSession(caller) || control("c2-proven-use-only") {',
       'api', 'TestACredentialThatOnlyNamesASessionCountsAsAUser', "the stored use of the named session lacks its user"),
    sql('c2-unfilled-arm', "select pg_temp.control_policy('messages', 'dispatch_row_security', '(( SELECT dispatch_viewer_open() AS dispatch_viewer_open) OR ((owner IS NOT NULL)', '(true OR ((owner IS NOT NULL)')",
        'api', 'TestALimitedMemberReadsARowOfNoProjectOnlyAsItsParty', "alice reads …'s message: 200 …"),
    fn('c2-person-no-project', WRITER10, 'if project_key is null and conversation is not null and mark is null and', "if project_key is null and conversation is not null and mark is null and actor ->> 'kind' <> 'user' and",
       'api', 'TestAFileOfAMemberToAHiddenConversationKeepsItsProject', 'the file is stored under project "" …; and carol reads artifacts of the file: true, want false'),
    fn('c2-every-writer', WRITER10, 'if conversation is not null and stored_origin is null and recorded and conversation is distinct', 'if false and conversation is not null and stored_origin is null and recorded and conversation is distinct',
       'api', 'TestAFileToAHiddenConversationStaysItsWritersOwn', 'the hidden conversation answers … and the missing one …; the file is stored under project "PRIV…"'),
    fn('c2-missing-project', WRITER10, "stored_origin in ('missing-project', 'conversation')", "stored_origin in ('conversation')",
       'store', 'TestMissingHeldProjectStaysOutsideProjectAcrossPublicAndPrivateCreation', 'messages holds 2 rows with other keys than their sources give them (the comparison right after BRK is made)'),
    fn('c2-old-server-unseen', WRITER10, 'and stored_origin is null and recorded and conversation is distinct', 'and stored_origin is null and conversation is distinct',
       'api', 'TestAnEarlierBuildsFileToAConversationTakesItsProject', 'the file is stored under project "" … by "unseen-session"; want "PRIV…" by "conversation"'),
    go('c2-file-in-its-list', 'api/conversation_marks.go', '\tif sees {\n\t\treturn "not " + sent + "))"\n', '\tif sees {\n\t\tif control("c2-file-in-its-list") {\n\t\t\treturn "true"\n\t\t}\n\t\treturn "not " + sent + "))"\n',
       'api', 'TestAFileToAHiddenConversationStaysItsWritersOwn|TestAHiddenConversationsFilesStandOnTheirWritersSide', "the session's reader lists … which must leave out the outsider's file"),
    fn('c2-decided-again', 'public.messages_row_security_stamp()', 'elsif old.recipient_decided is not null then', 'elsif false then',
       'store', 'TestMessageRecipientDecisionSurvivesReplacementAndGrant', "requireRecipientMessage: the row takes the recipient's private project"),
    go('c2-address-numbered', 'api/artifacts.go', '\t\tif !seen {\n\t\t\treturn base + "-" + id[:8], id, nil\n', '\t\tif !seen && !control("c2-address-numbered") {\n\t\t\treturn base + "-" + id[:8], id, nil\n',
       'api', 'TestAFileToAHiddenConversationStaysItsWritersOwn', 'the hidden conversation answers …v1-notes-txt-2… and the missing one …v1-notes-txt…'),
    go('c2-comment-on-file', 'api/owner.go', '\tif artifact.SessionID != nil {\n\t\treturn errorf(\n\t\t\tapicode.ArtifactAgentOwned,', '\tif artifact.SessionID != nil && !control("c2-comment-on-file") {\n\t\treturn errorf(\n\t\t\tapicode.ArtifactAgentOwned,',
       'api', 'TestAnAgentsFileTakesAndListsNoCommentOrAsk', "want 400 {ARTIFACT_AGENT_OWNED …}"),
    sql('c2-history-ignored', 'create or replace function public.dispatch_session_reader_person(person text, first_at timestamptz, seen_before boolean) returns text language sql stable security definer set search_path = pg_catalog, public, pg_temp as $$ select $1 $$',
        'store', 'TestASessionsPersonIsAStoredReaderOnlyOnceItsHistoryIsComplete|TestASessionGivesAMessageItsProjectOnlyWhereABrokerOrItsOneUserPlacedIt', "requireRecipientMessage: the row names the session's person; and in api TestALimitedMembersOwnSessionIsJudgedOneWay: the session list shows …"),
    go('c2-receiver-refused', 'api/received_messages.go', '\tif !received {\n\t\treturn r, false, nil\n', '\tif !received || control("c2-receiver-refused") {\n\t\treturn r, false, nil\n',
       'api', 'TestASessionAnswersAMessageThatItsPersonMayNotRead|TestASessionAnswersItsOwnCopyOfABroadcastAlone', 'accept the delivery: 404, want 200'),
    go('c2-source-open', 'api/going_protection.go', 'if source.Unfilled || deref(source.Project) == "" && source.Owner == nil {', 'if !control("c2-source-open") && (source.Unfilled || deref(source.Project) == "" && source.Owner == nil) {',
       'api', 'TestARunKeepsTheProjectOfASourceFromBeforeTheKeys|TestARunKeepsNoCopyOfASourceThatCannotBeFilled', "the run that copied … names the projects [], want the source's own"),
    sql('c2-carry-own-project', "select pg_temp.control_function('public.check_results_row_security_stamp()', 'if (t.carried_from is not null) and (t.check_artifact_id) is not null and (t.check_block_id) is not null and (t.carried_from) is not null then', 'if false then')",
        'store', 'TestACarriedResultTakesTheProtectionOfEveryPassItCopies', 'a member outside the private project reads …'),
    go('c2-message-in-its-list', 'api/conversation_marks.go', '\tdecided := message + ".recipient_decided"\n', '\tif control("c2-message-in-its-list") {\n\t\treturn "(" + seen + " is null or true)"\n\t}\n\tdecided := message + ".recipient_decided"\n',
       'api', 'TestAMessageStandsInTheListOfItsSendersSide', "… reads …'s messages on v1 as …, want …"),

    # c-content-access-and-input-order
    edit('c3-ledger-leaks', 'api/testdata/access_cases.tsv', "1\tGET /api/v1/asks/{id} (an id written short that the private project's ask alone carries)\tbob\thidden\tE1", "1\tGET /api/v1/asks/{id} (an id written short that the private project's ask alone carries)\tbob\tleaks\tE1",
         'api', 'TestTheAccessCasesReadAsTheLedgerSays', 'the ledger says leaks and it reads hidden'),
    start('c3-route-unowned', 'api_test', 'contentSurfaceManifest[0].roots = contentSurfaceManifest[0].roots[1:]',
          'TestEveryContentRouteHasAnOwnerAndBehavioralCase', 'GET /api/v1/asks/{id} has owners [], want exactly one fixed allocation'),
    go('c3-recipient-unchecked', 'api/issue_assignee.go', '\tif viewerReads(recipient, project) {\n\t\treturn nil\n\t}\n\tshown :=', '\tif viewerReads(recipient, project) || control("c3-recipient-unchecked") {\n\t\treturn nil\n\t}\n\tshown :=',
       'api', 'TestAnAskCanOnlyBeAddressedToAPersonWhoReadsItsProject', 'owner names outsider on …: 201, want 400; and the ledger row case10 of TestTheAccessCasesReadAsTheLedgerSays'),
    go('c3-until-private', 'api/route_api_v1_broadcasts+get.go', 'Sight:       sightFiltered,', 'Sight:       controlled("c3-until-private", sightUntilPrivate, sightFiltered),',
       'api', 'TestEveryContentRouteHasAnOwnerAndBehavioralCase', 'GET /api/v1/broadcasts (conversations) has no enforced viewer boundary'),
    sql('c3-legion-open', 'alter policy dispatch_row_security on public.legion_observations using (true)',
        'api', 'TestRestoredLegionMetadataRunsUnderActualRequestRowSecurity', 'raw read: role="dispatch_app" projects=…, want …'),
    go('c3-path-late', 'api/seen_target.go', '\tif seen == nil {\n\t\treturn handler\n', '\tif seen == nil || control("c3-path-late") {\n\t\treturn handler\n',
       'api', 'TestHiddenAskAndThreadMarksRefuseBeforeBodyAndKeyClaim', 'refuse the hidden or missing ask before decoding: 400, want 404'),
    go('c3-shared-list', 'api/comment_list_rows.go', '\tif viewer, held := viewerFrom(ctx); held && !viewer.Open {\n\t\treturn viewer.Person', '\tif viewer, held := viewerFrom(ctx); held && !viewer.Open && !control("c3-shared-list") {\n\t\treturn viewer.Person',
       'api', 'TestACommentListIsSharedOnlyByReadersWhoSeeTheSameProjects', "…'s first read found a list that another reader's read kept"),
    go('c3-privilege-as-missing', 'api/handler_errors.go', 'return refused, strings.Contains(refused.Message, "row-level security policy")', 'return refused, strings.Contains(refused.Message, "row-level security policy") || control("c3-privilege-as-missing")',
       'api', 'TestARowSecurityRefusalAnswersAsAMissingRow', '… answers 404 …, want 500 INTERNAL'),
    go('c3-replay-unjudged', 'api/request_keys_access.go', '\tif held.authorized {\n\t\treturn true\n\t}\n\tr, viewer, resolved, err := s.requestViewerOf(r)', '\tif held.authorized || control("c3-replay-unjudged") {\n\t\treturn true\n\t}\n\tr, viewer, resolved, err := s.requestViewerOf(r)',
       'api', 'TestAKeyedReplayUsesCurrentVisibilityWithoutRepeatingTheWrite', 'keyedReplayVisibleAnswer: the replay holds the hidden body'),
    go('c3-key-as-absent', 'api/request_keys.go', '\t\tif !found {\n\t\t\tcontinue\n\t\t}\n\t\tstate := held.state(digest, route)\n',
       '\t\tif !found {\n\t\t\tcontinue\n\t\t}\n\t\tif control("c3-key-as-absent") && held.committed {\n\t\t\tif readable, err := s.keyedAnswerReadable(r, held); err == nil && !readable {\n\t\t\t\tif _, err := s.execRequestKey(ctx, `delete from request_keys where login = $1 and idempotency_key = $2`, login, key); err == nil {\n\t\t\t\t\tcontinue\n\t\t\t\t}\n\t\t\t}\n\t\t}\n\t\tstate := held.state(digest, route)\n',
       'api', 'TestAKeyedReplayUsesCurrentVisibilityWithoutRepeatingTheWrite', 'the retry ran instead of replaying: …; or authorized replay: … want replayed …'),
    go('c3-typed-blanked', 'api/comment_queries.go', '\t\tcomment := &comments[i]\n\t\tif contracts.IsDispatchStatusCommentActor(', '\t\tcomment := &comments[i]\n\t\tif control("c3-typed-blanked") {\n\t\t\tcomment.Body = ""\n\t\t}\n\t\tif contracts.IsDispatchStatusCommentActor(',
       'api', 'TestATypedNameOfAHiddenIssueReadsAsOneOfNoIssue', 'bob@example.com reads a comment, the item on v1, as …, want the words as they were typed'),
    go('c3-typed-titled', 'api/reference_targets.go', '\tnames, err := refs.TargetNames(ctx, s.deps.Store.Pool, who, named, s.deps.Origins)\n\tif err != nil {\n\t\treturn nil, err\n\t}\n\tunread := unreadProjectTargets(viewer, names)\n',
       '\tnames, err := refs.TargetNames(ctx, s.deps.Store.Pool, who, named, s.deps.Origins)\n\tif control("c3-typed-titled") {\n\t\tnames, err = refs.TargetNames(ctx, s.deps.System.Pool, who, named, s.deps.Origins)\n\t}\n\tif err != nil {\n\t\treturn nil, err\n\t}\n\tunread := unreadProjectTargets(viewer, names)\n\tif control("c3-typed-titled") {\n\t\tunread = nil\n\t}\n',
       'api', 'TestATypedNameOfAHiddenIssueReadsAsOneOfNoIssue', 'bob@example.com gets a link to a hidden issue on v1 apart from one to no issue'),
    go('c5-gate-judges', 'api/graph_reader.go', '\tif !carried || gate.latest == nil {\n\t\treturn ctx\n\t}\n', '\tif !carried || gate.latest == nil || control("c5-gate-judges") {\n\t\treturn ctx\n\t}\n',
       'api', 'TestAReadGoesOnWithTheViewerOfItsSnapshot|TestAnAnswerIsJudgedByTheLastSnapshotOfItsRequest', 'GET /api/v2/comments/…?include=blocks names "session-hidden-item-writer" of a project that its reader lost before the snapshot'),
    go('c5-thread-old-viewer', 'api/comment_queries.go', '\t\tif ctx, _, err = snapshotViewerOf(ctx, tx); err != nil {\n\t\t\treturn err\n\t\t}\n\t\tif comment, replies, err = s.readCommentThreadRows(', '\t\tgate := ctx\n\t\tif ctx, _, err = snapshotViewerOf(ctx, tx); err != nil {\n\t\t\treturn err\n\t\t}\n\t\tif control("c5-thread-old-viewer") {\n\t\t\tctx = gate\n\t\t}\n\t\tif comment, replies, err = s.readCommentThreadRows(',
       'api', 'TestAReadGoesOnWithTheViewerOfItsSnapshot', 'a comment with its blocks: … names "PRIV-…" of a project that its reader lost before the snapshot'),
    go('c5-list-old-viewer', 'api/comment_list_rows.go', '\t\treturn nil, commentListMoved{ctx: ctx}\n', '\t\tif control("c5-list-old-viewer") {\n\t\t\treturn kept, nil\n\t\t}\n\t\treturn nil, commentListMoved{ctx: ctx}\n',
       'api', 'TestAReadGoesOnWithTheViewerOfItsSnapshot', 'the kept list of a visible issue: … names "PRIV-…" of a project that its reader lost before the snapshot'),
    go('c5-messages-old-side', 'api/messages.go', '\tread, err := sessionReadBy(ctx, tx, viewer, session)\n', '\tif control("c5-messages-old-side") {\n\t\tviewer.Sees = []string{"PRIV", viewer.Sees[0]}\n\t}\n\tread, err := sessionReadBy(ctx, tx, viewer, session)\n',
       'api', 'TestAnAgentsMessagesStandOnTheSideOfTheirSnapshot', "GET …/messages leaves out the reader's own message"),
    go('c5-answers-old-viewer', 'api/session_answers.go', '\tread, err := sessionReadBy(ctx, tx, viewer, session)\n', '\tif control("c5-answers-old-viewer") {\n\t\treturn viewer, noSession, nil\n\t}\n\tread, err := sessionReadBy(ctx, tx, viewer, session)\n',
       'api', 'TestACallerWhoGainsAProjectMissesNoChange', 'the reader who gained PRIV before the snapshot reads the changes [], want the answered question'),
    go('c3-hidden-session-read', 'api/seen_sessions.go', '\tif session == "" || session == viewer.Session {\n\t\treturn session, nil', '\tif session == "" || session == viewer.Session || control("c3-hidden-session-read") {\n\t\treturn session, nil',
       'api', 'TestAReadThatNamesAHiddenSessionAnswersAsForAnUnknownOne|TestAHiddenSessionsAnswerReachesNoOutsidersCursor|TestADirectThreadRefusesAHiddenParticipantAsAnUnknownOne', '… reads … apart for a hidden and an unknown session'),
    go('c3-follower-unseen', 'api/ask_followers.go', '\titself := caller.names(sessionID)\n\tswitch {\n', '\titself := caller.names(sessionID)\n\tswitch {\n\tcase control("c3-follower-unseen"):\n\t\treturn true, nil\n',
       'api', 'TestFollowerMutationsRefuseUnseenSessionsWithoutWriting|TestAFollowerIsASessionThatItsWriterSees|TestAKeyedFollowerWriteRefusesAHiddenAndAnUnknownSessionAlike', 'PUT …: 200, want 400 FOLLOWER_INPUT; … changed follower rows, events, nodes or tuples'),
    go('c3-first-message-named', 'api/reply_parents.go', '\tfor _, id := range ids {\n\t\treadable[id] = false\n', '\tfor _, id := range ids {\n\t\treadable[id] = control("c3-first-message-named")\n',
       'api', 'TestAnAnswerIsReadWithoutItsHiddenFirstMessage', '… as … discloses the hidden first message: …'),
    go('c3-status-comment', 'api/comment_queries.go', '\tif !viewerHidesRows(ctx) {\n\t\treturn\n\t}\n\tsees := projectSeen(ctx)\n\tfor i := range comments {', '\tif !viewerHidesRows(ctx) || control("c3-status-comment") {\n\t\treturn\n\t}\n\tsees := projectSeen(ctx)\n\tfor i := range comments {',
       'api', 'TestStatusChangeChildCommentDoesNotNameItsPrivateParent', "the child's comment must show its own change but not name the private parent"),
    go('c3-actor-shown', 'api/actor_answers.go', '\tif !viewerHidesRows(ctx) {\n\t\treturn encoded, false, nil', '\tif !viewerHidesRows(ctx) || control("c3-actor-shown") {\n\t\treturn encoded, false, nil',
       'api', 'TestHiddenSessionActorsLeaveEveryVisibleAnswer|TestAnswersHideSessionActorsHoweverTheyAreWritten', 'inside=false, and the answer names the writer by …'),
    go('c3-private-lens', 'graphstore/author.go', '\treturn `coalesce(` + AuthorKeySQL(column) + ` = ` + BoundAuthorKeySQL(param) + `, false)`', '\tif control("c3-private-lens") {\n\t\treturn `true`\n\t}\n\treturn `coalesce(` + AuthorKeySQL(column) + ` = ` + BoundAuthorKeySQL(param) + `, false)`',
       'api', 'TestAnAuthorOnlyNodeIsAnsweredToItsAuthorAndToNobodyElse', "bob reads … at its address as …; bob's lens read of the spec holds the lenses …"),
    sql('c3-mark-to-others', 'alter policy dispatch_own_agent_mark_read on public.events using ("type" = \'user_agent_state.updated\')',
        'api', 'TestAgentMarkEventsKeepHiddenAndMissingEqualForTheirMaker', '… reader dave gets …, want …'),
    sql('c3-count-as-owner', "create or replace function public.dispatch_session_ask_keys(session_ids text[]) returns table (id uuid) language sql stable parallel safe security definer set search_path = pg_catalog, public, pg_temp as $$ select t.id from public.asks t where t.author->>'kind' = 'session' and t.author->>'id' = any(session_ids) $$; alter policy dispatch_row_security on public.asks using (true)",
       'api', 'TestTheAgentsListCountsWhatItsReaderReads', '… reads the session on v1 with 2 open questions …, want 1'),

    # c-search-and-records
    sql('c4-truncation', "select pg_temp.control_policy('search_records', 'dispatch_search_records_read', 'NOT filter_projects_truncated', 'true')",
        'api', 'TestATruncatedSearchRecordNeedsEveryProject', 'request-role records … want … (the mounted read keeps its own SQL: c4-truncation-go)'),
    fn('c4-index-lost', 'public.dispatch_search_items_statement(text, text, boolean, boolean)', 's.search @@', 'strip(s.search) @@',
       'api', 'TestKeywordSearchKeepsItsIndexUnderTheRequestRole', 'condition did not execute … with rows (the ranked scans keep their index: the control takes the match alone out of it)'),
    go('c4-truncation-go', 'api/search_records_read.go', "\teveryProject := access.EveryProjectClause(viewerParam)\n", "\teveryProject := access.EveryProjectClause(viewerParam)\n\tif control(\"c4-truncation-go\") {\n\t\teveryProject = \"true\"\n\t}\n",
       'api', 'TestATruncatedSearchRecordNeedsEveryProject', 'erin reads … and total …, want only … and total 1'),
    go('c4-full-member', 'api/search_records_read.go', "\topen := access.OpenClause(viewerParam)\n", "\topen := access.OpenClause(viewerParam)\n\tif control(\"c4-full-member\") {\n\t\topen = \"false\"\n\t}\n",
       'api', 'TestAPersonsSearchRecordIsReadByAFullMember', "alice reads …, want dave's two searches"),
    sql('c4-caller', "alter policy dispatch_search_records_read on public.search_records using ((select public.dispatch_viewer_open()))",
        'api', 'TestALimitedMemberOpensAHitOfTheirOwnSearch|TestSearchRecordsReadAsMainReadsThem', "open the limited maker's hit: 404, want 201; request-role records …"),
    sql('c4-coverage-sum', 'alter policy dispatch_row_security on public.search_coverage_issues using (true)',
        'api', 'TestCoverageCountersPassOnlyTheProjectsTheViewerSees', 'request-role project counters …, want …; coverage sum …, want …'),
    sql('c4-hidden-item', "create or replace function public.dispatch_search_items_policy() returns text language sql immutable parallel safe set search_path = pg_catalog, public, pg_temp as $$ select 'true'::text $$",
        'api', 'TestAHiddenItemChangesNoCountAndNoListOfAKeywordSearch', 'a reader outside the project finds …, total 3, reachable 3; want … and 2 of each'),
    sql('c4-vector', 'alter policy dispatch_row_security on public.embeddings using (true)',
        'api', 'TestAMeaningSearchPassesOverTheNearerWindowsOfAHiddenProject', 'requireVectorProtectionRows: a reader outside gets the hidden window'),

    # c-snapshot-rls-revoke
    go('c5-not-refreshed', 'api/graph_reader.go', '\tif lazy.held {\n\t\tread = lazy.viewer\n\t} else {\n\t\twork :=', '\tif lazy.held || control("c5-not-refreshed") {\n\t\tread = lazy.viewer\n\t} else {\n\t\twork :=',
       'api', 'TestEveryContentSnapshotInstallsItsOwnViewer|TestEveryRequestRepeatableReadSnapshotRefreshesItsViewer', 'raw snapshot … markers = [SNAPA SNAPB], want …; resolves … times across … snapshots'),
    go('c5-held-listed', 'api/graph_reader.go', '\tfresh := &lazyViewer{caller: lazy.caller, viewer: read, held: lazy.held, snapshot: true, latest: lazy.latest}\n\tfresh.recordLatest()\n\tprepared, err := fresh.forStore()\n',
       '\tfresh := &lazyViewer{caller: lazy.caller, viewer: read, held: lazy.held, snapshot: true, latest: lazy.latest}\n\tif control("c5-held-listed") {\n\t\tfor _, project := range lazy.viewer.Sees {\n\t\t\tholdListed(fresh, fresh.viewer, project)\n\t\t\tif hold := fresh.hold.Load(); hold != nil {\n\t\t\t\tfresh.viewer = *hold\n\t\t\t}\n\t\t}\n\t}\n\tfresh.recordLatest()\n\tprepared, err := fresh.forStore()\n',
       'api', 'TestEveryContentSnapshotInstallsItsOwnViewer', 'same snapshot role/settings = "dispatch_app" "SNAPA,SNAPB" …, want dispatch_app [SNAPA]; raw snapshot … markers = [SNAPA SNAPB]'),
    go('c5-ordinary-twice', 'api/graph_reader.go', '\t\tlazy.viewer, lazy.err = s.viewerOf(ctx, lazy.caller)\n\t\tlazy.read.Store(true)\n',
       '\t\tlazy.viewer, lazy.err = s.viewerOf(ctx, lazy.caller)\n\t\tif lazy.err == nil && control("c5-ordinary-twice") {\n\t\t\tlazy.viewer, lazy.err = s.viewerOf(ctx, lazy.caller)\n\t\t}\n\t\tlazy.read.Store(true)\n',
       'api', 'TestEveryContentSnapshotInstallsItsOwnViewer', 'authorized mounted control resolves 3 times across 1 snapshots, want one ordinary + independent snapshots'),
    go('c5-no-authorized-row', 'api/content_snapshot_privacy_test.go', '\tawaitSettledDocuments(t, rig.database)\n\tawaitBackgroundWrites(t, rig.served)\n\tmounted := map[string]apiRoute{}\n',
       '\tawaitSettledDocuments(t, rig.database)\n\tawaitBackgroundWrites(t, rig.served)\n\tif control("c5-no-authorized-row") {\n\t\tseedExec(t, rig.database, "take the authorized marker", `delete from decision_keeps where project_key = $1`, visible.key)\n\t}\n\tmounted := map[string]apiRoute{}\n',
       'api', 'TestEveryContentSnapshotInstallsItsOwnViewer', 'raw snapshot decision_keeps … markers = [SNAPB], want [SNAPA SNAPB]'),
    go('c5-case-left-out', 'api/content_snapshot_privacy_test.go', '\t\tadd(version+"/projects/{key}/legion/board", version+"/projects/"+visible.key+"/legion/board")\n', '\t\tif !control("c5-case-left-out") {\n\t\t\tadd(version+"/projects/{key}/legion/board", version+"/projects/"+visible.key+"/legion/board")\n\t\t}\n',
       'api', 'TestEveryContentSnapshotInstallsItsOwnViewer', 'mounted route GET /api/v1/projects/{key}/legion/board opened … protected snapshots but has no raw-RLS revoke case'),
    go('c5-go-state-only', 'store/pool.go', '\t\tif err == nil && (settings.PreparedViewer == closedViewer || viewer != settings.PreparedViewer) {', '\t\tif err == nil && (settings.PreparedViewer == closedViewer || viewer != settings.PreparedViewer) && !control("c5-go-state-only") {',
       'api', 'TestEveryContentSnapshotInstallsItsOwnViewer', 'raw snapshot … markers = [], want …; same snapshot role/settings … (a snapshot starts with a closed viewer, so nothing leaks and the authorized rows are missing)'),
    go('c5-refresh-error', 'store/pool.go', '\t\tviewerContext, viewer, err := source(ctx, tx, options)\n', '\t\tviewerContext, viewer, err := source(ctx, tx, options)\n\t\tif err != nil && control("c5-refresh-error") {\n\t\t\tviewerContext, viewer, err = ctx, settings.PreparedViewer, nil\n\t\t}\n',
       'api', 'TestEveryContentSnapshotInstallsItsOwnViewer|TestRequestSnapshotBoundaryAbortsOnGrantAndSettingsFailures', 'mounted failed refresh: failures=… protected boundaries=1 …; failed boundary returned tx=…'),
    go('c5-resolved-twice', 'api/graph_reader.go', '\t\tread, err = access.Resolve(asof.WithoutCut(work), tx, lazy.caller)\n', '\t\tread, err = access.Resolve(asof.WithoutCut(work), tx, lazy.caller)\n\t\tif err == nil && control("c5-resolved-twice") {\n\t\t\tread, err = access.Resolve(asof.WithoutCut(work), tx, lazy.caller)\n\t\t}\n',
       'api', 'TestEveryContentSnapshotInstallsItsOwnViewer|TestEveryRouteResolvesItsViewer', "resolved its caller's viewer 2 times in snapshot 1 of …, want once"),

    # c-public-and-rolling-compat
    go('c6-hidden-first', 'api/request_keys_access.go', '\tif !resolved || viewerSeesEveryRow(viewer) || receivedOnly(r.Context()) {\n\t\treturn true\n\t}\n\tif mark {', '\tif !resolved || viewerSeesEveryRow(viewer) && !control("c6-hidden-first") || receivedOnly(r.Context()) {\n\t\treturn true\n\t}\n\tif mark {',
       'api', 'TestACallerWhoSeesEveryRowGetsTheChecksInTheirOrder', 'request 0, PATCH /api/v2/me/marks/document/…: 404 …, want 400 …'),
    go('c6-asks-by-key', 'api/asks.go', "or ($3 <> '' and `+inboxsql.AskOwnerProject+` = $3))", "or ($3 <> '' and `+controlled(\"c6-asks-by-key\", \"a.project_key\", inboxsql.AskOwnerProject)+` = $3))",
       'api', 'TestOpenAsksListAQuestionWhoseKeysAreEmpty', 'without its keys, … lists the questions of []: …, want those of …'),
    go('c6-room-read', 'api/project_scope.go', '\t\treturn "", false, false, nil\n\t}\n\treturn scanProjectKey(q.QueryRow(ctx, `\n\t\tselect coalesce(a.project_key', '\t\treturn "", false, false, nil\n\t}\n\tif control("c6-room-read") {\n\t\tif _, _, _, err := scanProjectKey(q.QueryRow(ctx, `select coalesce(a.project_key, \'\'), coalesce(p.visibility = \'private\', false) from public.artifacts a left join public.projects p on p.key = a.project_key where a.id = $1`, id)); err != nil {\n\t\t\treturn "", false, false, err\n\t\t}\n\t}\n\treturn scanProjectKey(q.QueryRow(ctx, `\n\t\tselect coalesce(a.project_key',
       'api', 'TestSocketsSendWhatMainSendsWithNoPrivateProject', "the public socket read the room's project 2 times, want just the existing upgrade guard"),
    sql('c6-app-answer', 'alter policy dispatch_row_security on public.handoffs using (false)',
        'api', 'TestAllPublicDeploymentUnchanged', 'GET /api/v1/issues/{key}/handoffs at …: the two answers differ'),
    sql('c6-retired-table', 'create function public.control_retired() returns bigint language sql stable as $$ select count(*) from public.session_projects $$',
        'api', 'TestNoContentCallerUsesTheRetiredSessionTables', 'retired session storage dependency: public.control_retired() -> public.session_projects'),
    edit('c6-part-left-out', 'api/rls_write_compatibility_test.go', 'func TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCallerMe6(t *testing.T) {\n\tcompatibilityRun(t, false, "me", 6)\n}\n', '',
         'api', 'TestEveryWriteCompatibilityDriveHasExactlyOnePartPerMode', 'TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCallerMe6 has no entry function or no write drives'),
    edit('c6-architecture', '.dispatch/architecture/dispatch-store.md', 'depends_on: {clock: build, ', 'depends_on: {no-such-component: build, clock: build, ',
         'architecture', '//packages/envoy/cmd/architecture-check:architecture_notes', 'dispatch-store.md: unknown depends_on "no-such-component"'),
]


SQL_HELPERS = """
create function pg_temp.control_function(target text, kept text, changed text) returns void language plpgsql as $control$
declare held text := pg_get_functiondef(target::regprocedure);
begin
  if position(kept in held) = 0 then raise exception 'control: % does not hold %', target, kept; end if;
  execute replace(held, kept, changed);
end $control$;
create function pg_temp.control_policy(target text, policy text, kept text, changed text) returns void language plpgsql as $control$
declare held text := (select pg_get_expr(polqual, polrelid) from pg_policy where polrelid = ('public.' || target)::regclass and polname = policy);
begin
  if held is null or position(kept in held) = 0 then raise exception 'control: the policy % of % does not hold %', policy, target, kept; end if;
  execute format('alter policy %I on public.%I using (%s)', policy, target, replace(held, kept, changed));
end $control$;
"""

CONTROL_GO = """package %s

import "os"

func negativeControl(id string) bool { return os.Getenv("DISPATCH_CONTROL") == id }

func controlled[T any](id string, changed, kept T) T {
	if negativeControl(id) {
		return changed
	}
	return kept
}
"""

CHANGE_CLASS = """
func controlledText(id, text, kept, changed string) string {
	if negativeControl(id) {
		return strings.ReplaceAll(text, kept, changed)
	}
	return text
}

func changeClass(name string, change func(*RowSecurityTable)) {
	table := RowSecurityClasses[name]
	change(&table)
	RowSecurityClasses[name] = table
}
"""

APPLY_GO = """package testdb

import (
	"context"
	"os"
	"testing"

	"github.com/jackc/pgx/v5"
)

// ApplyControl runs the SQL of one negative control on a database that a test has just cloned.
func ApplyControl(t testing.TB, databaseURL string) {
	t.Helper()
	path := os.Getenv("DISPATCH_CONTROL_SQL")
	if path == "" {
		return
	}
	statements, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read the control's SQL: %v", err)
	}
	conn, err := pgx.Connect(context.Background(), databaseURL)
	if err != nil {
		t.Fatalf("connect for the control: %v", err)
	}
	defer conn.Close(context.Background())
	if _, err := conn.PgConn().Exec(context.Background(), string(statements)).ReadAll(); err != nil {
		t.Fatalf("apply the control: %v", err)
	}
}
"""

# The two places where a test's database is cloned: storetest's (every other package), and store's own tests.
HOOKS = [
    (D + 'store/storetest/storetest.go', '\tif err := productionSettings(end, bounded, name, what, timing); err != nil {\n\t\tt.Fatal(err)\n\t}\n\treturn template\n',
     '\tif err := productionSettings(end, bounded, name, what, timing); err != nil {\n\t\tt.Fatal(err)\n\t}\n\tif template != emptyTemplate {\n\t\ttestdb.ApplyControl(t, databaseURL(shared.server, name))\n\t}\n\treturn template\n'),
    (D + 'store/store_test.go', '\treturn testdb.DatabaseOn(t, admin.String(), template, "dispatch_test")\n',
     '\tmade := testdb.DatabaseOn(t, admin.String(), template, "dispatch_test")\n\ttestdb.ApplyControl(t, made)\n\treturn made\n'),
]


def quote(text): return "$sql$" + text + "$sql$"


def sql_of(c):
    if c['kind'] == 'fn':
        return SQL_HELPERS + "select pg_temp.control_function(%s, %s, %s);\n" % tuple(map(quote, (c['function'], c['old'], c['new'])))
    if c['kind'] == 'sql':
        return SQL_HELPERS + c['statement'] + ";\n"
    raise SystemExit(c['id'] + ' is a change of a file, not of SQL')


def read(file): return open(os.path.join(W, file)).read()


def check():
    bad = 0
    for file, old, _ in HOOKS:
        if read(file).count(old) != 1: bad += 1; print('HOOK', file, 'holds its place', read(file).count(old), 'times')
    for c in CONTROLS:
        if c.get('file') and c.get('old'):
            n = read(c['file']).count(c['old'])
            if n != 1: bad += 1; print(c['id'], c['file'], 'holds the old text', n, 'times')
        for test in re.findall(r'Test\w+', c['test']):
            if test not in TESTS: bad += 1; print(c['id'], 'names', test, 'which the tree does not hold')
    print(len(CONTROLS), 'controls,', bad, 'faults')
    return bad


def tests():
    found = {}
    for package in ('api', 'store'):
        for name in os.listdir(os.path.join(W, D, package)):
            if name.endswith('_test.go'):
                for test in re.findall(r'^func (Test\w+)\(', read(D + package + '/' + name), re.M): found[test] = package
    return found


def runs(c): return TESTS.get(re.match(r'\w*', c['test'])[0], c['package'])


def overlay(out, only=None):
    """Every switched change, or with an id the one change of a test file or of data."""
    changed, replace = {}, {}
    def change(file, old, new):
        text = changed.get(file) or read(file)
        assert text.count(old) == 1, (file, old[:60])
        changed[file] = text.replace(old, new)
    for file, old, new in HOOKS: change(file, old, new)
    bodies = {}
    for c in CONTROLS:
        if c['kind'] == 'edit':
            if c['id'] == only: change(c['file'], c['old'], c['new'])
            continue
        if c['kind'] == 'init': bodies.setdefault(c['package'], []).append((c['id'], c['body']))
        if c['kind'] in ('go', 'init') and c.get('old'): change(c['file'], c['old'], c['new'].replace('control("', 'negativeControl("'))
    changed[D + 'api/zz_control.go'] = CONTROL_GO % 'api'
    changed[D + 'graphstore/zz_control.go'] = CONTROL_GO % 'graphstore'
    changed['packages/envoy/internal/testpg/testdb/zz_control.go'] = APPLY_GO
    def starts(package): return 'func init() {\n\tswitch os.Getenv("DISPATCH_CONTROL") {\n' + ''.join('\tcase "%s":\n\t\t%s\n' % b for b in bodies[package]) + '\t}\n}\n'
    changed[D + 'store/zz_control.go'] = (CONTROL_GO % 'store').replace('import "os"', 'import (\n\t"os"\n\t"strings"\n)') + CHANGE_CLASS + '\n' + starts('store')
    changed[D + 'api/zz_control_test.go'] = 'package api\n\nimport "os"\n\n' + starts('api_test')
    os.makedirs(out, exist_ok=True)
    for file, text in changed.items():
        copy = os.path.join(out, file.replace('/', '__'))
        open(copy, 'w').write(text)
        replace[os.path.join(W, file)] = os.path.abspath(copy)
    json.dump({'Replace': replace}, open(os.path.join(out, 'overlay.json'), 'w'), indent=1)
    print(os.path.join(out, 'overlay.json'), len(replace), 'files')


if __name__ == '__main__':
    command = sys.argv[1]
    if command == 'check':
        TESTS = tests()
        sys.exit(check() != 0)
    if command == 'overlay': overlay(*sys.argv[2:])
    if command == 'sql': print(sql_of(next(c for c in CONTROLS if c['id'] == sys.argv[2])))
    if command == 'list':
        TESTS = tests()
        for c in CONTROLS: print(c['id'], c['kind'], runs(c), c['test'], c['message'], sep='\t')
