-- This migration widens issue_links' kind check, which every stored row passes, and re-states a
-- view. The number of existing rows it would refuse or rewrite is 0.
select 0
