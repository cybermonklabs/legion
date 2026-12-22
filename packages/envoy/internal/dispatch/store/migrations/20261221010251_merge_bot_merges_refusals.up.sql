-- What the merge journal (merge_bot_merges) records of a row's refusal and of its failure post, so
-- its readers need not read them from the words of refused_reason:
--   refused_kind       the kind of the row's refusal, one of mergebot.RefusalKinds, '' for none:
--                      github_refused (GitHub refused the bot's merge call), stack_merge_failed
--                      (GitHub failed the merge of the unit's stack) or merged_outside_landing
--                      (every layer merged, but not as the bot's merge lands it, so the merge is
--                      none of the bot's). refused_reason keeps the refusal's words.
--   refused_at         when the bot recorded the refusal, null where it recorded none.
--   failure_posted_at  when the bot recorded merge-bot failure posted on each of the row's heads
--                      that did not merge (action failure_posted), null where it recorded none.
--
-- Each row an earlier release refused takes its kind from the words that release wrote. Three
-- writers wrote them, and each wrote its own way: GitHub's refusal of the merge call as GitHub
-- worded it, GitHub's failure of a stack merge after 'GitHub failed the stack merge of #',
-- and a merge that is none of the bot's after 'merged outside the landing: '. No release recorded
-- the time of a refusal or of a failure post, so those rows keep null for both.
--
-- One constant-default column with its check and two nullable columns, and an update of the
-- refused rows, which the journal holds a few of a day. The release before this one neither reads
-- nor writes the new columns, and its writes name their columns, so it rolls beside this one
-- (internal/dispatch/store/README.md, "Rolling releases"): a refusal it records during the roll
-- keeps refused_kind '' beside its refused_reason until this release records the same refusal
-- again (mergebotstore.Store.RefuseMerge), and its times stay null; the journal route says so.
-- Rolling back needs only the image.
alter table merge_bot_merges
    add column refused_kind text not null default ''
        check (refused_kind in ('', 'github_refused', 'stack_merge_failed', 'merged_outside_landing')),
    add column refused_at timestamptz,
    add column failure_posted_at timestamptz;

update merge_bot_merges set refused_kind = case
        when refused_reason like 'merged outside the landing: %' then 'merged_outside_landing'
        when refused_reason like 'GitHub failed the stack merge of #%' then 'stack_merge_failed'
        else 'github_refused'
    end
where refused_reason <> '';
