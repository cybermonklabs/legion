package refs

//lockwaits:exempt ["one_source_seed.go", "oneSourceSeedCursorQuery", "select kind, after_id::text from refs_one_source_seed_cursor where done_at is null order by position limit 1 for update", "a row lock whose answer its caller reads"]
//lockwaits:exempt ["one_source_seed.go", "SeedOneSourceBatch", "select kind, after_id::text from refs_one_source_seed_cursor where done_at is null order by position limit 1 for update", "a row lock whose answer its caller reads"]
