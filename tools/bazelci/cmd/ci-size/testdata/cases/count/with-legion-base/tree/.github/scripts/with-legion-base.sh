#!/usr/bin/env bash
name=$1
shift
export "$name=$LEGION_BASE_SHA"
exec "$@"
