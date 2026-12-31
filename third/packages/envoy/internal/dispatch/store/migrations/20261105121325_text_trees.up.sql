-- replaces: 20261105121325_text_trees.up.sql sha256:1757669b83781fc03f289ca79a217115b88cf415994f56831b68686fb8ad8190
-- replaces: 20261105121325_text_trees.up.sql sha256:77b35b05446f3e6f71affa8299c1b8dc7f3fbf65803b86d1c48f0eb71be4bb4a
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
