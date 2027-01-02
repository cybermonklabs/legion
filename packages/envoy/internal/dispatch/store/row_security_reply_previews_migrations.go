//go:build testhooks

package store

import "slices"

const replyPreviewKeysMigration = "20270101161000_reply_event_keys"

const replyPreviewKeysHead = `-- ` + replyPreviewKeysMigration + `.up.sql: the event of a reply takes the keys of the message that it answers, because it holds
-- the first words of that message in reply_body. The reply itself holds none of them where it quotes nothing.
-- Replacing a function locks no table. The events from before keep their keys here, because events is the largest table: the
-- step messages_reply_previews of the key fill walks the messages in its place and adds what is missing. Its row in key_fills
-- is unfinished, so that no build takes the key fill for done before that step has run.
set local lock_timeout = '500ms';
insert into key_fills (table_name) values ('` + replyPreviewsStep + `') on conflict (table_name) do nothing;
`

func beforeReplyPreviews(source RowSecurityList) RowSecurityList {
	classes := beforeEventTypes(cloneRowSecurityClasses(source), milestoneRecordType, testReportRecordedEventType)
	events := classes["events"]
	events.Targets = slices.DeleteFunc(events.Targets, isAnsweredMessage)
	classes["events"] = events
	return classes
}

func contentBeforeReplyPreviews() RowSecurityList {
	return contentOnlyRegistry(withDeclaredSurfaces(beforeJoinedStage(beforeReplyPreviews(RowSecurityClasses))))
}

// RowSecurityReplyPreviewsSQL renders the stamp that gives the event of a reply the keys of the message whose first words it
// holds.
func RowSecurityReplyPreviewsSQL() (string, error) {
	changed, err := changedStatements(contentBeforeReplyPreviews(), beforeEventTypes(contentNewestRegistry(), milestoneRecordType, testReportRecordedEventType))
	if err != nil {
		return "", err
	}
	return replyPreviewKeysHead + changed, nil
}
