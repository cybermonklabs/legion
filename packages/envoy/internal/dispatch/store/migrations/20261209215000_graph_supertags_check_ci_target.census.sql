-- Only migrations write supertag and attribute nodes. All nine existing nodes
-- updated here have their complete prior attributes from the preceding type
-- migrations, and each primary-key update changes only version or
-- creatable_since. The three new attribute IDs have no prior writer. The literal
-- tuple inserts append their new facts without rewriting history. This migration
-- reads no application row and refuses or rewrites no existing document.
select 0
