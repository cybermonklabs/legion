import json
import sys
from pathlib import Path


source, work = map(Path, sys.argv[1:])
body = source.read_text()


def insert_before(anchor: str, code: str) -> None:
    global body
    if body.count(anchor) != 1:
        raise SystemExit(f"expected one control insertion point in {source}: {anchor.strip()}")
    body = body.replace(anchor, code + anchor)


insert_before(
    "\t\tif err := due(ctx); err != nil {\n",
    """\t\tif err := s.upgradeOldWorkspaceHold(ctx, issue, pod); err != nil {
\t\t\treturn err
\t\t}
""",
)
insert_before(
    "\treasons := s.roundTerms(group, round)\n\tcaches, _ := s.runtime.(runtime.RepositoryCacheGate)\n",
    """\tif err := s.upgradeOldWorkspaceHold(ctx, issue, podUID); err != nil {
\t\treturn s.keepAtLaunch(issue, round, token, err.Error())
\t}
""",
)
body += """
func (s *supervision) upgradeOldWorkspaceHold(ctx context.Context, issue, pod string) error {
\treader, ok := s.runtime.(runtime.PodWorkspaceReader)
\tif !ok {
\t\treturn fmt.Errorf("%w: the workspace reader is unavailable", errReplacementNotDue)
\t}
\twork, err := reader.PodWorkspaceWork(ctx, issue, nil)
\tif err != nil || work.PodUID != pod {
\t\treturn fmt.Errorf("%w: cannot read original pod %s's workspace: got pod %s, error %v", errReplacementNotDue, pod, work.PodUID, err)
\t}
\tif work.HoldsWork() {
\t\ts.log.Info("upgrade control: original workspace holds unpublished work", "issue", issue, "pod", pod, "commits", work.Commits, "count", work.Count)
\t\treturn fmt.Errorf("%w: the original workspace holds unpublished work", errReplacementNotDue)
\t}
\treturn nil
}
"""
replacement = work / "podupdate-old-hold.go"
replacement.write_text(body)
(work / "old-workspace-hold.json").write_text(json.dumps({"Replace": {str(source): str(replacement)}}))
