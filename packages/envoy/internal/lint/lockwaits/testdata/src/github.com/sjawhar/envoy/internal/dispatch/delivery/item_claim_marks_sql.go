// Package delivery holds the text of a function that a migration installs.
package delivery

const settleMarksSQL = `create function settle_marks(p_repo text) returns void language plpgsql as $$
begin
    perform 1 from pull_request_items where repo = p_repo for update;
    delete from pull_request_item_claim_marks where repo = p_repo;
end $$` // allowed: a migration installs it, and the server never sends it
