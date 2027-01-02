-- What the document editor's own code has already said of a document's texts, so that an upload does not
-- ask it again (package editortexts).
--
--   artifact_id  the document's artifacts row, whose delete takes this row with it.
--   written      the long texts of the document that the code wrote: it reads such a text, and writes the
--                same bytes again. A change inside one is read with the words around it alone. Each is a
--                line or a paragraph of at least blockcut.Large bytes, by its blockcut.Sum.
--   alike        the parts of uploads that read as the stored text in their place though they are spelled
--                otherwise, the newest last, by docupload.Reading.Alike. A later upload that has one of
--                them is not read there.
--
-- Each is a SHA-256 that holds the number of the code too, so a text of any other writer meets none of
-- them. A row is only ever a saving: what it lacks is read once more, and a sum that nothing meets does no
-- harm. The write of a version forgets the written texts that the document no longer has, where the
-- editor's code wrote one of its texts. Of alike the newest 256 stay.
--
-- This migration fills nothing: the command keep-editor-texts does. Its foreign key takes SHARE ROW
-- EXCLUSIVE on artifacts until the transaction commits, which waits for the writers of artifacts in
-- flight and for no read, bounded by the runner's lock_timeout. The release before this one neither
-- reads nor writes the table. Rolling back past this migration is an image rollback alone.
create table document_editor_texts (
    artifact_id uuid primary key references artifacts (id) on delete cascade,
    written bytea[] not null default '{}',
    alike bytea[] not null default '{}'
);

grant select (artifact_id, written, alike) on document_editor_texts to dispatch_reader;
