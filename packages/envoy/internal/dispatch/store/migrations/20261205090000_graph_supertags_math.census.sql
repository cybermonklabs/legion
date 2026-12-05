-- Only migrations write these type nodes. Primary-key updates move the eight
-- type versions from 14 to 15 and the thirteen still-staged elements to
-- creatable_since 16. No existing content changes.
select 0
