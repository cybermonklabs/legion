-- replaces: 20261117100007_issue_filings.up.sql sha256:5e5ffebf5690ab424b38b6817b0689935d5e4ba43ff35ea78fbd7021bff93dac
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
