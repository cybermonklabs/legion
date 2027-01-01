package store

import "strings"

const documentRoomState = "doc_room_state"

const documentRoomStateHeader = `-- A row of doc_room_state stores its document's project, its owner and the people it is meant for.
--
-- The row says where the document stands now, so its keys follow the document. With older keys, a reader in the document's
-- new project would not find the row, and would take the history for one that was never replaced. The row of a removed
-- document outlives the document and keeps the keys that it had.
--
-- The owner stands in owner_key here, because the table's own column owner names the server process that holds the document.
--
-- The columns have no default: an earlier build writes without them. A row from before gets its keys from its next write
-- or from the key fill.
--
-- The functions come first, because they lock no table. The rest locks doc_room_state alone, which each save of a document
-- writes, so the saves wait no longer than the lock_timeout.
set local lock_timeout = '1500ms';
`

const documentRoomStateColumns = `alter table public.doc_room_state add column project_key text, add column owner_key text, add column parties text[];

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (project_key, owner_key, parties) on public.doc_room_state to dispatch_reader;
  end if;
end
$$;
`

// RowSecurityDocumentRoomsSQL renders the keys of doc_room_state and the function that passes a document's keys on to it.
func RowSecurityDocumentRoomsSQL() (string, error) {
	classes := contentOnlyRegistry(beforeAgreements(contentInstalledRegistry))
	stamp, err := classes.stampSQL(documentRoomState)
	if err != nil {
		return "", err
	}
	propagation, err := classes.propagateSQL("artifacts", activePropagationTables(classes))
	if err != nil {
		return "", err
	}
	const trigger = "create or replace trigger "
	stamps, triggers, _ := strings.Cut(stamp, trigger)
	passes, _, _ := strings.Cut(propagation, trigger)
	return documentRoomStateHeader + stamps + passes + documentRoomStateColumns + trigger + triggers, nil
}
