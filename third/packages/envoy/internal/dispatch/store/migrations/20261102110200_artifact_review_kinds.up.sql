-- replaces: 20261102110200_artifact_review_kinds.up.sql sha256:2efb11e4399559eb73095eaf38530ddd349c126f46f791a01ada3785b0b90139
-- replaces: 20261102110200_artifact_review_kinds.up.sql sha256:b4dc0abb14b7ea55e6e46720f100f6b528f1add8d56fc361d09fa20be0cbac08
-- replaces: 20261102110200_artifact_review_kinds.up.sql sha256:117c1c08c5b39ca7964f436beaca1b2a0490c5cdcb4424e666b7338b3f02d643
alter table artifact_reviews
    add column kind text not null default 'person'
        constraint artifact_reviews_kind_check check (kind in ('person', 'plan_review'));
