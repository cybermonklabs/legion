-- replaces: 0148_asks_anchor_artifact_id.up.sql sha256:0e69b6277c5cb95a0fde7328004666d14b258295fc9959b145df94b1f68650d7
-- replaces: 0148_asks_anchor_artifact_id.up.sql sha256:8f3984acfdb27d5417087c38aa5d14df009261eafc0f8b71adec1ec030891a2c
-- replaces: 0148_asks_anchor_artifact_id.up.sql sha256:1515596d9efb8bd1f05ab8f685b125884bfc882d604b515c790ebd95e3436c99
create index asks_anchor_artifact_id on asks ((case when anchor->>'artifact_id' ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (anchor->>'artifact_id')::uuid end)) where anchor is not null;
