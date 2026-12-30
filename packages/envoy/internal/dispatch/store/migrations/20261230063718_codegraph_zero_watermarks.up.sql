-- Empty initialized indexes have explicit zero watermarks. The widened check governs new writes without scanning the positive rows already stored.
alter table codegraph_index_watermarks
    -- squawk-ignore ban-drop-constraint
    drop constraint codegraph_index_watermarks_verified_sequence_check,
    add constraint codegraph_index_watermarks_verified_sequence_check
        check (verified_sequence >= 0) not valid;
