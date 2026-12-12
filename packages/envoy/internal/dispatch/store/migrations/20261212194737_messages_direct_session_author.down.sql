-- Run by hand outside a transaction, before rolling back 20261212194737.
drop index concurrently if exists messages_direct_session_author;
