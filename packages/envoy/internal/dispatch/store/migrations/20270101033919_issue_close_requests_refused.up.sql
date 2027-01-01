-- pgmigrate:non-transactional
-- 20270101033919_issue_close_requests_refused.up.sql: the index through which a write that changes an
-- input of the close check finds the refused closes (store.OweCloseInputs).
--
-- Each such write, as a document append or a pull request's webhook, reads the refused close
-- requests of the issues it reaches. Without this index it reads every close request. The predicate
-- is the read's own condition on the outcome, word for word, so that the planner can prove that the
-- index serves it. A closed or already_closed request writes no entry.
--
-- The build is concurrent, since close requests take writes while the daemon asks for closes. A
-- failed build leaves an INVALID index of this name, which the runner drops and builds again on the
-- next attempt.
create index concurrently if not exists issue_close_requests_refused
    on issue_close_requests (issue_key, revision) where outcome = 'refused';
