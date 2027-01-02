#!/bin/bash
export GIT_OPTIONAL_LOCKS=0
export GIT_ALTERNATE_OBJECT_DIRECTORIES=/legion/scratch/tmp/merger-push.git/objects
exec git -C /legion/scratch/tmp/reviewer/mini.git "$@"
