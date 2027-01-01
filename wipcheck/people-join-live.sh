#!/usr/bin/env bash
# people-join-live.sh: the two repaired live cases, then every sign-in case and its faults
bash wipcheck/people-f4b-live.sh; a=$?; bash wipcheck/people-f4-fourcases.sh; b=$?; printf 'JOIN_LIVE_EXIT %d %d\n' "$a" "$b"; [ "$a$b" = 00 ]
