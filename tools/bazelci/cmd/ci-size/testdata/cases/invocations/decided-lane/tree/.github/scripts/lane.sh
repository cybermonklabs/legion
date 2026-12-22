#!/bin/bash
set -euo pipefail
lane=$1
stack=$2
case "$lane" in
  pull-request)
    projects="--project=chromium --project=stub"
    lane_grep="--grep=(^|\\s)@pr(\\s|$)"
    ;;
  full)
    projects="--project=chromium --project=firefox
    --project=stub"
    lane_grep=""
    ;;
  *) exit 1 ;;
esac
stack_projects=()
for project in ${projects//$'\n'/ }; do
  case "$project" in
    --project=stub*) [ "$stack" = stub ] || continue ;;
    *) [ "$stack" = real ] || continue ;;
  esac
  stack_projects+=("$project")
done
projects=${stack_projects[*]}
read -r -a project_args <<< "${projects//$'\n'/ }"
grep_args=()
[ -z "$lane_grep" ] || grep_args=("$lane_grep")
bunx playwright test --config e2e/playwright.config.ts "${project_args[@]}" "${grep_args[@]}"
