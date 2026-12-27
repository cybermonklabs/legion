#!/usr/bin/env python3
"""The replacement rule of cb-keyword-equal: production's shapes become queries of the seed.

  pack SAMPLE SHA256             holds the sample to SHA256 and prints it packed for the Job's command
  unpack SAMPLE                  writes the sample that KEYWORD_EQUAL_SAMPLE carries, and checks it
  check SAMPLE                   checks a sample and prints its counts
  draw SAMPLE FACTS DRAWS        writes each record's draws, from the seed's facts (seed-facts.sql)
  settle DRAWS ANSWERS QUERIES   keeps of each record the draw that the base's first pass kept

README.md gives the fields of a record and the rule in words. Every choice is a hash of the record's
id, the draw's number and what is chosen, so one sample and one seed always give the same queries.
Exit 0, 2 where a file is refused, 64 for a usage error.
"""

import base64
import collections
import datetime
import gzip
import hashlib
import json
import math
import os
import re
import sys

DRAWS = 8
# The share of search_items from which search reads one project on its wide path (searchBM25WideShare).
WIDE_SHARE = 0.08
# contracts.SearchQueryMax, the longest text the search route takes.
LONGEST_TEXT = 1000
KINDS = ("issue", "document", "comment", "ask", "message")
WHOLE_KEYS = (None, "space", "compact", "number")
# Linux refuses an argument past 131,072 bytes, and the Job's command is one.
MOST_PACKED = 120_000


class Refused(Exception):
    pass


def pick(options, *salt):
    digest = hashlib.sha256("\x1f".join(map(str, salt)).encode()).digest()
    return options[int.from_bytes(digest[:8], "big") % len(options)]


def class_of(share):
    """The frequency class of a share of the items: half decades, 0 for every item, -4 for 1 in 100."""
    return round(2 * math.log10(share))


# The sample.

RECORD = {
    "id": str, "terms": list, "whole_key": (str, type(None)), "projects": list, "number_project": (int, float, type(None)),
    "kinds": list, "status": (int, float, type(None)), "author": (int, float, type(None)), "since": (int, float, type(None)),
    "until": (int, float, type(None)), "limit": int, "offset": int, "reach": dict, "recorded": dict, "population": dict,
}
TERM = {"classes": list, "keys": int, "strangers": int, "quoted": bool, "negated": bool, "colon": bool}
REACH = {"restricted": bool, "every": bool, "share": (int, float)}
RECORDED = {"path": str, "named_key": bool, "key_answered": (bool, type(None)), "capped": bool, "broadened": bool}


def hold(value, fields, where):
    if not isinstance(value, dict):
        raise Refused(f"{where} is no object")
    for name, kinds in fields.items():
        if name not in value or not isinstance(value[name], kinds):
            raise Refused(f"{where} has no {name} of the form README.md gives")


def is_operator(term):
    return bool(term.get("or") or term.get("quoted") or term.get("negated"))


def is_condition(term):
    """Whether search holds every row to the term: an operator, or word:word, which it reads as a phrase."""
    return is_operator(term) or bool(term.get("colon"))


def has_operators(record):
    """Whether a named issue is held to the query's match, which a word:word alone does not ask for (searchNamedKeyMeets)."""
    return record["whole_key"] is None and any(is_operator(term) for term in record["terms"])


def read_sample(data, name):
    records, seen = [], set()
    for number, line in enumerate(data.decode("utf-8").splitlines(), start=1):
        if not line.strip():
            continue
        where = f"{name} line {number}"
        try:
            record = json.loads(line)
        except ValueError as error:
            raise Refused(f"{where} is no JSON: {error}") from error
        hold(record, RECORD, where)
        hold(record["reach"], REACH, f"{where}, reach")
        hold(record["recorded"], RECORDED, f"{where}, recorded")
        for term in record["terms"]:
            if term.get("or") is not True:
                hold(term, TERM, f"{where}, a term")
        for project in record["projects"]:
            hold(project, {"share": (int, float), "readable": bool}, f"{where}, a project")
        hold(record["population"], {"named_key": int, "capped_count": int}, f"{where}, population")
        if record["whole_key"] not in WHOLE_KEYS or not set(record["kinds"]) <= set(KINDS):
            raise Refused(f"{where} has an unknown whole_key or kind")
        if not 1 <= record["limit"] <= 50 or record["offset"] < 0:
            raise Refused(f"{where} has a page no search route takes")
        if record["id"] in seen:
            raise Refused(f"{where} repeats the record {record['id']}")
        seen.add(record["id"])
        records.append(record)
    if not records:
        raise Refused(f"{name} holds no record")
    # Without one, the head's change to the named key's test decides nothing, and no control can show it.
    if not any(record["recorded"]["named_key"] and has_operators(record) for record in records):
        raise Refused(f"{name} holds no record that names an issue key beside a quote, an exclusion or an OR: take another 24 hours")
    if not any(record["recorded"]["capped"] for record in records):
        raise Refused(f"{name} holds no record whose count reached the cap: take another 24 hours")
    return records


def describe(records):
    counts = collections.Counter()
    for record in records:
        recorded = record["recorded"]
        counts[recorded["path"]] += 1
        counts.update(name for name in ("named_key", "capped", "broadened") if recorded[name])
        counts["with operators"] += has_operators(record)
        counts["named key with operators"] += recorded["named_key"] and has_operators(record)
        counts["words"] += sum(len(term.get("classes", ())) for term in record["terms"])
    return f"{len(records)} records; as recorded: " + ", ".join(f"{name} {count}" for name, count in sorted(counts.items()))


# The seed.

class Seed:
    def __init__(self, facts):
        self.items = facts["items"]
        self.projects = [(key, count / self.items) for key, count in facts["projects"]]
        self.statuses = [(value, count / self.items) for value, count in facts["statuses"]]
        self.authors = [(value, count / self.items) for value, count in facts["authors"]]
        self.written = facts["written"]
        self.word_class = {word: class_of(count / self.items) for word, count in facts["words"]}
        self.by_class = collections.defaultdict(list)
        for word in sorted(self.word_class):
            self.by_class[self.word_class[word]].append(word)
        self.rarest = min(self.by_class)
        self.anchors = facts["anchors"]
        for anchor in self.anchors:
            anchor["at"] = datetime.datetime.fromisoformat(anchor["written"])
            anchor["runs"] = self.runs(anchor["text"])
            anchor["words"] = sorted({word for run in anchor["runs"] for word in run})

    def runs(self, text):
        """The runs of neighbouring words of text that are each a word of the seed's vocabulary."""
        runs, end = [[]], None
        for token in re.finditer(r"(?<![^\s])[A-Za-z]+(?![^\s.])", text):
            word = token.group().lower()
            if token.start() != end or word not in self.word_class:
                runs.append([])
            if word in self.word_class:
                runs[-1].append(word)
                end = token.end() + 1
        return [run for run in runs if run]

    def word(self, wanted, without, *salt):
        """A word of the class nearest to wanted that holds one outside without, or of any where none does."""
        classes = sorted(self.by_class, key=lambda found: (abs(found - wanted), -found))
        for near in classes:
            words = [word for word in self.by_class[near] if word not in without]
            if words:
                return pick(words, *salt)
        return pick(self.by_class[classes[0]], *salt)


def like(options, share, *salt):
    """A value of about share: one of those whose class is nearest to share's, the rarest for 0."""
    if not options:
        return None
    distance = {value: abs(class_of(found) - class_of(share)) if share > 0 else class_of(found) for value, found in options}
    return pick([value for value, _ in options if distance[value] == min(distance.values())], *salt)


def reader_of(reach, seed, *salt):
    """The projects of the seed whose share of the items is nearest to the caller's."""
    if reach["every"]:
        return [key for key, _ in seed.projects]
    shares = dict(seed.projects)
    keys = sorted(shares)
    sets = [[key for place, key in enumerate(keys) if chosen >> place & 1] for chosen in range(1, 2 ** len(keys) - 1)]
    distance = [abs(sum(shares[key] for key in sees) - reach["share"]) for sees in sets]
    nearest = min(distance)
    return pick([sees for sees, found in zip(sets, distance) if found - nearest < 1e-9], *salt)


def project_like(seed, project, sees, taken, *salt):
    """A project of about the named one's share, on its side of the wide path's share where one is."""
    options = [(key, share) for key, share in seed.projects if (key in sees) == project["readable"] and key not in taken]
    side = [(key, share) for key, share in options if (share >= WIDE_SHARE) == (project["share"] >= WIDE_SHARE)]
    return like(side or options, project["share"], *salt)


def draw(record, seed, number):
    """The query of draw number for record."""
    salt = (record["id"], number)
    sees = reader_of(record["reach"], seed, record["id"], "reader")
    query = {"text": "", "kinds": record["kinds"], "limit": record["limit"], "offset": record["offset"],
             "reader": {"restricted": record["reach"]["restricted"], "sees": sees}, "names": []}
    named = []
    for place, project in enumerate(record["projects"]):
        key = project_like(seed, project, sees, named, *salt, "project", place)
        if key is not None:
            named.append(key)
    if len(named) == 1:
        query["project"] = named[0]
    elif named:
        query["projects"] = named
    if record["status"] is not None:
        query["status"] = like(seed.statuses, record["status"], *salt, "status")
    if record["author"] is not None:
        query["author"] = like(seed.authors, record["author"], *salt, "author")
    if record["since"] is not None:
        query["since"] = seed.written[round((1 - record["since"]) * 100)]
    if record["until"] is not None:
        query["until"] = seed.written[round(record["until"] * 100)]

    fits = anchors_of(seed, query, named or sees)
    issues = [anchor for anchor in fits if anchor["kind"] == "issue"] or [
        anchor for anchor in seed.anchors if anchor["kind"] == "issue" and anchor["project"] in sees]
    if named and record["recorded"]["key_answered"] is False and not has_operators(record):
        # Without an operator, only its project can have kept the issue off the page.
        issues = [anchor for anchor in seed.anchors if anchor["kind"] == "issue" and anchor["project"] in sees and anchor["project"] not in named] or issues
    if record["whole_key"] is not None:
        write_whole_key(record, seed, query, issues, salt)
        return query
    together = any(is_condition(term) for term in record["terms"]) and not record["recorded"]["broadened"]
    keys = sum(term.get("keys", 0) for term in record["terms"] if not term.get("negated"))
    first = pick(issues, *salt, "key") if keys and issues else None
    anchor = None
    if together:
        # The words of a query that kept the issue it names are that issue's own.
        anchor = first if first and record["recorded"]["key_answered"] is not False else pick(fits, *salt, "anchor") if fits else None
    write_terms(record, seed, query, Words(seed, record, anchor, number, salt), issues, first)
    return query


def anchors_of(seed, query, projects):
    since, until = (datetime.datetime.fromisoformat(query[name]) if query.get(name) else None for name in ("since", "until"))
    return [anchor for anchor in seed.anchors
            if anchor["project"] in projects and (not query["kinds"] or anchor["kind"] in query["kinds"])
            and query.get("status") in (None, anchor["status"]) and query.get("author") in (None, anchor["author"])
            and (since is None or anchor["at"] >= since) and (until is None or anchor["at"] < until)]


def write_whole_key(record, seed, query, issues, salt):
    """A query that is one key and nothing else, in a form that search reads as the key (searchKeyForms)."""
    if not issues:
        raise Refused("the seed holds no issue the reader may read")
    key = pick(issues, *salt, "key")["id"]
    project, _, digits = key.partition("-")
    query["names"] = [key]
    query["text"] = {"space": f"{project} {digits}", "compact": project + digits, "number": digits}[record["whole_key"]]
    if record["whole_key"] == "number" and record["number_project"] is not None:
        query["number_project"] = project


class Words:
    """Chooses the words of one draw: from the anchor where the query's words must stand together in
    one item, else from the whole vocabulary."""

    def __init__(self, seed, record, anchor, number, salt):
        self.seed, self.anchor, self.number, self.salt = seed, anchor, number, salt
        # A later draw takes each word half a decade commoner than the last, so that it finds rows.
        self.commoner = max(0, number - DRAWS // 2 + 1)
        self.taken, self.place = set(), 0

    def wanted(self, found):
        if found is None:
            return self.seed.rarest + self.commoner
        return min(0, found + self.commoner)

    def one(self, found, outside=False):
        self.place += 1
        salt = (*self.salt, "word", self.place)
        if found is None and self.number == 0:
            # No item of production holds the word, and none of the seed holds this one.
            return "zq" + "".join(pick("bcdfghjklm", *salt, letter) for letter in range(8))
        wanted = self.wanted(found)
        if outside:
            return self.seed.word(wanted, set(self.anchor["words"]) if self.anchor else (), *salt)
        own = [word for word in self.anchor["words"] if word not in self.taken] if self.anchor else []
        if not own:
            own = [self.seed.word(wanted, self.taken, *salt)]
        nearest = min(abs(self.seed.word_class[word] - wanted) for word in own)
        word = pick([word for word in own if abs(self.seed.word_class[word] - wanted) == nearest], *salt)
        self.taken.add(word)
        return word

    def side_by_side(self, classes):
        """As many neighbouring words of the anchor as classes, near those classes; None where it has none."""
        self.place += 1
        count = len(classes)
        spans = [run[at:at + count] for run in (self.anchor["runs"] if self.anchor else ()) for at in range(len(run) - count + 1)]
        if not spans:
            return None
        distance = [sum(abs(self.seed.word_class[word] - self.wanted(found)) for word, found in zip(span, classes)) for span in spans]
        return pick([span for span, found in zip(spans, distance) if found == min(distance)], *self.salt, "span", self.place)


def write_terms(record, seed, query, words, issues, first):
    texts, spare = [], [first["id"]] if first else []
    for place, term in enumerate(record["terms"]):
        if term.get("or"):
            texts.append("OR")
            continue
        parts = []
        for index in range(term["keys"]):
            if spare and not term["negated"]:
                key = spare.pop()
            elif issues:
                key = pick(issues, *words.salt, "key", place, index)["id"]
            else:
                continue
            parts.append(key)
            if not term["negated"]:
                query["names"].append(key)
        # What looks like a key and names no issue, such as utf-8.
        parts += [f"ZQ-{pick(range(1, 99), *words.salt, 'stranger', place, index)}" for index in range(term["strangers"])]
        classes = term["classes"]
        if len(classes) > 1 and not term["negated"] and (chosen := words.side_by_side(classes)):
            parts += chosen
        else:
            parts += [words.one(found, outside=term["negated"]) for found in classes]
        # A word that search passes over leaves a word that it passes over.
        parts = parts or ["the"]
        # Search reads a compound word as a phrase of its parts, which no text of the seed holds, so
        # beside a condition, where all of them must be met, the parts stand as words.
        text = (":" if term["colon"] else " " if term["quoted"] or words.anchor else "-").join(parts)
        texts.append(("-" if term["negated"] else "") + (f'"{text}"' if term["quoted"] else text))
    while len(" ".join(texts)) > LONGEST_TEXT:
        texts.pop()
    query["text"] = " ".join(texts)


def draws_of(record, seed):
    recorded = record["recorded"]
    return {"id": record["id"],
            "wants": {"key": recorded["key_answered"] if record["offset"] == 0 else None, "capped": recorded["capped"]},
            "draws": [draw(record, seed, number) for number in range(DRAWS)]}


def settle(draws, answers):
    """Each record with the one draw its first reference read kept."""
    kept = {answer["id"]: answer["draw"] for answer in answers}
    if len(kept) != len(answers) or set(kept) != {record["id"] for record in draws}:
        raise Refused("the first pass did not answer each record once")
    return [{**record, "draw": kept[record["id"]], "draws": [record["draws"][kept[record["id"]]]]} for record in draws]


# The files.

def read_lines(path):
    with open(path, encoding="utf-8") as file:
        return [json.loads(line) for line in file if line.strip()]


def write_lines(path, records):
    with open(path, "w", encoding="utf-8") as file:
        file.writelines(json.dumps(record, sort_keys=True) + "\n" for record in records)


def read_bytes(path):
    with open(path, "rb") as file:
        return file.read()


def pack(path, sha256):
    data = read_bytes(path)
    found = hashlib.sha256(data).hexdigest()
    if found != sha256:
        raise Refused(f"{path} has sha256 {found}, not {sha256}")
    print(f"{path}: {describe(read_sample(data, path))}", file=sys.stderr)
    packed = base64.b64encode(gzip.compress(data, 9, mtime=0)).decode()
    if len(packed) > MOST_PACKED:
        raise Refused(f"{path} packs to {len(packed)} bytes, past the {MOST_PACKED} the Job's command can hold: take fewer records")
    print(packed)


def unpack(path):
    data = gzip.decompress(base64.b64decode(os.environ["KEYWORD_EQUAL_SAMPLE"], validate=True))
    found, wanted = hashlib.sha256(data).hexdigest(), os.environ["KEYWORD_EQUAL_SAMPLE_SHA256"]
    if found != wanted:
        raise Refused(f"the command's sample has sha256 {found}, not {wanted}")
    with open(path, "wb") as file:
        file.write(data)
    check(path)


def check(path):
    data = read_bytes(path)
    print(f"{path}: sha256 {hashlib.sha256(data).hexdigest()}; {describe(read_sample(data, path))}")


def write_draws(sample, facts, path):
    seed = Seed(json.loads(read_bytes(facts)))
    records = [draws_of(record, seed) for record in read_sample(read_bytes(sample), sample)]
    write_lines(path, records)
    print(f"{path}: {len(records)} records of {DRAWS} draws each, sha256 {hashlib.sha256(read_bytes(path)).hexdigest()}")
    for record in records[:10]:
        print(f"  {record['id']}: {record['draws'][0]['text']}")


def write_queries(draws, answers, path):
    records = settle(read_lines(draws), read_lines(answers))
    write_lines(path, records)
    chosen = collections.Counter(record["draw"] for record in records)
    print(f"{path}: {len(records)} records, sha256 {hashlib.sha256(read_bytes(path)).hexdigest()}; "
          "records by the draw kept: " + ", ".join(f"{number}: {count}" for number, count in sorted(chosen.items())))


COMMANDS = {"pack": (pack, 2), "unpack": (unpack, 1), "check": (check, 1), "draw": (write_draws, 3), "settle": (write_queries, 3)}


def main(arguments):
    command, takes = COMMANDS.get(arguments[0], (None, 0)) if arguments else (None, 0)
    if command is None or len(arguments) != takes + 1:
        print(__doc__, file=sys.stderr)
        return 64
    try:
        command(*arguments[1:])
    except (Refused, OSError, ValueError, KeyError) as error:
        print(f"replace.py {arguments[0]} refuses its input: {error}", file=sys.stderr)
        return 2
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
