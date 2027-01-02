-- pgmigrate:non-transactional
-- replaces: 20261210232943_check_results_id_text.up.sql sha256:145162b1aeb0c87210782b2ce33ac68cb8f575c20e52416aec54dbd7bbcdd796
-- replaces: 20261210232943_check_results_id_text.up.sql sha256:4b711e641df0508f204e1cc86c464884f0482b3e95344983d66b7a72e365a552
-- Serves loadResultNodes and the result arm of issueOfSQL when they look up a result by the text of its id.
create index concurrently if not exists check_results_id_text
    on check_results ((id::text));
