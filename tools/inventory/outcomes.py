"""What one run says became of each test of a target: the one place that decides if a name ended.

`build` asks it of the run an inventory is made from, and `compare` of the run under test and of
each reference, so no two readers of a run can hold different rules. It starts from nothing being
ended: a name is ended only where the last attempt of a shard reports a pass or a failure that the
test itself reported, and every other state has its reason.
"""

from typing import NamedTuple

# A case whose test started, and nothing says how it ended.
UNFINISHED = "unfinished"
RESULTS = ("pass", "fail", "skip", UNFINISHED)
ENDED = ("pass", "fail")
WRITERS = ("test", "bazel")
# The states of a name that is not ended, from the one that says least about it.
DOUBLE, UNREPORTED, SKIPPED, LEFT_OUT = "double", "unreported", "skip", "left-out"
WORST = (DOUBLE, UNREPORTED, LEFT_OUT, UNFINISHED, SKIPPED, "fail", "pass")


class Outcome(NamedTuple):
    """What one run number says of one name: its state, and the reason where it is not ended."""

    state: str
    detail: str = ""

    @property
    def ended(self):
        return self.state in ENDED


def ends(result, *, writer, graph_named=False):
    """Whether a result ends the name it is of.

    `writer` is who wrote the report the result is in. Bazel writes one only where the test wrote
    none: one case, named after the file it ran. Its failure is the same whether a test of one
    case failed or a test of many was killed, so it ends nothing. Its pass is the exit status of
    the program itself, so it ends the one case of a target whose cases the rule graph names,
    which `graph_named` says, and no name of a target that reports its own. A report whose writer
    nothing gives ends nothing.
    """
    if writer == "bazel":
        return graph_named and result == "pass"
    return writer == "test" and result in ENDED


def key(held):
    """The test action a result or an action record names: its run number, shard and attempt."""
    held = held or {}
    return tuple(held.get(part) for part in ("run", "shard", "attempt"))


def name_key(held):
    return "run {} shard {} attempt {}".format(*held)


def _actions(target):
    """The test actions of a target's record, or None where it does not say which it had."""
    actions = target.get("actions")
    if isinstance(actions, list) and actions and all(
            isinstance(action, dict) and all(type(part) is int for part in key(action))
            for action in actions):
        return actions
    return None


def shape_problems(target):
    """What a target's record does not say about its own test actions. Without them nothing says
    which run numbers must end a name, or which attempt of a shard is the last."""
    actions = _actions(target)
    if actions is None:
        return ["the run does not say which test actions the target had, so nothing holds each "
                "run number and shard of it to the expected tests"]
    lines = [f"nothing says who wrote the report of {name_key(key(action))}"
             for action in actions if action.get("writer") not in WRITERS]
    known = {key(action) for action in actions}
    lines.extend(sorted({f"{row['name']}: its result names no test action of the target"
                         for row in target.get("tests") or ()
                         if key(row.get("attempt")) not in known}))
    return lines


def standing(target):
    """The last attempt of each shard of each run number, as {run: {shard: action}}. The attempts
    of a shard are its retries, and the last one stands."""
    found = {}
    for action in _actions(target) or ():
        shards = found.setdefault(action["run"], {})
        held = shards.get(action["shard"])
        if held is None or action["attempt"] > held["attempt"]:
            shards[action["shard"]] = action
    return found


def unpassed(target):
    """Why this run of a target is no evidence for the names the target computes: a line for each
    test action that stands and did not pass.

    A run names all that a target computes only where it finished computing them. A Go test that
    failed can have stopped before it named a subtest, and a Bun file that threw while it loaded
    leaves out each case it had still to name, while the report holds the others. No scan of the
    sources says which tests that can be true of, since a test can name its subtests in a helper
    of another package. An action that passed is the only word that every test finished."""
    results = {}
    for row in target.get("tests") or ():
        results.setdefault(key(row.get("attempt")), []).append(row)
    lines = []
    for _, shards in sorted(standing(target).items()):
        for _, action in sorted(shards.items()):
            bad = sorted({row["name"] for row in results.get(key(action), ())
                          if row.get("result") not in ("pass", SKIPPED)})
            if bad or action.get("status") != "PASSED":
                named = f" ({', '.join(bad[:3])}{' and others' if len(bad) > 3 else ''})"
                lines.append(f"{name_key(key(action))} ended {action.get('status')}"
                             f"{named if bad else ''}, so it can have stopped before it named "
                             "each test that it computes")
    return lines


def fresh(targets, view):
    """The outcomes of the targets whose result no cache served: a cached result is no answer for
    a skip of this run."""
    cached = {target["label"] for target in targets if target.get("cached") is not False}
    return {label: found for label, found in view.items() if label not in cached}


def _prefixes(name):
    parts = name.split("/")
    return ("/".join(parts[:count]) for count in range(1, len(parts)))


def _of_one_shard(result, action, graph_named):
    writer = action.get("writer")
    if ends(result, writer=writer, graph_named=graph_named):
        return Outcome(result)
    if writer != "test":
        return Outcome(UNREPORTED, "the test wrote no report of its own, so nothing says which "
                                   "of its tests ran")
    if result == SKIPPED:
        return Outcome(SKIPPED, "reported skipped, so it did not run")
    return Outcome(UNFINISHED, "started, and the run reports no end of it")


def outcomes(target, *, graph_named=False):
    """What each run number of a target says of each name it reports, as {run: {name: Outcome}}.
    A name a run number does not hold here has no result in it at all.

    A name is read from the last attempt of each shard alone: a retry that died before a test
    ended nothing of it, whatever the attempt before says. Two results of one test action are a
    double result, and so are two shards of one run number that report one name, except where the
    report shows that name to have subtests. A target can give each shard a part of one test, and
    each then reports that test; it is ended only where each of them ended it, and a shard that
    reports a subtest of it and nothing of the test itself did not.
    """
    reported = {}
    for row in target.get("tests") or ():
        held = reported.setdefault(key(row.get("attempt")), {})
        held.setdefault(row["name"], []).append(row.get("result"))
    last = standing(target)
    writers = {key(action): action.get("writer") for action in _actions(target) or ()}
    found = {}
    for run, shards in sorted(last.items()):
        by_name = {}
        for shard, action in sorted(shards.items()):
            for name, results in reported.get(key(action), {}).items():
                by_name.setdefault(name, {})[shard] = _of_one_shard(results[0], action, graph_named)
        parents = set()
        for name, held in list(by_name.items()):
            # A name with a `/` in it is a subtest only where a shard reports the test above it: a
            # Bun case and a file Bazel ran have one as well.
            for prefix in _prefixes(name):
                if prefix in by_name:
                    parents.add(prefix)
                    for shard in held:
                        by_name[prefix].setdefault(shard, Outcome(
                            LEFT_OUT, f"{name_key(key(shards[shard]))} reports the subtest {name} "
                                      "of it and no result of it"))
        names = {}
        for name, held in by_name.items():
            if len(held) > 1 and name not in parents:
                names[name] = Outcome(DOUBLE, f"reported by the shards {sorted(held)} of run "
                                              f"{run}, which share no test")
            else:
                names[name] = min(held.values(), key=lambda one: WORST.index(one.state))
        for action, rows in sorted(reported.items(), key=lambda item: str(item[0])):
            # A result that names no action of the target is judged in every run number.
            if action[0] in last and action[0] != run:
                continue
            for name, results in rows.items():
                if len(results) > 1:
                    names[name] = Outcome(DOUBLE, f"reported {len(results)} times by "
                                                  f"{name_key(action)} with the results "
                                                  f"{sorted(map(str, results))}")
                elif name not in names and writers.get(action) != "bazel":
                    # Bazel's one case of an attempt that was run again names no test.
                    names[name] = Outcome(LEFT_OUT, f"{name_key(action)} reported it and the last "
                                                    "attempt of the shard did not")
        found[run] = names
    return found


def ended_names(found):
    """The names each run number ended, as {run: names}."""
    return {run: {name for name, outcome in names.items() if outcome.ended}
            for run, names in found.items()}


def ended_in(name, label, named, by_label):
    """The target, of those a skip's declaration names, that ended the skipped test in each of its
    run numbers of the same run, or None. A test that skips itself in one configuration and must
    run in another has both attempts in the run, and only the declaration says which target the
    other attempt is in. A target is no such witness of its own skip."""
    for other in named:
        found = by_label.get(other)
        if other != label and found and all(
                name in names and names[name].ended for names in found.values()):
            return other
    return None
