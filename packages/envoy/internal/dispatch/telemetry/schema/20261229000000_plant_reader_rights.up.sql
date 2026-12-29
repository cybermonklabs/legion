GRANT ON CLUSTER events SELECT ON events.bus TO legion_reader;

ALTER ROLE legion_dispatch_reader ON CLUSTER events DROP SETTINGS max_result_rows;
