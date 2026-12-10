-- Two constant-default protocol columns rewrite no row. The two BEFORE INSERT triggers and
-- their functions run only for subsequent arrivals. No existing row is refused or rewritten.
select 0;
