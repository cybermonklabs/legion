from pathlib import Path

work = Path(__file__).resolve().parent


def replace(text, old, new):
    assert text.count(old) == 1, old
    return text.replace(old, new)


check = (work / 'check-heading-next.sh').read_text()
check = replace(check, 'out=/work/heading-next-results', 'out=/work/heading-visible-results')
check = replace(check, '  env GIT_INDEX_FILE="$index" git apply --cached "$@" "$stage/heading-next.patch"', '''  if [[ $name == control ]]; then
    env GIT_INDEX_FILE="$index" git apply --cached "$stage/heading-next.patch"
    env GIT_INDEX_FILE="$index" git apply --cached "$stage/heading-visible-test.patch"
  else
    env GIT_INDEX_FILE="$index" git apply --cached "$stage/heading-visible.patch"
  fi''')
check = replace(check, 'control=$(prepare control --include="$spec")', 'control=$(prepare control)')
check = replace(check, '"$(<"$stage/heading-next.tree")"', '"$(<"$stage/heading-visible.tree")"')
check = replace(check, 'contains("Priority of CORE-1 P3")', 'contains("visible issue heading at 1024 px")')
check = replace(check, 'baseline did not isolate the missing priority control', 'control did not isolate the heading hidden at 1024 px')
check = replace(check, 'bazel run //:gazelle 2>&1 | tee "$out/gazelle.log" || phase=1\n', '')
(work / 'check-heading-visible.sh').write_text(check)

run = (work / 'run-heading-next.sh').read_text().replace('heading-next', 'heading-visible')
run = replace(run, 'heading-visible.patch heading-visible.tree check-heading-visible.sh', 'heading-next.patch heading-visible-test.patch heading-visible.patch heading-visible.tree check-heading-visible.sh')
run = replace(run, 'W19_HEADING_NEXT_INPUT', 'W19_HEADING_VISIBLE_INPUT')
run = replace(run, 'Inbox heading on current layouts', 'Inbox heading visible at all pane widths')
(work / 'run-heading-visible.sh').write_text(run)
