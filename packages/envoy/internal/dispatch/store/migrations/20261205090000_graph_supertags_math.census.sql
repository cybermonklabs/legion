-- Only migrations write these type nodes. The preceding type migration leaves
-- the exact attributes used here. Primary-key updates change version 14 to 15
-- and keep every staged element uncreatable at 16. No existing content changes.
select 0
