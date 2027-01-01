-- replaces: 20261218084107_merge_window_repositories_branch_rules.up.sql sha256:36b854e807d2de78b28419f7b5fce60fba7f606b1f22f97ccb0ee9ed83da0e83
-- replaces: 20261218084107_merge_window_repositories_branch_rules.up.sql sha256:eea06f40254b609fed5e454b52a2ce2c66982914204c75bb54715fecf167c8f0
alter table merge_window_repositories
    add column required_check_apps jsonb,
    add column merge_queue boolean;
