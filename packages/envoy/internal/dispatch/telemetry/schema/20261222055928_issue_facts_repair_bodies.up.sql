-- events.issue_facts keeps the whole body of an `Affected at merge <commit>:` comment (INFRA-979,
-- LINUX-2194's R36). A spec change's issue gets one such comment for each merge of its pull
-- request: its first line names the merge commit, and the prover issues whose next step must first
-- merge that commit follow after a blank line. 20261222030000_issue_timeline kept the first line
-- alone, so the list was lost. The body's DEFAULT now keeps a comment whole when its first line is
-- such a record, as it keeps a `Stage started:`, `Stage ended:` or `Return <n>:` comment whole, and
-- every other comment's first line, at most 200 characters, as before.
--
-- A DEFAULT is computed at the insert, so the change reaches rows inserted from now on: a row stored
-- before it keeps its first line. REFERENCE.md gives the statements that fill the table again from
-- events.dispatch_events and events.dispatch_events_history, and that refill computes every stored
-- comment by this rule. Running this file again sets the same DEFAULT.
ALTER TABLE events.issue_facts
    MODIFY COLUMN body String DEFAULT if(type = 'comment.created',
        if(match(JSONExtractString(payload, 'body'), '^(Stage (started|ended): |Return [0-9]+:|Affected at merge [^\\s:]+:)'),
            JSONExtractString(payload, 'body'),
            leftUTF8(splitByChar('\n', JSONExtractString(payload, 'body'))[1], 200)), '');
