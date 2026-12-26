#!/usr/bin/env bash
exec /usr/bin/python3 -B "${BASH_SOURCE[0]%/*}/lifecycle_proof.py" _child "$@"
