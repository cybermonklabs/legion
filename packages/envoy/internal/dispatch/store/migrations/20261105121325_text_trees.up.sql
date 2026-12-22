-- replaces: 20261105121325_text_trees.up.sql sha256:1757669b83781fc03f289ca79a217115b88cf415994f56831b68686fb8ad8190
-- replaces: 20261105121325_text_trees.up.sql sha256:77b35b05446f3e6f71affa8299c1b8dc7f3fbf65803b86d1c48f0eb71be4bb4a
--
-- 20261105121325_text_trees.up.sql — the display tree of every stored text, so a read serves
-- stored bytes instead of reading the markdown again.
--
-- sjawhar/legion#2712 (INFRA-635): a response to a caller that sends `Dispatch-Trees: 1` carries
-- the display tree of every stored text it answers with (api's displayTreesHeader), and until
-- this migration every one of those trees was read from the markdown on the request, kept only
-- in a byte-bounded LRU in one process's memory (pmdoc.DisplayCacheBytes, displayCacheBound),
-- which a restart loses. A tree stored here outlives the process.
-- API writes that call `api.storeTreesDetached` hand its insert to background work after
-- commit and answer without waiting. Document-version writes collected by `docs.Ledger`
-- instead attempted the insert synchronously after the version transaction committed, before
-- `Ledger.Commit` returned, until a later release (PR #10284) took the tree store out of the
-- Ledger: a version's tree is stored by its first display read (api/text_trees.go,
-- displayTreeReader.storeOf). Tree storage is optional: a read missing its tree from both the
-- cache and the table parses the markdown and answers the same bytes.
--
--   sum         the SHA-256 of the text, exactly as pmdoc keys its own cache of the trees it reads
--               (displayCacheKey). Keying on the text rather than on the row that holds it means a
--               quoted reply, a question an edit carried over and two identical option labels
--               share one row, and that a text written twice is read once.
--   mode        the display mode the tree was read in (pmdoc.DisplayMode). This migration shipped
--               with two: pmdoc.DisplayLatest (0) and pmdoc.DisplayVersion (1). The column has no
--               check on its value, so pmdoc.DisplayBody (2), added later for bodies, needed no
--               migration (package texttrees). Each reading of one text is its own tree
--               (pmdoc.ReadForDisplay), so the mode is part of the key.
--   version     pmdoc.DisplayTreeVersionNow(), the display parser version of the build that read
--               it. A stored tree is served only while the version that stored it stands at the
--               number the reading build holds, so a change to what a reader is shown raises that
--               number and every tree stored under the old one is simply never read again.
--   tree        the encoded tree, the bytes pmdoc.DisplayJSON answers, which is what a read puts in
--               the response: a hit copies them and parses nothing.
--
-- One row holds one whole text's tree, never one block's: a reader is given the tree of the text
-- it reads, and a tree cut per block would have to be joined on every read.
--
-- text_tree_rebuild is the background pass's own record, one row per display parser version: how
-- far through the stored texts that version's pass had reached (through) when this migration
-- shipped, and whether it has finished (done). Since 20261210035042, through is the moment the
-- pass's row was written, the bound below which the pass reads texts, and the kind and the last
-- key the pass stored say how far it has reached (texttreefill's fillVersion and openCursor). It
-- holds no row until a pass writes one.
--
-- One index beside the primary key, on version alone. A read names the whole key - the version,
-- and the sum and mode of each text it asks for (texttrees' readKeysQuery) - and reads the
-- primary key by its leading column. Until text_trees was partitioned (20261221081302), the
-- background retention deleted the rows of every version it did not keep, in version order and
-- bounded batches, and the primary key leads on sum, so that delete used this index instead.
-- Since then this table is the partition text_trees_legacy, and this index is its copy of
-- text_trees_by_version. Retention now reads its bound from texttreefill's retainBoundQuery and
-- drops each partition whose versions are all below it, reading none of their rows
-- (store.DropTextTreePartitionsBelow).
--
-- Two new tables, nothing altered: the release before this one neither reads nor writes them, so
-- it rolls beside this one and reads and writes this schema as it always did
-- (`internal/dispatch/store/README.md`). No existing row is read, refused or rewritten, and
-- rolling back past it is an image rollback alone.
-- replaces: 20261105121325_text_trees.up.sql sha256:78e0c8d1efe106f20f537e25107852113e9cf58b229d88cb9d3138bc0663a548
-- replaces: 20261105121325_text_trees.up.sql sha256:36033b5d101ec4526c3d865f2d3f3b605015618492fe68cae0b5bf70163ab589
-- replaces: 20261105121325_text_trees.up.sql sha256:5a92152c866e561ea2552ba94e88b59c2c000bb2d605bdd651be04855e3bbf1d
-- replaces: 20261105121325_text_trees.up.sql sha256:4d3ca98493724a36464bdd7000e139a20c7367652e9f17e6fe38e4b22e8f82cc
-- replaces: 20261105121325_text_trees.up.sql sha256:851a754aad280ad2ca3591d3de95d733b55e77781d72c01eb3e9e921a86cf35f
-- replaces: 20261105121325_text_trees.up.sql sha256:ce4ea4c02064c45791c000374b90e8bd644482d8e454ccefea29a90cbc9772b5
-- replaces: 20261105121325_text_trees.up.sql sha256:ab0f34bf89c77f4da7e81f891a33a59beba0adb19c766240b59c5d3a441d47ab
create table text_trees (
    sum bytea not null,
    mode smallint not null,
    version integer not null,
    tree bytea not null,
    created_at timestamptz not null default now(),
    primary key (sum, mode, version)
);

create index text_trees_version on text_trees (version);

create table text_tree_rebuild (
    version integer primary key,
    through timestamptz not null,
    done boolean not null default false
);
