-- A browser Send stores its request key with the message for the author's transcript.
-- Existing messages and other writers leave it null.
alter table messages add column send_request_key text;
