"""Remove one fault write, issue message or operator route in a scratch checkout."""

from difflib import unified_diff
from pathlib import Path
import re
import sys


def cut_once(source: str, expression: str, replacement: str = "") -> str:
    changed, matches = re.subn(expression, replacement, source, flags=re.MULTILINE)
    if matches != 1:
        raise ValueError(f"expected one producer write, found {matches}: {expression}")
    return changed


def no_give_up_fault(source: str) -> str:
    return cut_once(
        source,
        r"^\tfor _, failure := range failures \{\n"
        r"\t\tnamed := NoticeGiveUp\{[^}]*\}\n"
        r"\t\tif err := s\.CountIntakeGiveUpFault\(ctx, tx, project, named, now\); err != nil \{\n"
        r"\t\t\treturn err\n\t\t\}\n\t\}\n",
    )


def no_workflow_fault(source: str) -> str:
    return cut_once(
        source,
        r"^\t\t\t// Unlike the folded key[^\n]*\n"
        r"\t\t\tkey := alert\.Key\n"
        r"\t\t\tif completed\.RunID == 0 \{\n"
        r"\t\t\t\tkey = \"event/\" \+ decoded\.EventID\n"
        r"\t\t\t\}\n"
        r"\t\t\terr = store\.Transact\(work, run\.pool, func\(ctx context\.Context, tx pgx\.Tx\) error \{\n"
        r"(?:\t{4}[^\n]*\n)*?"
        r"\t{4}_, err := record\.NewStore\(\)\.RecordOperatorFault\(ctx, tx, record\.OperatorFault\{\n"
        r"\t{5}Kind: alert\.Kind, Issue: alert\.Issue,[^\n]*\n"
        r"(?:\t{4}[^\n]*\n)*?\t\t\t\}\)\n",
    )


def no_consent_fault(source: str) -> str:
    source = cut_once(
        source,
        r"^\toperator := legacy\n\toperator\.Reason = read \+ \" \" \+ noReaderOperatorSteps\(issue, noReader\.PodUID, shows\)\n",
    )
    return cut_once(
        source,
        r",\n\t\tOnNotice: recordPodFaultOnNotice\(record\.OperatorFault\{\n"
        r"\t\t\tKind: \"workspace-no-reader\", Issue: issue,[^\n]*\n"
        r"\t\t\tEvidence: operator, OpenedAt: readAt,\n\t\t\}\)\}, nil$",
        ",\n\t}, nil",
    )


def no_issue_post(source: str) -> str:
    return cut_once(
        source,
        r"^(\t\t_, err := record\.NewStore\(\)\.RecordOperatorFault\(ctx, tx, f, )true(\)\n)",
        r"\g<1>false\2",
    )


def no_operator_route(source: str) -> str:
    return cut_once(
        source,
        r"^\terr = r\.publish\(ctx, notify\.RoleTopicPrefix\+role, message, evidence, record\.OutboxPublishKey\(row\.ID, row\.CreatedAt\)\)$",
        "\t_ = message\n\terr = nil",
    )


def main() -> None:
    root, control = sys.argv[1:]
    relative, change = {
        "give-up": ("record/intake_failures.go", no_give_up_fault),
        "watched-workflow": ("intake/consume.go", no_workflow_fault),
        "release-consent": ("daemon/workspace_check.go", no_consent_fault),
        "issue-post": ("daemon/workspace_check.go", no_issue_post),
        "operator-route": ("daemon/outbox_operator_notice.go", no_operator_route),
    }[control]
    path = "packages/daemon/internal/" + relative
    target = Path(root) / path
    before = target.read_text()
    after = change(before)
    target.write_text(after)
    sys.stdout.writelines(unified_diff(before.splitlines(True), after.splitlines(True), path, path))


if __name__ == "__main__":
    main()
