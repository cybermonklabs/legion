-- ref_tuples_stored is a new table: it holds no row, and its foreign key to refs refuses none, since
-- no row of it exists to name a refs row that is not there. No existing row of refs is read,
-- refused or rewritten. The number of existing rows this migration would refuse or rewrite is
-- therefore 0, whatever refs holds.
select 0;
