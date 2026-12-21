#!/usr/bin/env python3
"""Convert the uncached tests of one category to cached ones, by editing their BUILD calls.

  convert-uncached-tests.py --category CATEGORY (--census TSV | --labels FILE) [--skip FILE]
                            [--report FILE] [--workspace DIR] [--buildozer PATH]

A test that carries `external` runs again in every merge group. The block-network census of
INFRA-6469 ran each such test sandboxed, with the network blocked and none of the job servers'
URLs (bazel/go/services.bzl's JOB_URLS) set, and wrote one row per test: its result, the first
thing it reached, and every reach its log names. Each category takes the rows one change fixes:

  job-postgres  a Go test whose log names the job's Postgres and nothing else: it names
                services = ["postgres"] and loses its sandbox exits and external tag.
  stale         a test that passed, with the checkout hidden too, reached nothing and skipped no
                test: it loses its sandbox exits and external tag.

--skip names labels to leave as they are, each with its reason after a tab. The report gives each
label the category selects, and each part the run pins, with what was done and why.

Edits are made to the lines of each call, not with buildozer's commands, since buildozer rewrites a
multi-line list it shortens to one element.
"""

import argparse
import csv
import json
import os
import re
import subprocess
import sys
from dataclasses import dataclass, field

# The tags that take a test out of the sandbox or let it reach the network (services.bzl's
# SANDBOX_EXITS), and the tag test_tags adds for them or a target gives itself.
EXIT_TAGS = ["external", "local", "no-sandbox", "requires-network"]

# bazel/go/services.bzl's JOB_URLS: the URLs of the servers a CI job runs, and the directory of
# its Postgres's test connection budget.
JOB_URLS = [
    "BROKER_TEST_DATABASE_URL",
    "DISPATCH_TEST_DATABASE_URL",
    "DISPATCH_TEST_SLOTS_DIR",
    "LEGION_E2E_PG_DSN",
    "LEGION_TEST_NATS_MONITOR_URL",
    "LEGION_TEST_NATS_URL",
    "LEGION_TEST_PG_DSN",
]

GO_KINDS = ["go_test", "go_test_part", "go_tagged_test"]

ATTRS = ["tags", "services", "job_services", "env", "env_inherit", "of"]


@dataclass
class Category:
    reach: str  # the census's reached class, "" for a test that reached nothing
    service: str  # the service it names, "" for none
    gives: list  # the variables the service gives the test (services.bzl's SERVICES[service].env)
    kinds: list  # the kinds the category converts, [] for any
    reason: re.Pattern  # a comment above tags that gives the reason the change removes


CATEGORIES = {
    "job-postgres": Category(
        reach="job Postgres",
        service="postgres",
        gives=["BROKER_TEST_DATABASE_URL", "DISPATCH_TEST_DATABASE_URL", "LEGION_TEST_PG_DSN"],
        kinds=GO_KINDS,
        reason=re.compile(r"which the job runs|job's|job_services|no pass of it is reused|"
                          r"LEGION_TEST_PG_DSN|BROKER_TEST_DATABASE_URL|DISPATCH_TEST_DATABASE_URL"),
    ),
    "stale": Category(
        reach="",
        service="",
        gives=[],
        kinds=[],
        reason=re.compile(r"external|network|sandbox|which the job runs|job's|no pass of it is reused|"
                          r"runner's Docker|containers"),
    ),
}

# buildifier's NamePriority (build/tables.go): the order of a call's arguments, others at 0, by name.
NAME_PRIORITY = {
    "name": -99, "gwt_name": -98, "package_name": -97, "visible_node_name": -96, "size": -95,
    "timeout": -94, "testonly": -93, "src": -92, "srcdir": -91, "srcs": -90, "out": -89,
    "outs": -88, "hdrs": -87, "has_services": -86, "include": -85, "of": -84, "baseline": -83,
    "destdir": 1, "exports": 2, "runtime_deps": 3, "deps": 4, "implementation": 5,
    "implements": 6, "alwayslink": 7,
}


def order_key(name):
    return (NAME_PRIORITY.get(name, 0), name)


class Refused(Exception):
    """A call this script cannot convert; the message says why."""


# --- buildozer ---------------------------------------------------------------------------------

FIELDS = ["label", "kind", "startline", "endline", "checkout"] + ATTRS


def field_text(field):
    """A field of buildozer's -output_json print as its plain print writes it: a literal list of
    strings as [a b c], any other value as its source text, None for an attribute the call lacks."""
    if "list" in field:
        return "[%s]" % " ".join(field["list"].get("strings", []))
    if "number" in field:
        return str(field["number"])
    if "text" in field:
        return field["text"]
    return None


class Buildozer:
    def __init__(self, path, workspace):
        self.path = path
        self.workspace = workspace

    def read(self, labels):
        """{label: call} for each of labels a BUILD call has, in one buildozer run: the call's
        kind, first and last line, and the attributes of ATTRS (None for one it lacks). A label no
        BUILD file holds is absent; buildozer exits 2 for it, and any other failure stops the run."""
        labels = sorted({label for label in labels if label})
        if not labels:
            return {}
        # -k: without it buildozer stops reading a file at its first label no call has.
        done = subprocess.run([self.path, "-k", "-output_json", "print " + " ".join(FIELDS), *labels],
                              cwd=self.workspace, capture_output=True, text=True)
        if done.returncode not in (0, 2, 3):
            sys.exit("convert-uncached-tests: buildozer exited %d: %s" % (done.returncode, done.stderr.strip()))
        try:
            # No call matched prints {} with no records.
            records = json.loads(done.stdout).get("records", []) if done.stdout.strip() else []
        except (ValueError, AttributeError) as error:
            sys.exit("convert-uncached-tests: buildozer printed no JSON object (%s): %s" % (error, done.stdout[:300]))
        calls = {}
        for record in records:
            call = dict(zip(FIELDS, (field_text(field) for field in record.get("fields", []))))
            call["startline"], call["endline"] = int(call["startline"]), int(call["endline"])
            calls[call["label"]] = call
        return calls


def literal_list(text, what):
    """A list of strings as buildozer prints one ([a b c]), None for an attribute the call lacks;
    refuses any other value (a concatenation, a select, a name)."""
    if text is None:
        return None
    if not re.fullmatch(r"\[[^\[\]\"'()+,]*\]", text):
        raise Refused("its %s is no literal list of strings: %s" % (what, " ".join(text.split())))
    inner = text[1:-1].strip()
    return inner.split() if inner else []


def env_keys(text):
    if text is None:
        return []
    return re.findall(r'"([A-Za-z0-9_]+)":', text)


# --- the lines of one call ---------------------------------------------------------------------

@dataclass
class Attr:
    name: str
    comments: list
    body: list


@dataclass
class Call:
    head: list
    attrs: list
    tail_comments: list
    close: str
    indent: str = ""

    def get(self, name):
        for attr in self.attrs:
            if attr.name == name:
                return attr
        return None

    def lines(self):
        out = list(self.head)
        for attr in self.attrs:
            out += attr.comments + attr.body
        return out + self.tail_comments + [self.close]


class Scanner:
    """The bracket depth over lines, skipping strings, a string's state held from line to line (a
    triple-quoted string may span lines), and comments."""

    def __init__(self):
        self.quote = None

    def depth_change(self, line):
        depth, i = 0, 0
        while i < len(line):
            c = line[i]
            if self.quote:
                if c == "\\":
                    i += 1
                elif line.startswith(self.quote, i):
                    i += len(self.quote) - 1
                    self.quote = None
            elif c == "#":
                break
            elif line.startswith('"""', i) or line.startswith("'''", i):
                self.quote = line[i:i + 3]
                i += 2
            elif c in "\"'":
                self.quote = c
            elif c in "([{":
                depth += 1
            elif c in ")]}":
                depth -= 1
            i += 1
        if self.quote in ('"', "'"):
            self.quote = None  # a one-quote string ends with its line
        return depth


ATTR_LINE = re.compile(r"^(\s+)(\w+) = ")


def parse_call(lines):
    if not lines[0].rstrip().endswith("(") or lines[-1].strip() != ")":
        raise Refused("its call is not written one argument a line")
    call = Call(head=[lines[0]], attrs=[], tail_comments=[], close=lines[-1])
    pending, i, last = [], 1, len(lines) - 1
    while i < last:
        line = lines[i]
        stripped = line.strip()
        if stripped == "" or stripped.startswith("#"):
            pending.append(line)
            i += 1
            continue
        m = ATTR_LINE.match(line)
        if not m or (call.indent and m.group(1) != call.indent):
            raise Refused("its call holds a line that is no argument: %r" % stripped)
        call.indent = m.group(1)
        scanner = Scanner()
        body, depth = [line], scanner.depth_change(line)
        while depth > 0 or scanner.quote:
            i += 1
            if i >= last:
                raise Refused("its argument %s does not end inside its call" % m.group(2))
            body.append(lines[i])
            depth += scanner.depth_change(lines[i])
        call.attrs.append(Attr(m.group(2), pending, body))
        pending = []
        i += 1
    call.tail_comments = pending
    return call


SINGLE_LIST = re.compile(r"^(\s+\w+ = )\[(.*)\](,.*)$")
ELEMENT = re.compile(r'^\s*("[^"\\]*")(,?)(\s*#.*)?$')


def suffix_of(attr):
    """What follows the closing bracket of a list attribute's last line: ',' and any comment."""
    m = re.match(r"^.*\](,.*)$", attr.body[-1])
    return m.group(1) if m else ","


def list_remove(attr, values):
    """Removes each of values from the literal string list attr holds, keeping its layout. Returns
    the values it removed and whether the list is now empty; refuses any other value."""
    body, removed = attr.body, []
    if len(body) == 1:
        m = SINGLE_LIST.match(body[0])
        if not m:
            raise Refused("its %s is no literal list" % attr.name)
        items = [x.strip() for x in m.group(2).split(",") if x.strip()]
        if any(not re.fullmatch(r'"[^"\\]*"', x) for x in items):
            raise Refused("its %s is no list of plain strings" % attr.name)
        kept = [x for x in items if x[1:-1] not in values]
        removed = [x[1:-1] for x in items if x[1:-1] in values]
        body[0] = "%s[%s]%s" % (m.group(1), ", ".join(kept), m.group(3))
        return removed, not kept
    if not body[0].rstrip().endswith("= [") or not re.match(r"^\s*\](,.*)?$", body[-1]):
        raise Refused("its %s is no literal list" % attr.name)
    kept_lines, elements = [body[0]], 0
    for line in body[1:-1]:
        m = ELEMENT.match(line)
        if not m:
            if line.strip().startswith("#"):
                kept_lines.append(line)
                continue
            raise Refused("its %s is no list of plain strings" % attr.name)
        if m.group(1)[1:-1] in values:
            removed.append(m.group(1)[1:-1])
            continue
        kept_lines.append(line)
        elements += 1
    attr.body = kept_lines + [body[-1]]
    return removed, elements == 0


def list_lines(indent, name, values, suffix=","):
    """The lines of a string list attribute as buildifier writes one in a BUILD file: on one line
    with one element or none, else one element a line."""
    if len(values) <= 1:
        return ['%s%s = [%s]%s' % (indent, name, ", ".join('"%s"' % v for v in values), suffix)]
    return (['%s%s = [' % (indent, name)] + ['%s    "%s",' % (indent, v) for v in values]
            + ['%s]%s' % (indent, suffix)])


def insert_attr(call, attr):
    """Adds attr where buildifier's order puts it, or after the last argument when the call's
    arguments are not in that order."""
    keys = [order_key(a.name) for a in call.attrs]
    if keys != sorted(keys):
        call.attrs.append(attr)
        return
    at = len(call.attrs)
    for i, a in enumerate(call.attrs):
        if order_key(a.name) > order_key(attr.name):
            at = i
            break
    call.attrs.insert(at, attr)


def comment_text(attr):
    return " ".join(line.strip().lstrip("#").strip() for line in attr.comments if line.strip())


# --- the conversion ----------------------------------------------------------------------------

@dataclass
class Plan:
    label: str
    kind: str = ""
    path: str = ""
    of: str = ""
    action: str = ""  # converted, inherits, pinned, skipped, refused
    detail: str = ""
    minutes: str = ""
    notes: list = field(default_factory=list)
    initial: dict = None
    before: tuple = None
    changed: list = None
    base_converted: bool = False


def package_of(label):
    return label[2:].split(":")[0]


def of_label_of(label, of):
    """The label of the `of` the call of label names (buildozer's print of it), or None."""
    if not of:
        return None
    of = of.strip('"')
    return of if of.startswith("//") else "//%s:%s" % (package_of(label), of.lstrip(":"))


def build_file(workspace, label):
    pkg = package_of(label)
    for name in ("BUILD.bazel", "BUILD"):
        path = os.path.join(pkg, name) if pkg else name
        if os.path.exists(os.path.join(workspace, path)):
            return path
    return None


def emptied(call, attr, is_part, plan):
    """An attribute whose list emptied: a part writes it `= []`, since without it the part takes
    its `of`'s; any other call drops it."""
    if is_part:
        attr.body = list_lines(call.indent, attr.name, [], suffix_of(attr))
        return
    call.attrs.remove(attr)
    if comment_text(attr):
        plan.notes.append("removed %s with the comment above it: %s" % (attr.name, comment_text(attr)))


def convert(call, attrs, of_attrs, of_converted, category, plan):
    """Edits call (one target's lines) for category; attrs are its attributes as buildozer prints
    them, of_attrs those of its `of` (None for none), of_converted whether this run converted it."""
    indent = call.indent or "    "
    is_part = of_attrs is not None
    before = call.lines()

    def taken(name):
        """The value the target has for name: its own, else its `of`'s for a part."""
        own = attrs[name]
        return own if own is not None or not is_part else of_attrs[name]

    for key in env_keys(taken("env")):
        if key in category.gives:
            raise Refused("its env (its own or its of's) gives %s, which the %s service gives" % (key, category.service))
    own_tags = literal_list(attrs["tags"], "tags")
    own_services = literal_list(attrs["services"], "services")
    own_job = literal_list(attrs["job_services"], "job_services")
    literal_list(attrs["env_inherit"], "env_inherit")
    inherits = is_part and of_converted

    if own_tags is None and is_part:
        if not inherits:
            of_tags = literal_list(of_attrs["tags"], "of's tags") or []
            # go_test_part never passes daily-compare on.
            own = [t for t in of_tags if t not in EXIT_TAGS and t != "daily-compare"]
            insert_attr(call, Attr("tags", [], list_lines(indent, "tags", own)))
            plan.notes.append("tags of its own: its of's less the exits")
    elif own_tags is not None:
        tags = call.get("tags")
        removed, empty = list_remove(tags, EXIT_TAGS)
        comment = comment_text(tags)
        if removed and comment and category.reason.search(comment):
            plan.notes.append("removed the comment above tags: " + comment)
            tags.comments = []
        elif removed and comment:
            plan.notes.append("kept the comment above tags: " + comment)
        if empty:
            emptied(call, tags, is_part, plan)

    services, job = servers(attrs, of_attrs)
    if category.service:
        kept_job = [s for s in job if s != category.service]
        if kept_job:
            raise Refused("it keeps job_services %s, which keeps it external" % ", ".join(kept_job))
        if own_job is not None and category.service in own_job:
            attr = call.get("job_services")
            _, empty = list_remove(attr, [category.service])
            if empty:
                emptied(call, attr, is_part, plan)
        elif own_job is None and job:
            insert_attr(call, Attr("job_services", [], list_lines(indent, "job_services", [])))
        if own_services is None and category.service in services:
            plan.notes.append('takes services = ["%s"] from its of' % category.service)
        elif own_services is None:
            insert_attr(call, Attr("services", [], list_lines(indent, "services", services + [category.service])))
        elif category.service not in own_services:
            attr = call.get("services")
            if len(attr.body) == 1 and SINGLE_LIST.match(attr.body[0]):
                m = SINGLE_LIST.match(attr.body[0])
                items = [x.strip()[1:-1] for x in m.group(2).split(",") if x.strip()]
                attr.body = list_lines(indent, "services", items + [category.service], m.group(3))
            else:
                attr.body.insert(len(attr.body) - 1, '%s    "%s",' % (indent, category.service))
    elif job:
        # The census ran it without the job's servers, but a job service a test names is dropped in
        # a change of its own, which says why the test no longer reads that server.
        raise Refused("it keeps job_services %s, which keeps it external" % ", ".join(job))

    env_inherit = call.get("env_inherit")
    if env_inherit is not None:
        removed, empty = list_remove(env_inherit, JOB_URLS)
        if removed:
            plan.notes.append("env_inherit less " + ", ".join(removed))
        if empty:
            emptied(call, env_inherit, is_part, plan)

    if call.lines() == before and not inherits:
        raise Refused("nothing in its BUILD call makes it external: the macro of %s adds the tag" % plan.kind)


# bazel/go/defs.bzl's NO_TEST_SERVICES: a part tagged with it that names no services starts none.
NO_TEST_SERVICES = "no-test-services"


def servers(attrs, of_attrs):
    """The services and job_services a target has: its own, and for a part what go_test_part's
    part_services and its job_services rule (bazel/go/defs.bzl) take from its `of` (of_attrs)."""
    own_services = literal_list(attrs["services"], "services")
    own_job = literal_list(attrs["job_services"], "job_services")
    if of_attrs is None:
        return own_services or [], own_job or []
    tags = attrs["tags"] if attrs["tags"] is not None else of_attrs["tags"]
    if own_services is None and NO_TEST_SERVICES in (literal_list(tags, "tags (its own or its of's)") or []):
        return [], own_job or []
    services = own_services if own_services is not None else literal_list(of_attrs["services"], "of's services") or []
    if not services:
        return [], own_job or []
    return services, own_job if own_job is not None else literal_list(of_attrs["job_services"], "of's job_services") or []


def effective(attrs, of_attrs):
    """(tags, services, job_services) a target has: its own, else for a part its of's; tags as a
    set less daily-compare, which a part never takes."""
    tags = attrs["tags"] if attrs["tags"] is not None or of_attrs is None else of_attrs["tags"]
    tags = set(literal_list(tags, "tags (its own or its of's)") or []) - {"daily-compare"}
    services, job = servers(attrs, of_attrs)
    return tags, sorted(services), sorted(job)


def kept(plan):
    """Whether plan is a part whose tags and servers the run must leave as they were: a part it
    pinned, or one of a converted call that it did not convert (refused or skipped)."""
    return plan.action == "pinned" or (plan.action in ("refused", "skipped") and plan.base_converted)


def check(calls, plan, category):
    """The problems of a converted or kept call as buildozer reads it again (calls), with what it
    takes from its `of`, beside what it had before the run (plan.before)."""
    try:
        attrs = calls.get(plan.label)
        of_attrs = calls.get(plan.of) if plan.of else None
        if attrs is None or (plan.of and of_attrs is None):
            return ["buildozer finds no call of it or of its of any more"]
        if plan.before is None:
            return ["its tags and servers before the run are unknown"]
        tags, services, job = effective(attrs, of_attrs)
        inherit = [] if kept(plan) else literal_list(attrs["env_inherit"], "env_inherit") or []
    except Refused as refusal:
        return [str(refusal)]
    before_tags, before_services, before_job = plan.before
    if kept(plan):
        if (tags, services, job) != (before_tags, before_services, before_job):
            return ["it no longer has the tags and servers it took from its of"]
        return []
    problems = ["tags still holds %s" % t for t in sorted(tags) if t in EXIT_TAGS]
    problems += ["it still takes the job's %s" % s for s in job]
    problems += ["env_inherit still names %s" % k for k in inherit if k in JOB_URLS]
    problems += ["it no longer starts its %s" % s for s in before_services if s not in services]
    if category.service and category.service not in services:
        problems.append("its services lack %s" % category.service)
    return problems


# --- selection and the run ---------------------------------------------------------------------

def select(census, category):
    """The census rows of category: label -> (CI minutes per run, the reason to refuse it or "")."""
    rows = {}
    with open(census, newline="") as f:
        reader = csv.DictReader(f, delimiter="\t")
        if not category.reach:
            for column in ("hermetic_result", "skipped_tests"):
                if column not in (reader.fieldnames or []):
                    sys.exit("convert-uncached-tests: %s has no %s column, which the stale category reads: "
                             "it takes a test that passed with the checkout hidden too and skipped nothing" % (census, column))
        for row in reader:
            refusal = ""
            if category.reach:
                if row["result"] != "FAIL" or row["reached"] != category.reach:
                    continue
                reaches = [r for r in row["every_reach_named"].split(" || ") if r]
                if any(not r.startswith(category.reach + ":") for r in reaches):
                    continue
            else:
                if row["result"] != "PASS" or row["hermetic_result"] != "PASS":
                    continue
                if row["skipped_tests"] == "":
                    refusal = "its skipped_tests cell is empty: the census did not read how many of its tests skipped"
                elif row["skipped_tests"] != "0":
                    refusal = ("%s of its tests skipped in the census run: a skip whose message names nothing "
                               "the census classifies may still be a reach" % row["skipped_tests"])
            rows[row["label"]] = (row["ci_minutes_per_run"], refusal)
    return rows


def pin_lines(lines, part, changed, of_before):
    """The lines of part (a call buildozer read) that name each attribute of changed it took from
    its of, with the value its of had before the run (of_before), and what they name; or None when
    the conversion changes nothing the part takes. Refuses a part whose tags are an expression."""
    tags = literal_list(part["tags"] if part["tags"] is not None else of_before["tags"], "tags (its own or its of's)") or []
    names = [name for name in changed if part[name] is None]
    if part["services"] is None and NO_TEST_SERVICES in tags:
        # It starts no server whatever its of starts (bazel/go/defs.bzl's part_services).
        names = [name for name in names if name not in ("services", "job_services")]
    if not names:
        return None
    start, end = part["startline"], part["endline"]
    call = parse_call(lines[start - 1:end])
    written = []
    for name in names:
        value = literal_list(of_before[name], "its of's " + name) or []
        if name == "tags":
            value = [t for t in value if t != "daily-compare"]
        insert_attr(call, Attr(name, [], list_lines(call.indent or "    ", name, value)))
        written.append("%s = [%s]" % (name, ", ".join('"%s"' % v for v in value)))
    return start, end, call.lines(), " and ".join(written)


def pinned_detail(of_label, written, before_detail):
    detail = "a part of %s, which this run converts: it names %s, its of's before, so it keeps what it took" % (of_label, written)
    return detail + ("; this run did not convert it: " + before_detail if before_detail else "")


def run_round(bz, workspace, plans, done, category, parts_of, by_label, pending_labels, extra):
    """Converts plans (each call read again, since an earlier round may have moved its lines), a
    file at a time, bottom first; done is the labels converted so far.

    A converted call's parts (parts_of) that this run does not convert are pinned, and one it will
    convert later must be pinnable, else the call is refused, naming the part: a part the run then
    refuses is pinned in its own round. A pinned part's Plan is its selected one (by_label), else a
    new one in extra."""
    calls = bz.read([p.label for p in plans] + [p.of for p in plans]
                    + [part for p in plans for part in parts_of.get(p.label, [])])
    by_file = {}
    for plan in plans:
        if plan.label not in calls:
            plan.action, plan.detail = "refused", "no BUILD call has this label any more"
            continue
        by_file.setdefault(plan.path, []).append(plan)
    for path, file_plans in sorted(by_file.items()):
        full = os.path.join(workspace, path)
        with open(full) as f:
            lines = f.read().split("\n")
        edits = []
        for plan in file_plans:
            attrs = calls[plan.label]
            start, end = attrs["startline"], attrs["endline"]
            try:
                if plan.of and plan.of not in calls:
                    raise Refused("its of, %s, has no BUILD call" % plan.of)
                of_attrs = calls[plan.of] if plan.of else None
                old = parse_call(lines[start - 1:end])
                call = parse_call(lines[start - 1:end])
                convert(call, attrs, of_attrs, plan.of in done, category, plan)
                changed = [name for name in ("tags", "services", "job_services")
                           if (old.get(name) and old.get(name).body) != (call.get(name) and call.get(name).body)]
                pins = []
                for part in parts_of.get(plan.label, []):
                    if part not in calls:
                        raise Refused("its part %s has no BUILD call any more" % part)
                    try:
                        pinned = pin_lines(lines, calls[part], changed, plan.initial)
                        before = effective(calls[part], plan.initial)
                    except Refused as refusal:
                        raise Refused("its part %s: %s" % (part, refusal))
                    if part not in pending_labels:
                        pins.append((part, pinned, before))
            except Refused as refusal:
                plan.action, plan.detail, plan.notes = "refused", str(refusal), []
                if plan.of in done:
                    of_plan = by_label[plan.of]
                    plan.base_converted = True
                    try:
                        pinned = pin_lines(lines, attrs, of_plan.changed, of_plan.initial)
                    except Refused:
                        pinned = None
                    if pinned:
                        edits.append(pinned[:3])
                        plan.action = "pinned"
                        plan.detail = pinned_detail(plan.of, pinned[3], plan.detail)
                continue
            plan.changed = changed
            if plan.of in done and call.lines() == lines[start - 1:end]:
                plan.action = "inherits"
                plan.detail = "its BUILD call needs no change: it takes the conversion from %s" % plan.of
            else:
                plan.action = "converted"
            edits.append((start, end, call.lines()))
            for part, pinned, before in pins:
                part_plan = by_label.get(part)
                if part_plan is None:
                    if not pinned:
                        continue
                    part_plan = Plan(label=part, kind=calls[part]["kind"], path=plan.path)
                    extra.append(part_plan)
                part_plan.of, part_plan.before, part_plan.base_converted = plan.label, before, True
                part_plan.kind, part_plan.path = part_plan.kind or calls[part]["kind"], part_plan.path or plan.path
                if pinned:
                    edits.append(pinned[:3])
                    previous = ("it is skipped: " if part_plan.action == "skipped" else "") + part_plan.detail
                    part_plan.action = "pinned"
                    part_plan.detail = pinned_detail(plan.label, pinned[3], previous)
        for start, end, new in sorted(edits, key=lambda edit: -edit[0]):
            lines[start - 1:end] = new
        with open(full, "w") as f:
            f.write("\n".join(lines))
    done.update(p.label for p in plans if p.action in ("converted", "inherits"))


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--category", required=True, choices=sorted(CATEGORIES))
    source = parser.add_mutually_exclusive_group(required=True)
    source.add_argument("--census", help="the census TSV (classify.py's columns)")
    source.add_argument("--labels", help="a file of labels to convert, one a line")
    parser.add_argument("--skip", help="a file of labels to leave, each with its reason after a tab")
    parser.add_argument("--report", help="write the report (JSON lines) here as well")
    parser.add_argument("--workspace", default=".")
    parser.add_argument("--buildozer", default=os.environ.get("BUILDOZER", "buildozer"))
    args = parser.parse_args()

    category = CATEGORIES[args.category]
    workspace = os.path.abspath(args.workspace)
    bz = Buildozer(args.buildozer, workspace)
    if args.census:
        selected = select(args.census, category)
    else:
        selected = {line.strip(): ("", "") for line in open(args.labels) if line.strip()}
    skips = {}
    if args.skip:
        for line in open(args.skip):
            if line.strip() and not line.startswith("#"):
                label, _, reason = line.rstrip("\n").partition("\t")
                skips[label] = reason

    plans, pending = [], []
    calls = bz.read([label for label in selected if label not in skips])
    calls.update(bz.read([of_label_of(label, call["of"]) for label, call in calls.items() if call["of"]]))
    for label in sorted(selected):
        minutes, refusal = selected[label]
        plan = Plan(label=label, minutes=minutes)
        plans.append(plan)
        if label in skips:
            plan.action, plan.detail = "skipped", skips[label]
            continue
        call = calls.get(label)
        if call is None:
            plan.action, plan.detail = "refused", "no BUILD call has this label: a macro in a .bzl file declares it"
            continue
        plan.kind = call["kind"]
        plan.path = build_file(workspace, label)
        plan.of = of_label_of(label, call["of"]) or ""
        if refusal:
            plan.action, plan.detail = "refused", refusal
        elif category.kinds and plan.kind not in category.kinds:
            plan.action, plan.detail = "refused", "%s is not a kind of this category (%s)" % (plan.kind, ", ".join(category.kinds))
        elif plan.kind in ("step_test", "job_steps_test") or (
                plan.kind in ("harness_test", "bun_test", "bun_script_test") and call["checkout"] == "True"):
            plan.action = "refused"
            plan.detail = ("it runs from the checkout, outside the sandbox: its macro fails without no-sandbox "
                           "(bazel/sh/defs.bzl, bazel/bun/defs.bzl)")
        elif plan.of and plan.of not in calls:
            plan.action, plan.detail = "refused", "its of, %s, has no BUILD call" % plan.of
        else:
            try:
                plan.initial = call
                plan.before = effective(call, calls[plan.of] if plan.of else None)
                pending.append(plan)
            except Refused as refusal:
                plan.action, plan.detail = "refused", str(refusal)

    by_label = {p.label: p for p in plans}
    pending_labels = {p.label for p in pending}
    parts_of = {}
    parts = bz.read(["//%s:%%%s" % (package, kind) for package in sorted({package_of(p.label) for p in pending})
                     for kind in ("go_test_part", "go_tagged_test")])
    for label, call in sorted(parts.items()):
        of = of_label_of(label, call["of"])
        if of in pending_labels:
            parts_of.setdefault(of, []).append(label)

    done, extra = set(), []
    while pending:
        labels = {p.label for p in pending}
        ready = [p for p in pending if p.of not in labels]
        if not ready:
            for plan in pending:
                plan.action, plan.detail = "refused", "its of chain loops"
            break
        run_round(bz, workspace, ready, done, category, parts_of, by_label, pending_labels, extra)
        pending = [p for p in pending if p not in ready]
    plans += sorted(extra, key=lambda p: p.label)

    failed = False
    checked = [p for p in plans if p.action in ("converted", "inherits") or kept(p)]
    calls = bz.read([p.label for p in checked] + [p.of for p in checked])
    for plan in checked:
        problems = check(calls, plan, category)
        if problems:
            failed = True
            plan.notes.append("CHECK FAILED: " + "; ".join(problems))

    report = open(args.report, "w") if args.report else None
    for plan in plans:
        record = {"label": plan.label, "action": plan.action, "kind": plan.kind, "file": plan.path,
                  "ci_minutes_per_run": plan.minutes, "detail": plan.detail, "notes": plan.notes}
        print(json.dumps(record))
        if report:
            report.write(json.dumps(record) + "\n")
    counts = {}
    for plan in plans:
        counts[plan.action] = counts.get(plan.action, 0) + 1
    print("%s: %s" % (args.category, ", ".join("%d %s" % (n, a) for a, n in sorted(counts.items()))), file=sys.stderr)
    return 1 if failed else 0


if __name__ == "__main__":
    sys.exit(main())
