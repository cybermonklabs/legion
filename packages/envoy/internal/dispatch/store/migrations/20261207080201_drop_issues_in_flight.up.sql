-- pgmigrate:non-transactional
-- replaces: 20261207080201_drop_issues_in_flight.up.sql sha256:a743c5c63f8f9bdabcb74b0432a937486d8ce16be7446f4eabe92d7330804dd3
-- replaces: 20261207080201_drop_issues_in_flight.up.sql sha256:da7c6e94403dc218dec2f65287a60877a59a3de465d8d37f34b56f55a838c624
-- replaces: 20261207080201_drop_issues_in_flight.up.sql sha256:16bc370a30e98a9318f68e71beefc57f768f915987d4e8c83ad8761bda61a2b3
-- The priorities read uses issues_in_flight_projects, which adds project_key to the index entry.
drop index concurrently if exists issues_in_flight;
