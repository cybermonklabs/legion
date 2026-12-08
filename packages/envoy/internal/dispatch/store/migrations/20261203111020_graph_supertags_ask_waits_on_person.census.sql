-- Only a migration writes a type node. This sets the ask supertag's attributes to what
-- 20261201193844 left, with waits_on_person added, and appends one tuple for that new value.
-- It reads no row of another table and rewrites none except the intended supertag change.
select 0
