-- Until when the merge window makes no new success at the attempt's head, since a create whose
-- answer was lost may still become a run at GitHub until then. It is kept apart from observe_after,
-- which schedules the head's next read and which a retry or the head's absence rewrites, and the
-- head's absence keeps it. Additive: the release before names its columns of
-- merge_window_post_attempts and never reads this one, and a nullable column with no default is a
-- catalog change that rewrites no row.
alter table merge_window_post_attempts add column success_held_until timestamptz;
