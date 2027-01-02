#!/bin/sh
# A description is one line of a generated API file: cut at its sentences and clauses, a diff shows only what changed in it.
sed -E 's/([.;,:]) /\1 \n/g' "$1"
