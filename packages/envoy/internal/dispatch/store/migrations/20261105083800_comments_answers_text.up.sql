-- replaces: 20261105083800_comments_answers_text.up.sql sha256:9d839526008070cb3dcda163e267e60d66ec0543d6c0d4e539f03ad57c08a76c
-- replaces: 20261105083800_comments_answers_text.up.sql sha256:a2a6629adc7a324af95aff8c02c08002001071e48b53aa70a6fd8456f4113947
-- replaces: 20261105083800_comments_answers_text.up.sql sha256:440c667e12e46cb845e8300f3cf13ce320e48fad53c87597dfee3698ed56d8ac
-- replaces: 20261105083800_comments_answers_text.up.sql sha256:8a33e9c656a750e8e7d091a142dc8becf2730f6937d0d9f2d47502597e439f2f
-- Rolling Dispatch back past it is an image rollback alone;
-- `20261105014808_comments_answers.down.sql` is the by-hand script that also drops the column,
-- which loses which comment each reply answered.
create index comments_answers_text on comments ((answers::text)) where answers is not null;
