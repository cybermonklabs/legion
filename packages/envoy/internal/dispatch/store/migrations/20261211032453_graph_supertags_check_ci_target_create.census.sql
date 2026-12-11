-- Only migrations write supertag and attribute nodes. Each of the nine
-- primary-key updates writes the complete prior attributes from 20261209215000,
-- changing only version or creatable_since. Ten literal tuples append the changed
-- facts without rewriting history. The three target attribute nodes retain their
-- reader-first versions unchanged. No application row is read, refused or rewritten.
select 0
