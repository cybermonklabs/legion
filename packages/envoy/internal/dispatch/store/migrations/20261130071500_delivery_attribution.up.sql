-- 20261130071500_delivery_attribution.up.sql
--
-- A cache of each pull request's resolved attribution candidates, which the eval day-row
-- refresher's reads of the delivery days compute again (dispatch://INFRA-2918, the naming at ten
-- times the rate; the architect's conditions, dispatch://INFRA-2918/comment/17575d24-37ac-440d-aede-e2674bb4df52).
--
--   delivery_attribution
--                      one row per pull request whose candidates a refresher page resolved
--                      (delivery.Attributor.ResolvedCandidates): statement, the stamp of the
--                      statement it resolved them by (delivery.Attributor.ResolvedStamp, its
--                      rename pairs spliced in); inputs, the md5 of the pull request's row of the
--                      columns the statement reads (its url and its six candidate sources) and of
--                      each external link its two link sources read, by issue, URL and row version
--                      (delivery.Attributor.LinkMatchSQL); issues, each issue those sources and
--                      links name and each issue above one of them up its parent chain, with the
--                      row version (xmin) it held when the candidates were read, '' for an issue no
--                      row holds; and candidates, the answer, null where the statement answered
--                      none (the pull request's inputs are not stored). A row goes with its pull
--                      request, and moves with a rename of its repository.
--
-- The pull request and issue rows stay the truth: a reader (evals' attribution_cache.go, the
-- refresher's naming alone) reuses a row only where its statement, its inputs and the version of
-- every issue it names stand as stored, and computes the candidates again where any differs, no
-- row is held, or the read fails. The table is new: the release before this one neither reads nor
-- writes it, so it serves beside this one while the release rolls, and a write of a pull request,
-- an issue or an external link by either release moves a row version or the inputs that the next
-- read compares.
-- The census answers 0.
--
-- The way back is an image rollback alone. By hand, with no process of this release serving, the
-- block below also takes the schema back: the next pages compute every attribution, as the
-- release before did, and its last statement makes the next boot of this release apply this
-- migration again.
--
-- drop table delivery_attribution;
-- delete from schema_migrations where version = 20261130071500;
create table delivery_attribution (
    repo text not null,
    number integer not null,
    statement text not null,
    inputs text not null,
    issues jsonb not null,
    candidates jsonb,
    primary key (repo, number),
    foreign key (repo, number) references delivery_pull_requests (repo, number) on delete cascade on update cascade
);
