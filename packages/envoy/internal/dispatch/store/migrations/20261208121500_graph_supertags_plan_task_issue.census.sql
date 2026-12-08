-- The new plan_task/issue node is absent at this migration's position. Its tuples insert
-- under no unique key. The eight block-type nodes and check/ci_repo already exist, and nothing
-- but a migration writes them. The primary-key updates preserve their whole attributes except
-- the stated schema version and the still-staged creation boundaries. ask.waits_on_person,
-- installed by 20261203111020, stays true. No application row is read, refused or rewritten.
select 0;
