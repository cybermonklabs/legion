package store

import (
	"fmt"
	"maps"
	"strings"
)

// conversationParty starts the two parties that stand for the readers of an agent's conversation: the agent itself and
// each reader of its project. A graph node names those whom its reader has to be allowed to see as "session:<id>", so
// these have a name of their own.
const conversationParty = "conversation:"

func (t RowSecurityTable) unseenRecipientStep() string {
	if !t.reachesUnseen {
		return ""
	}
	return fmt.Sprintf("  if new.recipient_decided = '%s' then\n    select named.recipient_project, named.recipient_person into new.recipient_project, new.recipient_person from public.dispatch_recipient_keys((%s)::text, false) named;\n  end if;\n", RecipientUnseen, t.Recipient)
}

func (t RowSecurityTable) decidedRecipient(column string) string {
	if !t.reachesUnseen {
		return column
	}
	return fmt.Sprintf("case when t.recipient_decided is distinct from '%s' then %s end", RecipientUnseen, column)
}

func (t RowSecurityTable) unseenRecipientReaders() string {
	if !t.reachesUnseen {
		return ""
	}
	return fmt.Sprintf(" union all select unnest(array['%[1]ssession:' || substring(%[2]s from 9), coalesce('%[1]sproject:' || t.recipient_project, 'person:' || t.recipient_person)]) as person where t.recipient_decided = '%[3]s'", conversationParty, t.Recipient, RecipientUnseen)
}

func (t RowSecurityTable) threadReader(party string) string {
	reader := party + " like 'person:%'"
	if t.reachesUnseen {
		reader = "(" + reader + " or " + party + " like '" + conversationParty + "%')"
	}
	return reader
}

// beforeUnseenReaders gives the classes of a stage in which a message to an agent that its writer may not see reaches the
// writer alone.
func beforeUnseenReaders(source RowSecurityList) RowSecurityList {
	classes := maps.Clone(source)
	if messages, found := classes["messages"]; found {
		messages.reachesUnseen = false
		classes["messages"] = messages
	}
	return classes
}

const viewerPartiesSQL = `create or replace function public.dispatch_viewer_parties() returns text[]
language sql stable parallel safe
as $$ select %s $$;
`

const viewersPerson = "array_remove(array['person:' || public.dispatch_viewer_person()], null)"

var viewersConversations = "array_remove(array['person:' || public.dispatch_viewer_person(), '" + conversationParty + "session:' || public.dispatch_viewer_session()], null)\n    || array(select '" +
	conversationParty + "project:' || project from unnest((select public.dispatch_viewer_projects())) project)"

func (l RowSecurityList) messagesStampSQL() (string, error) {
	stamp, err := l.stampSQL("messages")
	if err != nil {
		return "", err
	}
	function, _, found := strings.Cut(stamp, "\ncreate or replace trigger ")
	if !found {
		return "", fmt.Errorf("row security: the stamp of messages holds no trigger")
	}
	return function + "\n", nil
}

// RowSecurityUnseenReadersSQL renders the stamp that names the readers of an agent's conversation on a message whose
// writer may not see the agent, and the parties that a reader brings.
func RowSecurityUnseenReadersSQL() (string, error) {
	stamp, err := withMessages(RowSecurityClasses).messagesStampSQL()
	if err != nil {
		return "", err
	}
	return `-- A message to an agent that its writer may not see reaches the agent. Where the writer's credential gives the message a
-- project, its readers read it, as before. Where it gives none, the message had its writer as its only reader. It names the
-- agent and the readers of the agent's project besides now, or the agent's one user where it has no project, and a reader
-- brings both names. What the writer learns stays the same: the message's keys are in no answer.
--
-- No row has to be stamped again. Only a writer who may not see every agent leaves such a message, and there is none
-- before a project is private or a person is limited.
` + fmt.Sprintf(viewerPartiesSQL, viewersConversations) + stamp, nil
}

const unseenReadersDownHead = `-- Restores both functions as they were. It deletes its version row so the next upgrade applies the migration again.
-- Run it only while no message has recipient_decided = 'unseen' and a recipient_project: the stamp that it restores gives
-- that project to such a message on its next edit, and then its writer no longer reads it.
`

const unseenReadersDownTail = "delete from public.schema_migrations where version = 20270101090000;\n"

// RowSecurityUnseenReadersDownSQL renders both as they were before.
func RowSecurityUnseenReadersDownSQL() (string, error) {
	stamp, err := beforeUnseenReaders(withMessages(RowSecurityClasses)).messagesStampSQL()
	if err != nil {
		return "", err
	}
	return unseenReadersDownHead + fmt.Sprintf(viewerPartiesSQL, viewersPerson) + stamp + unseenReadersDownTail, nil
}
