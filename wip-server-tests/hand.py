LEAVE = {}
WHOLE = {
    ('asks/ask_events_test.go', 'TestIssueAskEventsExposeOpenedEventID'),
    ('closes/issue_stop_event_type_test.go', 'TestAnIssueFeedExcludesAStopNotice'),
}
WITH = {'H2': ('api/apitest/list_answers.go', 'api/apitest/events_log.go', 'api/apitest/events_exclude.go', 'api/apitest/backlink_counts.go',
               'api/tests/workflow/workflow_rule7_facts_test.go', 'api/tests/workflow/workflow_tasks_test.go')}
HELPERS = {
    ('api/apitest/events_exclude.go', 'ReadFeed'),
    ('api/apitest/backlink_counts.go', 'RequireArtifactEventNames'),
}
HAND = {
    ('writes/rewrite_define_test.go', 'TestARewriteAnswersAndLogsTheTreesOfItsOriginalWording'): [
        ('''	var logged []model.Event
	if err := json.Unmarshal(apitest.TreesRequest(t, rig.Handler, target, true).Body.Bytes(), &logged); err != nil {
		t.Fatalf("decode the event log: %v", err)
	}
''', '''	logged := apitest.DecodeItems[model.Event](t, apitest.TreesRequest(t, rig.Handler, target, true))
''')],
}
SEEN = {
    ('conversations/comments_test.go', 'TestMentionedCommentDeliversAndProjectsResolvedMention'),
    ('conversations/subscribers_test.go', 'TestUnsubscribeIssueSessionTakesAsSessionsOwnRemovalAndRefusesAnothers'),
    ('writes/rewrite_define_test.go', 'TestARewriteAnswersAndLogsTheTreesOfItsOriginalWording'),
    ('api/apitest/events_log.go', 'ReadEventLogPage'),
    ('api/apitest/testserver/parent_approval.go', 'RequireNoAsk'),
}


def server_go(text):
    return text.rstrip('\n') + '''

// DecodeItems is the items of the /api/v2 list that response holds.
func DecodeItems[T any](t testing.TB, response *httptest.ResponseRecorder) []T {
	t.Helper()
	list := DecodeBody[struct {
		Items []T `json:"items"`
	}](t, response)
	if list.Items == nil {
		t.Fatalf("response body %q holds no items", response.Body.String())
	}
	return list.Items
}
'''


FILES = {h: {D + 'api/apitest/server.go': server_go} for h in HEADS}
