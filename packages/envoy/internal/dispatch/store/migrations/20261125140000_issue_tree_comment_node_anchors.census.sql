-- 20261125140000 creates comment_node_anchors, a new table that holds no row at this schema, with
-- its two indexes and its foreign key to comments, and nothing else: it refuses no row and rewrites
-- no value any reader had before it, and it reads no row of comments. It cannot name the table,
-- which does not exist when the census is taken. The number of existing rows this migration would
-- refuse or rewrite is therefore 0.
select 0
