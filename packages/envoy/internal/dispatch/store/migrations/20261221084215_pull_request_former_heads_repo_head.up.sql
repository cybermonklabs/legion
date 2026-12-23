-- pgmigrate:non-transactional
-- 20261221084215_pull_request_former_heads_repo_head.up.sql
--
-- The index behind the former-head probes of the CI repair's view (ci_repair_needs,
-- 20261220011500_ci_stub_rows): askable takes a head that is a former head of an open pull request,
-- and quiet_heads leaves such a head out, so each asks whether this head of this repository is a
-- former head. cievents.Read asks for one head at a time (headGaveUp), once for each place the view
-- reads askable or quiet_heads. pull_request_former_heads has its primary key (repo, number,
-- head_sha) and pull_request_former_heads_spelled (lower(repo), number), and a head alone descends
-- neither: each probe walked the primary key by head_sha, over every former head of every pull
-- request (TestTheReadOfOneHeadsGiveUpsReadsOnlyThatHeadsRows). This index is keyed as the probes
-- ask, lower(repo) then head_sha, as pull_request_heads_repo_head is.
--
-- It is built concurrently, outside the runner's transaction: each push to an open pull request
-- writes the table and each close deletes from it, and a concurrent build takes SHARE UPDATE
-- EXCLUSIVE, which no ordinary read or write waits on. It is a performance index: no constraint and
-- no later migration depends on it. A failed build leaves an INVALID index of this name, which the
-- runner drops with DROP INDEX CONCURRENTLY and builds again on its next attempt or boot.
create index concurrently if not exists pull_request_former_heads_repo_head
    on pull_request_former_heads (lower(repo), head_sha);
