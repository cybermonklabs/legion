-- The rollback an operator runs by hand: the record of the embeddings pass goes with its table, and
-- a pass of a later boot that runs the up file again starts from its first owner.
drop table embeddings_copy;
