#!/bin/bash
# show.sh <file> [n]: a go test output without route lists and migration lines
grep -vP '^\s+(GET|PUT|POST|PATCH|DELETE) /|built an index in the step|pgmigrate:|testdb: took|^=== |^\d{4}/\d\d/\d\d ' "$1" | cut -c1-420 | head -n ${2:-60}
