-- A user of legion_reader with no settings of its own can read but change nothing (readonly = 1), and its
-- query may change the settings listed here. ClickHouse refuses a change to another setting (READONLY,
-- 164) at the top level of a query, except those that it leaves to every read-only query, such as the
-- database and the output format. In a subquery or a WITH it leaves such a change out with no error.
-- It merges these with the settings of the user, of its profile and of its other roles, which can override
-- them. The list holds what the reader client needs to change. MODIFY SETTINGS keeps the role's other
-- settings, and a value or a limit that the role already has for a listed one; ADD SETTINGS would drop
-- those. It may run again. The schema login holds ALTER ROLE on this role.
ALTER ROLE legion_reader ON CLUSTER events MODIFY SETTINGS readonly = 1,
    log_comment CHANGEABLE_IN_READONLY, max_execution_time CHANGEABLE_IN_READONLY,
    max_memory_usage CHANGEABLE_IN_READONLY, max_threads CHANGEABLE_IN_READONLY,
    output_format_json_quote_64bit_integers CHANGEABLE_IN_READONLY;
