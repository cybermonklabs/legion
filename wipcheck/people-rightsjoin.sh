#!/usr/bin/env bash
# people-rightsjoin.sh: the list of rights from this tree, then the packages and live tests of both sets with that list
bash wipcheck/people-rightslist.sh; a=$?; bash wipcheck/people-round6.sh; b=$?; echo "RIGHTSJOIN_EXIT $a $b"; exit $((a+b))
