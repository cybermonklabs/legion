-- replaces: 0062_search_reindex.up.sql sha256:cb925cf841bd4345d1be89daf4e9086cdd93ead5f6abf6a36eacfcddcdb8c3e3
-- replaces: 0062_search_reindex.up.sql sha256:bd8fe3cc8bac55ad96b681aa8045dd4da0e3e409e7f18358e40304d9b6e68e18
-- replaces: 0062_search_reindex.up.sql sha256:2ee248627cf339b8ff071861cfa30af7f386fdccc9677273e69e1947a8df7cc3
update issues set title = title where title ~ '(?:[A-Za-z0-9.-]+_){16}';
update artifact_versions set markdown = markdown where markdown ~ '(?:[A-Za-z0-9.-]+_){16}';
update comments set body = body where body ~ '(?:[A-Za-z0-9.-]+_){16}';
update asks set question = question
 where (question || ' ' || ask_search_suffix(options, answer)) ~ '(?:[A-Za-z0-9.-]+_){16}';
update messages set body = body where body ~ '(?:[A-Za-z0-9.-]+_){16}';
