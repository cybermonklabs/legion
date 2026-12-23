-- 20261117100007_issue_filings.up.sql
-- replaces: 20261117100007_issue_filings.up.sql sha256:5e5ffebf5690ab424b38b6817b0689935d5e4ba43ff35ea78fbd7021bff93dac
--
-- The issues Legion sessions filed, one row per filed issue (dispatch://INFRA-2916, D5), for the
-- splitting eval to count by filing day and by class. The Legion facts consumer writes a row when
-- the filing's `issue.created` event reaches it, classified by the rule legion/metrics classifies
-- a filing by, so a read of the filings walks no event log.
--   issue_key       the filed issue, and the row's identity.
--   project_key     the project whose Legion session filed it: the project a phase worker's
--                   issue belongs to, or the controller's own project (legion.SessionTitle's
--                   OfProject). Splitting counts a filing for that project, wherever the filed
--                   issue lives, so an issue filed into another project is a filing of the
--                   filer's project, classified there, and no filing of the project holding it.
--   filed_at        when it was filed: the time of its `issue.created` event.
--   filer_role      the Legion role whose session filed it, or controller.
--   filer_issue     the issue that role was working, empty for the controller, which works none.
--   filer_phase     the phase the filer's issue was in when it filed, named by the word a table
--                   names it by (tablePhase in legion/metrics): the phase's own word, but merging
--                   for both of the merger's phases. It is empty where the issue's timeline holds
--                   no phase at that moment.
--   class           in_tree_at_design, in_tree_later, out_of_tree or by_the_controller, the four
--                   classes of legion/metrics. The check holds the column to them, so a filing
--                   counted under a class the evals do not list is refused rather than lost.
--   root_key        the root of the filed issue's tree as it stands now, which the consumer
--                   rewrites when that tree moves, as it does issue_facts.root_key, so the roots
--                   and children cuts read the tree of today and not the tree at the filing.
--   written_build   the build that wrote the filing (legionfacts.Deps.Build), '' on a filing no
--                   pass of the consumer wrote. The rule that decides whose filing an issue is
--                   lives in the build, so the build a project's record of its whole read names
--                   (issue_facts_computed.computed_build, 20261117100003) computes again every
--                   filing of that project another build wrote (legionfacts.otherBuildsFilings),
--                   as it does the rows of issue_facts.
-- issue_filings_day, (project_key, filed_at), is the read of one project's filings of one window
-- (legionfacts.ReadFilingsIn), for the splitting eval's day rows, which this release did not store.
-- issue_filings_filer, (project_key,
-- filer_issue) over the filings a phase worker made (a filer issue that is not the empty string;
-- the controller's name none), is the Legion facts consumer's read of the stored filings whose
-- filer's issue a pass recomputes (legionfacts' filingsToCompute), which a filing's class and
-- phase move with; that read carries the same predicate, so its plan proves the index without
-- the values it runs with. issue_filings_written_build, (project_key, written_build), is the read
-- of the filings another build wrote, taken as issue_facts_written_build is (20261117100000): two
-- ranges of each project, the filings whose writer sorts before the running build and those that
-- sort after it.
--
-- One new table: nothing existing is read or rewritten, and the release before this one neither
-- reads nor writes it, so the two builds roll together
-- (`internal/dispatch/store/README.md`). The foreign key to projects
-- takes SHARE ROW EXCLUSIVE on projects for the length of this transaction, which holds a project
-- write and no project read. Rolling back past it is an image rollback alone.
-- replaces: 20261117100007_issue_filings.up.sql sha256:336df9a718e748cacad602d4590ded9a8c6d0b0b97307bf5439925fbd1ef4d01
-- replaces: 20261117100007_issue_filings.up.sql sha256:673ad251efded64a9ce8e59c288bbeeee4ac994c5924b85e28b338f120be208b
-- replaces: 20261117100007_issue_filings.up.sql sha256:245784d290b25ea468c5dca9723be06f9861d49862db318b524c03194ea969b3
-- replaces: 20261117100007_issue_filings.up.sql sha256:c7a9f19cbfdf15a948e2345adafb788de3806c1271e147b20a6f6047149377d7
create table issue_filings (
    issue_key text primary key,
    project_key text not null references projects (key) on delete cascade,
    filed_at timestamptz not null,
    filer_role text not null,
    filer_issue text not null default '',
    filer_phase text not null default '',
    class text not null check (class in ('in_tree_at_design', 'in_tree_later', 'out_of_tree', 'by_the_controller')),
    root_key text not null default '',
    written_build text not null default ''
);
create index issue_filings_day on issue_filings (project_key, filed_at);
create index issue_filings_filer on issue_filings (project_key, filer_issue) where filer_issue <> '';
create index issue_filings_written_build on issue_filings (project_key, written_build);
