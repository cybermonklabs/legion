#!/usr/bin/env python3
"""Turns a day of search records into the sample of cb-keyword-equal, with no text of the deployment.

  shapes.py RAW SHAPES

RAW holds the records of a window of at most 24 hours as GET /api/v1/search-records gives them, one
JSON object a line. SHAPES gets the sample, one object a line in the form README.md gives. It prints
only counts: the records left out and why, and those of each path before and after the sampling.

A shape holds counts, classes and names of a fixed list. Its id is a hash of the record's id, so the
sample cannot be traced to a record without RAW; hold_no_text refuses a shape that holds any other
string. An error names a line of RAW and never what the line holds.

What a record does not say, and what stands for it:
  a word's frequency   Where a query without a condition or a filter matched fewer items than the cap,
                       each of its words is rare, and where it matched none, each is in no item. Any
                       other word goes by its length: a short word is taken to be common. No
                       measurement stands behind that rule.
  a project's size     Large where a search of that project alone took the wide path that day, else small.
  an issue key         A word of a key's form is one where its project is named elsewhere in RAW, unless
                       the search could only have led with that issue and did not.
  the caller's reach   A caller whose plain searches of every project took the narrow path and never the
                       wide one is a restricted member, taken to read half of the items. Any other
                       caller reads every project. A project that a search names is one it may read.
  a filter's share     Fixed: STATUS_SHARE, AUTHOR_SHARE, SINCE_SHARE and UNTIL_SHARE.
  the capped count     A total of 1,000 or more.

Exit 0, 2 where RAW or a shape is refused, 64 for a usage error.
"""

import collections
import hashlib
import json
import re
import sys

import replace

CAP = 1000
RARE = -6
LARGE_PROJECT, SMALL_PROJECT = 0.4, 0.05
RESTRICTED_SHARE = 0.5
STATUS_SHARE, AUTHOR_SHARE, SINCE_SHARE, UNTIL_SHARE = 0.2, 0.05, 0.3, 0.6
PATHS = ("wide", "narrow", "builtin")
ID = re.compile(r"r-[0-9a-f]{16}")

KEY = re.compile(r"(?<!\w)([A-Za-z][A-Za-z0-9]{1,9})-([0-9]{1,9})(?!\w|\.[0-9])")
SPACED_KEY = re.compile(r"([A-Za-z][A-Za-z0-9]{1,9})\s+([0-9]{1,9})")
NUMBER = re.compile(r"[0-9]{1,9}")
TOKEN = re.compile(r'(-?)("[^"]*"?|[^\s"]+)')
# PostgreSQL's list of English words that its text search passes over (english.stop).
STOP_WORDS = frozenset("""
i me my myself we our ours ourselves you your yours yourself yourselves he him his himself she her hers herself it its itself
they them their theirs themselves what which who whom this that these those am is are was were be been being have has had
having do does did doing a an the and but if or because as until while of at by for with about against between into through
during before after above below to from up down in out on off over under again further then once here there when where why how
all any both each few more most other some such no nor not only own same so than too very s t can will just don should now
""".split())

# How many records of each path the sample takes at most: more of the paths that the head changes, and
# every one of the paths that few searches take.
MOST = {"named_key": 100, "named_key_operators": 100, "capped_count": 100, "later_page": 1000, "filtered": 1000}
MOST_OF_ANOTHER = 40


def filters_of(record):
    return record.get("filters") or {}


def bm25_read(record):
    return next((step for step in record.get("steps") or [] if step.get("name") == "bm25_read"), None)


def left_out(record):
    """Why a record gives no shape, or None."""
    read = bm25_read(record)
    if read is None:
        return "no bm25_read step"
    if read.get("outcome") != "ok" or read.get("path") not in PATHS:
        return "a bm25_read step that failed or names no path"
    if record.get("words_cut"):
        return "words cut short"
    if filters_of(record).get("as_of"):
        return "a search at a past time"
    if not (record.get("words") or "").strip():
        return "no words"
    if not 1 <= record["page_limit"] <= 50:
        return "a page that no search route takes"
    return None


def narrows(record):
    return any(filters_of(record).get(name) for name in ("status", "author", "since", "until"))


def tokens_of(words):
    """The terms as search reads them: whether each is excluded, quoted, an OR or a word:word condition, and its text."""
    found = []
    for dash, body in TOKEN.findall(words):
        quoted = body.startswith('"')
        found.append({"or": not dash and body == "OR", "negated": dash == "-" and not body.startswith("-"), "quoted": quoted,
                      "colon": not quoted and re.search(r"\w:\w", body) is not None, "text": body.strip('"')})
    return found


def has_condition(tokens):
    return any(token[name] for token in tokens for name in ("or", "negated", "quoted", "colon"))


class Day:
    """What the day's records together say of the projects and the callers."""

    def __init__(self, records):
        self.projects, self.large = set(), set()
        paths = collections.defaultdict(set)
        for record in records:
            filters = filters_of(record)
            named = filters.get("projects") or []
            self.projects.update(named)
            self.projects.update(filter(None, [filters.get("number_project")]))
            self.projects.update(hit["owner"]["project"] for hit in record.get("results") or [] if hit.get("owner"))
            path = bm25_read(record)["path"]
            if len(named) == 1 and path == "wide":
                self.large.add(named[0])
            if not named and not narrows(record) and not has_condition(tokens_of(record["words"])):
                paths[caller_of(record)].add(path)
        self.restricted = {caller for caller, taken in paths.items() if "narrow" in taken and "wide" not in taken}

    def share(self, project):
        return LARGE_PROJECT if project in self.large else SMALL_PROJECT


def caller_of(record):
    return record.get("caller_kind"), record.get("caller_id")


def issues_on_page(record):
    """The issue keys of the page, and whether the page shows every hit: one the reader of RAW may not see has no kind."""
    hits = record.get("results") or []
    return {hit["id"] for hit in hits if hit.get("kind") == "issue"}, all(hit.get("kind") for hit in hits)


class Keys:
    """Which words of a query name an issue, and whether its first page held one of them."""

    def __init__(self, record, tokens, day):
        self.projects, self.answered = day.projects, False
        self.page, self.sees_page = issues_on_page(record)
        self.first_page = record["page_offset"] == 0
        filters = filters_of(record)
        # Such a search always leads with an issue that it names and may read, so its absence shows there is none.
        self.leads = self.first_page and self.sees_page and record.get("total") is not None and not (
            has_condition(tokens) or narrows(record) or filters.get("projects") or "issue" not in (filters.get("kinds") or ["issue"]))
        self.form = self.whole(record["words"].strip())

    def whole(self, words):
        """The form of a query that is one key and nothing else (searchKeyForms), a dash apart, or None."""
        if NUMBER.fullmatch(words):
            return "number" if self.held(any(key.rpartition("-")[2] == str(int(words)) for key in self.page)) else None
        if match := SPACED_KEY.fullmatch(words):
            return "space" if self.names(*match.groups()) else None
        splits = [(words[:at], words[at:]) for at in range(2, 11) if NUMBER.fullmatch(words[at:])] if words.isalnum() else []
        return "compact" if any(self.names(*split) for split in splits) else None

    def names(self, project, number):
        return project.upper() in self.projects and self.held(f"{project.upper()}-{int(number)}" in self.page)

    def held(self, held):
        self.answered = self.answered or held
        return held or not self.leads

    def count(self, text):
        found = KEY.findall(text)
        named = sum(self.names(*key) for key in found)
        return named, len(found) - named

    def answer(self):
        if self.answered:
            return self.first_page or None
        return False if self.first_page and self.sees_page else None


def class_of_word(word, record, plain):
    total = record.get("total")
    if plain and total == 0:
        return None
    if plain and total is not None and total < CAP:
        return RARE
    if not word.isalpha():
        return -4
    return -1 if len(word) <= 4 else -2 if len(word) <= 7 else -3


def shape_of(record, day):
    tokens = tokens_of(record["words"])
    keys = Keys(record, tokens, day)
    filters = filters_of(record)
    condition = has_condition(tokens)
    plain = not condition and not narrows(record) and not filters.get("kinds") and not filters.get("projects")
    terms, named = [], keys.form is not None
    for token in tokens:
        if token["or"]:
            terms.append({"or": True})
            continue
        known, strangers = keys.count(token["text"])
        named = named or known > 0 and not token["negated"]
        words = [word for word in re.findall(r"[^\W_]+", KEY.sub(" ", token["text"]).lower()) if word not in STOP_WORDS]
        terms.append({"classes": [class_of_word(word, record, plain) for word in words], "keys": known, "strangers": strangers,
                      "quoted": token["quoted"], "negated": token["negated"], "colon": token["colon"]})
    restricted = caller_of(record) in day.restricted
    projects = filters.get("projects") or []
    shape = {
        "id": "r-" + hashlib.sha256(record["id"].encode()).hexdigest()[:16],
        "terms": terms, "whole_key": keys.form,
        "projects": [{"share": day.share(project), "readable": True} for project in projects],
        "number_project": day.share(filters["number_project"]) if filters.get("number_project") else None,
        "kinds": filters.get("kinds") or [],
        "status": STATUS_SHARE if filters.get("status") else None, "author": AUTHOR_SHARE if filters.get("author") else None,
        "since": SINCE_SHARE if filters.get("since") else None, "until": UNTIL_SHARE if filters.get("until") else None,
        "limit": record["page_limit"], "offset": record["page_offset"],
        "reach": {"restricted": restricted, "every": not restricted, "share": RESTRICTED_SHARE if restricted else 1.0},
        "recorded": {"path": bm25_read(record)["path"], "named_key": named, "key_answered": keys.answer() if named else None,
                     "capped": (record.get("total") or 0) >= CAP, "broadened": bool(record.get("broadened"))},
    }
    return shape


def paths_of(shape):
    """The paths a record is sampled for, by what it recorded and its words."""
    recorded, terms = shape["recorded"], shape["terms"]
    conditions = shape["whole_key"] is None and any(replace.is_condition(term) for term in terms)
    negated = any(term.get("negated") for term in terms)
    held = {
        "named_key": recorded["named_key"],
        "named_key_operators": recorded["named_key"] and replace.has_operators(shape),
        "whole_key": shape["whole_key"] is not None,
        "capped_count": recorded["capped"],
        "broadened": recorded["broadened"],
        "wide": recorded["path"] == "wide",
        "narrow": recorded["path"] == "narrow",
        "builtin": recorded["path"] == "builtin",
        "one_project": len(shape["projects"]) == 1,
        "several_projects": len(shape["projects"]) > 1,
        "condition_first": conditions and not negated,
        "negated_condition": negated,
        "restricted": shape["reach"]["restricted"],
        "later_page": shape["offset"] > 0,
        "filtered": any(shape[name] is not None for name in ("status", "author", "since", "until")),
        "kinds": bool(shape["kinds"]),
    }
    return [path for path, holds in held.items() if holds]


def sample(shapes):
    """The first shapes of each path in the order of their ids, which are hashes, and each path's count of all."""
    by_path = collections.defaultdict(list)
    for shape in sorted(shapes, key=lambda shape: shape["id"]):
        for path in paths_of(shape):
            by_path[path].append(shape["id"])
    taken = {name for path, ids in by_path.items() for name in ids[:MOST.get(path, MOST_OF_ANOTHER)]}
    held = {path: len(ids) for path, ids in by_path.items()}
    population = {path: held.get(path, 0) for path in ("named_key", "capped_count")}
    return [{**shape, "population": population} for shape in sorted(shapes, key=lambda shape: shape["id"]) if shape["id"] in taken], held


def hold_no_text(value):
    """Refuses a shape that holds a string other than a hashed id or a name of the fixed lists."""
    if isinstance(value, dict):
        for part in value.values():
            hold_no_text(part)
    elif isinstance(value, list):
        for part in value:
            hold_no_text(part)
    elif isinstance(value, str) and value not in replace.KINDS + PATHS + replace.WHOLE_KEYS and not ID.fullmatch(value):
        raise replace.Refused("a shape would hold text of a record")


def read_raw(path):
    records = {}
    with open(path, encoding="utf-8") as file:
        for number, line in enumerate(file, start=1):
            if not line.strip():
                continue
            try:
                record = json.loads(line)
                records[record["id"]] = record
            except (ValueError, KeyError, TypeError):
                raise replace.Refused(f"line {number} of the raw records is no record") from None
    return list(records.values())


def main(arguments):
    if len(arguments) != 2:
        print(__doc__, file=sys.stderr)
        return 64
    try:
        records = read_raw(arguments[0])
        reasons = collections.Counter(filter(None, map(left_out, records)))
        kept = [record for record in records if left_out(record) is None]
        day = Day(kept)
        chosen, held = sample([shape_of(record, day) for record in kept])
        for shape in chosen:
            hold_no_text(shape)
        replace.read_sample("\n".join(map(json.dumps, chosen)).encode(), "the sample")
        replace.write_lines(arguments[1], chosen)
    except replace.Refused as error:
        print(f"shapes.py refuses its input: {error}", file=sys.stderr)
        return 2
    except (OSError, AttributeError, KeyError, TypeError, ValueError) as error:
        # The message of such an error can quote a record.
        print(f"shapes.py cannot read the raw records: {type(error).__name__}", file=sys.stderr)
        return 2
    print(f"{len(records)} records; left out: " + (", ".join(f"{count} with {why}" for why, count in reasons.most_common()) or "none"))
    print(f"{len(day.projects)} projects named, {len(day.large)} of them large; {len(day.restricted)} callers taken for restricted members")
    after = collections.Counter(path for shape in chosen for path in paths_of(shape))
    print(f"{len(kept)} records with a BM25 read, {len(chosen)} in the sample; by path, before and after:")
    for path, count in held.items():
        print(f"  {path}: {count}, {after[path]}")
    print(f"{arguments[1]}: sha256 {hashlib.sha256(replace.read_bytes(arguments[1])).hexdigest()}")
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
