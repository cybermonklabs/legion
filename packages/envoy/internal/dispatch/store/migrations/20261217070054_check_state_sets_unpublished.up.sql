-- replaces: 20261217070054_check_state_sets_unpublished.up.sql sha256:3398aab0aa0e3e05b44ef0abff412de7508d82e852d699255a07ae855f39363c
-- replaces: 20261217070054_check_state_sets_unpublished.up.sql sha256:19f1d0daeff913813ee149fbaa769f02ece0cb5d6e2d09e2dab08975d17d8ffa
-- squawk-ignore require-concurrent-index-creation
create index check_state_sets_unpublished on check_state_sets (issue_key) where event_seq = 0;
