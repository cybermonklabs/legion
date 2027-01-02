"""Change one feed rule in a scratch checkout and print the resulting diff.

Dispatch writes a controller.feed event in PostgreSQL: the constraint trigger events_controller_feed()
(its body is in FEED_SQL, the newest migration that defines it) composes each project's lines and calls
append_controller_feed(). The outbox then forwards the event to the project's controller role, holds it
while the role is vacant or its holder does not answer, and sends it when a holder can take it. Each
control removes one rule for one fixture write of project FEEDA, or, where the rule is the outbox's, for
one fixture issue.

usage: mutate.py SOURCE CONTROL >DIFF   change SOURCE's one file; nothing is written if the site is not found once
       mutate.py --path CONTROL [ROOT]  print the one file CONTROL changes (ROOT: this checkout)
"""

from difflib import unified_diff
from pathlib import Path
import sys


MIGRATIONS = "packages/envoy/internal/dispatch/store/migrations"
# A stand-in for the migration the database runs events_controller_feed() from: see feed_sql().
FEED_SQL = "<the newest migration that defines events_controller_feed()>"
OUTBOX = "packages/envoy/internal/dispatch/outbox/publisher.go"
ROLE = "packages/envoy/internal/dispatch/outbox/role.go"

CREATED = "Publish the integration report"
MEMBER = "Review the shared priority"
CHILD = "Follow the report schedule"
KEPT = "Record work while the role is empty"
WAITING = "Record work while the holder cannot answer"


def replace_once(source: str, old: str, new: str) -> str:
    count = source.count(old)
    if count != 1:
        raise ValueError(f"expected exactly one mutation site, found {count}: {old!r}")
    return source.replace(old, new, 1)


def titled(title: str) -> str:
    return f"exists (select 1 from public.issues i where i.key = new.issue_key and i.title = '{title}')"


# The early branch writes the one line of an issue created or closed.
EARLY = (
    "    perform public.append_controller_feed(source_project, new.id, new.type, new.actor,\n"
)


def drop_early(kind: str) -> callable:
    def mutate(source: str) -> str:
        return replace_once(
            source, EARLY,
            f"    if source_project = 'FEEDA' and new.type = '{kind}' and {titled(CREATED)} then\n"
            "      return null;\n"
            "    end if;\n" + EARLY,
        )
    return mutate


# The loop appends one feed per project the write's lines name.
LOOP = "  loop\n    perform public.append_controller_feed(feed.project, new.id, new.type,\n"


def skip_feed(condition: str) -> callable:
    def mutate(source: str) -> str:
        return replace_once(
            source, LOOP,
            "  loop\n"
            f"    if feed.project = 'FEEDA' and {condition} then\n"
            "      continue;\n"
            "    end if;\n"
            "    perform public.append_controller_feed(feed.project, new.id, new.type,\n",
        )
    return mutate


def priority_value_written(kind: str) -> str:
    return (
        "new.type = 'priority.updated' and new.payload->>'id' = 'shared-priority' and exists (\n"
        "      select 1 from (\n"
        "        select distinct on (t.kind) t.kind, t.to_id from public.priority_tuples t\n"
        f"        where t.from_kind = 'priority' and t.from_id = new.payload->>'id' and t.kind = '{kind}'\n"
        "          and t.to_kind = 'value' and t.xmin = this_xact\n"
        "        order by t.kind, t.seq desc) w\n"
        "      where w.to_id is distinct from (\n"
        "        select p.to_id from public.priority_tuples p\n"
        f"        where p.from_kind = 'priority' and p.from_id = new.payload->>'id' and p.kind = '{kind}'\n"
        "          and p.to_kind = 'value' and p.xmin <> this_xact\n"
        "        order by p.seq desc limit 1))"
    )


def membership_written(asserted: bool) -> str:
    return (
        f"members_change and {titled(MEMBER)} and exists (\n"
        "      select 1 from public.priority_tuples t\n"
        "      where t.from_kind = 'issue' and t.from_id = new.issue_key and t.kind = 'advances'\n"
        "        and t.to_kind = 'priority' and t.to_id = 'moved-priority' and t.xmin = this_xact\n"
        f"        and {'' if asserted else 'not '}t.asserted)"
    )


def drop_own_level(source: str) -> str:
    site = "      where issue_change and changed ? 'priority'\n      union all\n"
    return replace_once(
        source, site,
        f"      where issue_change and changed ? 'priority' and not (source_project = 'FEEDA' and {titled(MEMBER)})\n"
        "      union all\n",
    )


def drop_inherited_level(source: str) -> str:
    site = "      from (select distinct key, project_key from level_below where status <> 'done') b cross join level\n"
    return replace_once(
        source, site,
        "      from (select distinct key, project_key from level_below where status <> 'done'\n"
        f"        and not (project_key = 'FEEDA' and key in (select i.key from public.issues i where i.title = '{CHILD}'))) b cross join level\n",
    )


def read_audience_after_delete(source: str) -> str:
    # The audience of a deleted priority read as after the deletion: its state row of this
    # transaction says gone, so no member counts, in either project.
    site = (
        "      join public.issues i on i.key = m.issue_key\n"
        "      where i.status <> 'done'\n"
    )
    return replace_once(
        source, site,
        "      join public.issues i on i.key = m.issue_key\n"
        "      where i.status <> 'done' and not exists (\n"
        "        select 1 from public.priority_tuples s\n"
        "        where s.from_kind = 'priority' and s.from_id = c.id and s.kind = 'state' and s.to_kind = 'value'\n"
        "          and s.to_id = 'gone' and s.xmin = this_xact)\n",
    )


CREATED_TEXT = (
    "      case new.type when 'issue.created' then 'Created ' else 'Closed ' end\n"
    "        || new.issue_key || ': ' || coalesce(new.payload->>'title', ''));\n"
)


def drop_name(source: str) -> str:
    return replace_once(
        source, CREATED_TEXT,
        "      case new.type when 'issue.created' then 'Created ' else 'Closed ' end\n"
        f"        || case when source_project = 'FEEDA' and new.type = 'issue.created' and {titled(CREATED)}\n"
        "          then 'an issue' else new.issue_key || ': ' || coalesce(new.payload->>'title', '') end);\n",
    )


def drop_change(source: str) -> str:
    return replace_once(
        source, CREATED_TEXT,
        f"      case when source_project = 'FEEDA' and new.type = 'issue.created' and {titled(CREATED)} then ''\n"
        "        when new.type = 'issue.created' then 'Created ' else 'Closed ' end\n"
        "        || new.issue_key || ': ' || coalesce(new.payload->>'title', ''));\n",
    )


def send_twice(source: str) -> str:
    receipt = "\t\terr := <-answerFromStore\n"
    clock_read = "\t\tnow := deps.now()\n"
    if '\t"strings"\n' not in source:
        source = replace_once(source, '\t"strconv"\n', '\t"strconv"\n\t"strings"\n')
    return replace_once(
        source, receipt + clock_read,
        receipt
        + f'\t\tif err == nil && strings.Contains(item.PayloadSummary, "controller feed: Created ") && strings.HasSuffix(item.PayloadSummary, ": {CREATED}") {{\n'
        "\t\t\tduplicate := item\n"
        '\t\t\tduplicate.DedupeKey += ":duplicate"\n'
        "\t\t\terr = <-sender.Request(placed.Subject, duplicate, bus.RequestOptions{\n"
        "\t\t\t\tMsgID: bus.ForwardMsgID(duplicate.DedupeKey, contracts.LegacyAgentSubject(f.holder)), Timeout: roleForwardAckTimeout,\n"
        "\t\t\t})\n"
        "\t\t}\n" + clock_read,
    )


def add_issue_route(source: str) -> str:
    site = (
        "func ownerSubjects(event model.Event, item contracts.Envelope) []string {\n"
        "\tif event.Type == model.ControllerFeedEventType || event.Type == model.CheckInChanged {\n"
    )
    return replace_once(
        source, site,
        "func ownerSubjects(event model.Event, item contracts.Envelope) []string {\n"
        '\tif feed, err := model.ControllerFeed.Payload(event); event.Type == model.ControllerFeedEventType && err == nil && event.Project == "FEEDA" &&\n'
        f'\t\tlen(feed.Changes) > 0 && feed.Changes[0].Kind == "created" && strings.HasSuffix(feed.Text, ": {CREATED}") {{\n'
        "\t\treturn []string{contracts.DispatchIssueSubject(event.Project, feed.Changes[0].Issue, event.Type)}\n"
        "\t}\n"
        "\tif event.Type == model.ControllerFeedEventType || event.Type == model.CheckInChanged {\n",
    )


def release_held(title: str, vacant: bool) -> callable:
    # The hold settles the feed as sent, with nothing sent, instead of waiting for a holder.
    state = "hold.heldState == heldControllerVacant" if vacant else "hold.heldState != heldControllerVacant"

    def mutate(source: str) -> str:
        site = (
            "func (d Deps) waitForHolders(result outcome, item pendingEvent, holds []*roleForward, cause error) outcome {\n"
        )
        return replace_once(
            source, site,
            site
            + "\tfor _, hold := range holds {\n"
            f'\t\tif feed, err := model.ControllerFeed.Payload(item.event); err == nil && {state} && strings.Contains(feed.Text, ": {title}") {{\n'
            "\t\t\tresult.state = published\n"
            "\t\t\treturn result\n"
            "\t\t}\n"
            "\t}\n",
        )
    return mutate


def feed_sql(names: list[str], read: callable) -> str:
    """The newest up migration that defines events_controller_feed(): the body the database runs."""
    for name in sorted(names, reverse=True):
        path = f"{MIGRATIONS}/{name}"
        if name.endswith(".up.sql") and "function public.events_controller_feed()" in read(path).lower():
            return path
    raise ValueError(f"no migration in {MIGRATIONS} defines events_controller_feed()")


def replace_one_of(source: str, forms: list[tuple[str, str]]) -> str:
    # The first form whose site is there exactly once; each form is one trigger body's text.
    for old, new in forms:
        if source.count(old) == 1:
            return source.replace(old, new, 1)
    raise ValueError(f"expected exactly one mutation site of one form, found none: {[old for old, _ in forms]!r}")


NAMES_PRIORITY = "new.type = 'priority.updated' and new.payload->>'id' = 'shared-priority'"

# 20270102103936_controller_feed_says_what_changed: a priority's line says what changed.
KIND_LINE = (
    "          when g.ord = 6 then 'A strategic priority that ' || g.names || case when g.one then ' serves' else ' serve' end || ' was '\n"
    "            || case g.change when 'deleted' then 'deleted' when 'title' then 'renamed' else 'moved to another rank' end\n"
)
# 20270101164500_controller_feed_names_no_priority: a priority's line says only that it changed.
CHANGED_LINE = (
    "        case n.ord when 6 then 'A strategic priority of ' else 'The strategic priorities of ' end"
    " || string_agg(n.key, ', ' order by n.place)\n"
)


def name_priority(source: str) -> str:
    # A's line for a change of the shared priority names the priority's id.
    return replace_one_of(source, [
        (KIND_LINE,
         "          when g.ord = 6 then 'A strategic priority '\n"
         f"            || case when g.project = 'FEEDA' and {NAMES_PRIORITY} then new.payload->>'id' || ' ' else '' end\n"
         "            || 'that ' || g.names || case when g.one then ' serves' else ' serve' end || ' was '\n"
         "            || case g.change when 'deleted' then 'deleted' when 'title' then 'renamed' else 'moved to another rank' end\n"),
        (CHANGED_LINE,
         "        case n.ord when 6 then 'A strategic priority '\n"
         f"          || case when n.project = 'FEEDA' and {NAMES_PRIORITY} then new.payload->>'id' || ' ' else '' end || 'of '\n"
         "          else 'The strategic priorities of ' end || string_agg(n.key, ', ' order by n.place)\n"),
    ])


def drop_kind(source: str) -> str:
    # A's line for the shared priority's new title leaves out what changed ("was renamed").
    return replace_once(
        source, KIND_LINE,
        "          when g.ord = 6 then 'A strategic priority that ' || g.names || case when g.one then ' serves' else ' serve' end\n"
        "            || case when g.project = 'FEEDA' and g.change = 'title' then '' else ' was '\n"
        "              || case g.change when 'deleted' then 'deleted' when 'title' then 'renamed' else 'moved to another rank' end end\n",
    )


CONTROLS = {
    "creation": (FEED_SQL, drop_early("issue.created")),
    "close": (FEED_SQL, drop_early("issue.closed")),
    "own-level": (FEED_SQL, drop_own_level),
    "inherited-level": (FEED_SQL, drop_inherited_level),
    "title": (FEED_SQL, skip_feed(priority_value_written("title"))),
    "rank": (FEED_SQL, skip_feed(priority_value_written("rank"))),
    "joining": (FEED_SQL, skip_feed(membership_written(True))),
    "leaving": (FEED_SQL, skip_feed(membership_written(False))),
    "deletion": (FEED_SQL, skip_feed(
        "new.type = 'priority.updated' and new.payload->>'change' = 'deleted' and new.payload->>'id' = 'retired-priority'")),
    "deletion-audience-after": (FEED_SQL, read_audience_after_delete),
    "unclaimed-role": (OUTBOX, release_held(KEPT, True)),
    "unresponsive-holder": (OUTBOX, release_held(WAITING, False)),
    "copy-twice": (ROLE, send_twice),
    "no-name": (FEED_SQL, drop_name),
    "no-change": (FEED_SQL, drop_change),
    "ordinary-route": (OUTBOX, add_issue_route),
    "names-priority": (FEED_SQL, name_priority),
    "no-kind": (FEED_SQL, drop_kind),
}


def control_path(control: str, root: Path) -> str:
    path = CONTROLS[control][0]
    if path != FEED_SQL:
        return path
    return feed_sql([p.name for p in (root / MIGRATIONS).iterdir()], lambda rel: (root / rel).read_text())


def main() -> None:
    if sys.argv[1:2] == ["--path"]:
        control, *given = sys.argv[2:]
        root = Path(given[0]) if given else Path(__file__).resolve().parents[3]
        print(control_path(control, root))
        return
    root, control = sys.argv[1:]
    path = control_path(control, Path(root))
    target = Path(root) / path
    before = target.read_text()
    after = CONTROLS[control][1](before)
    target.write_text(after)
    sys.stdout.writelines(unified_diff(before.splitlines(True), after.splitlines(True), path, path))


if __name__ == "__main__":
    main()
