-- events.pull_request_reviews keeps the last Legion footer of a review's body (INFRA-9191).
-- 20261222150032_review_rounds kept the first, so a review whose text quotes an earlier footer, a
-- reply that cites the round before, was read as the quoted session, head and entry. The footer
-- that ends the body is the one its writer added: Legion's own readers took the last one (intake's
-- lastLegionFooter before v34), as an outside reader of the review App's footer does.
--
-- A DEFAULT is computed at the insert, so the change reaches rows inserted from now on: a row stored
-- before it keeps the first footer. Running this file again sets the same DEFAULT.
ALTER TABLE events.pull_request_reviews
    MODIFY COLUMN footer String DEFAULT arrayElement(
        extractAll(JSONExtractString(payload, 'body'), '<!--\\s*legion:\\s*(\\{[^<>]*\\})\\s*-->'), -1);
