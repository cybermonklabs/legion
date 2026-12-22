#!/bin/bash
lane=$1
stack=$2
case $lane in
  pull-request) projects="--project=chromium --project=stub" ;;
  full) projects="--project=chromium --project=firefox --project=stub" ;;
esac
stack_projects=()
for project in $projects; do
  case "$project" in
    --project=stub*) [ "$stack" = stub ] || continue ;;
  esac
  stack_projects+=("$project")
done
cd packages/web || exit 1
bun x playwright test --config e2e/playwright.config.ts "${stack_projects[@]}" --workers 4
