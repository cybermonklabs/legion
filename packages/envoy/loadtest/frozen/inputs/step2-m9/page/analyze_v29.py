#!/usr/bin/env python3
"""Read c-page's recorded measurements at the frozen head.

The output keeps v23's original readings beside the later first-save mean rule.
Status-move bounds are per Job: stop at 20 timed non-first saves or 100 timed runs.
Today's status-move request and click gates include every timed run; the new page's
R43 gate includes every run, including warm-ups. Controls and diagnostic variants
remain separate readings and do not replace a failed deciding run.
"""
import collections, json, math, re, statistics, sys

# analyze_v29.py: analyze.py with the save gate of Verification v29 (INFRA-7290 verification-md v29, block #c-page) and
# v29's pooled judgement of an act after three noisy Jobs (its save and today's click time). Every other gate is
# analyze.py's, unchanged; analyze_v29.md maps each v29 clause to the code that implements it.
# The status move's first-save mean is decided only by a log with the line "CPF-JUDGES first-save" (cpagefz.sh's JUDGES;
# Verification v33): the mean is over every timed first save of the Job's 100 turns, whatever its other gates say, and
# none of those gates decides anything there, nor counts any run of that log in a pool, a set-aside or another log's
# request gate. A Job with no timed first save is "no reading", never a pass, a re-run too, since each such log is read by
# itself. So is one with fewer than 100 timed turns, unless its first saves already sum to more than 1,500 ms, which
# fails. In every other log the first-save mean is recorded and decides nothing.
# A log with the line "CPF-JUDGES requests" decides the request gate alone, and its runs join the act's (Verification
# v33: "in every Job of this check ..., the Jobs that trace the act's requests included"). The share rule pools the
# head's runs of the act over the logs read, as it pools main's; the per-run clause holds each run alone.
# Verification v39: a route that fails a head run by a per-run clause, or the act by the share rule, while at most one in
# ten of the act's head runs send it more than main's usual count, is judged on a larger sample instead: every counted run
# of the act at that width, at least SAMPLE_RUNS of each server. The act then fails on the shares. A head run above every
# run of main waits for a forced run, which no log holds, so such a verdict is never a pass here; main's own chain in a
# warm-up run excuses no run there, since the sample takes the place of the clause that it excuses. A control reads a
# planted fault on its own runs, so the clauses decide there.
SAMPLE_RUNS = 400

def p(values, q):
    v = sorted(values)
    return v[max(0, math.ceil(q / 100 * len(v)) - 1)] if v else None

runs = collections.defaultdict(list)          # label -> [(side, record, job)]
first = {}                                    # (label, side, run) -> yes/no
pid_of = {}                                   # (label, side, run) -> the backend that ran the save
paid = collections.defaultdict(set)           # (pair label, backend pid) -> mark functions the tenth control slowed on it
groups, rows, failed_req, meta = [], [], collections.Counter(), collections.defaultdict(list)
pair_status = {}
pool_idle = {}                                # log -> harness|production|<n>s
judges = {}                                   # log -> all|first-save|requests
for path in sys.argv[1:]:
    job = path
    for line in open(path, encoding="utf-8", errors="replace"):
        line = line.rstrip("\n")
        i = line.find("CPF-")
        if i < 0:
            continue
        line = line[i:]
        if line.startswith("CPF-PAIRJSON "):
            label, side, rest = line[len("CPF-PAIRJSON "):].split(" | ", 2)
            try:
                runs[label].append((side, json.loads(rest), job))
            except ValueError:
                pass
        elif line.startswith("CPF-SAVEPID "):
            m = re.match(r"CPF-SAVEPID (\S+) side=(\S+) run=(\d+) .*?pid=(\S+) .*?first=(yes|no)", line)
            if m:
                first[(m.group(1), m.group(2), int(m.group(3)))] = m.group(5)
                pid_of[(m.group(1), m.group(2), int(m.group(3)))] = m.group(4)
        elif line.startswith("CPF-POOL-IDLE "):
            pool_idle[job] = line.split()[1]
        elif line.startswith("CPF-JUDGES "):
            judges[job] = line.split()[1]
        elif line.startswith("CPF-CTL10-PAID "):
            m = re.match(r"CPF-CTL10-PAID (\S+) .*?\[(\d+)\].*zz_ctl10 first call of (\S+)", line)
            if m:
                paid[(m.group(1), m.group(2))].add(m.group(3))
        elif line.startswith("CPF-GROUP "):
            groups.append((job, line))
        elif line.startswith("CPF-ROW "):
            rows.append((job, line))
        elif line.startswith("CPF-FAILED-REQUEST "):
            failed_req[(job, line.split(" | ")[0][len("CPF-FAILED-REQUEST "):])] += 1
        elif line.startswith("CPF-PAIR "):
            m = re.match(r"CPF-PAIR (\S+):(\S+) status=(\d+)", line)
            if m:
                pair_status[(m.group(2), m.group(1))] = int(m.group(3))
            meta[job].append(line)
        elif line.startswith(("CPF-TREE", "CPF-BUILT", "CPF-BASE-OVERLAY", "CPF-CATALOG-DIFF", "CPF-TEMPLATE", "CPF-POSTGRES", "CPF-CPUS", "CPF-PAIR ", "CPF-FAILED ", "CPF-OVER", "CPF-WEB-CONTROL", "CPF-DONE")):
            meta[job].append(line)

def route_of(req, page_issue, keep_query=False):
    method, path = req.split(" ", 2)[:2]
    bare, _, query = path.partition("?")
    segs = []
    for seg in bare.split("/"):
        if seg and seg == page_issue:
            segs.append("{issue}")
        elif re.fullmatch(r"[A-Z][A-Z0-9]*-[0-9]+", seg):
            segs.append("{key}")
        elif re.fullmatch(r"[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}", seg):
            segs.append("{id}")
        elif seg.isdigit():
            segs.append("{n}")
        else:
            segs.append(seg)
    r = f"{method} {'/'.join(segs)}"
    return r + ("?" + query if keep_query and query else "")

def counts(r):
    c = collections.Counter()
    for req in r.get("requests") or []:
        c[route_of(req, r.get("page_issue"))] += 1
    return c

def act_of(label):
    return label.split("_", 1)[1]

OWN = "GET /api/v1/issues/{issue}"
out = []
def say(s):
    out.append(s)
    print(s)

say("# c-page freeze verdicts")
for job, lines in sorted(meta.items()):
    for l in lines:
        if l.startswith(("CPF-TREE", "CPF-BUILT", "CPF-CPUS", "CPF-POSTGRES", "CPF-FAILED ", "CPF-DONE")):
            say(f"META {job.rsplit('/', 1)[-1]} | {l[:400]}")
for path in sys.argv[1:]:
    say(f"pool idle: {pool_idle.get(path, 'not logged')}" + (f" | {path.rsplit('/', 1)[-1]}" if len(sys.argv) > 2 else ""))
    if judges.get(path, "all") != "all":
        say(f"judges: {'the first-save bound' if judges[path] == 'first-save' else 'the request gate'} alone | {path.rsplit('/', 1)[-1]}")

# A Job that decides the first-save bound alone runs under another pool setting than the rest, so none of its runs
# joins another Job's gate or pool, and each is judged by itself.
first_only = {}
for label, rs in runs.items():
    jobs = sorted({job for _, _, job in rs})
    first_only[label] = any(judges.get(job) == "first-save" for job in jobs)
    if first_only[label] and len(jobs) > 1:
        sys.exit(f"analyze_v29.py: {label} is in {len(jobs)} logs, one of them a Job that decides the first-save bound alone: read each by itself")
# A Job that decides the request gate alone (JUDGES=requests, the trace Jobs of one act) is untimed: its runs join the
# act's request gate and share, and no verdict of a time is taken from it.
requests_only = {label: any(judges.get(job) == "requests" for _, _, job in rs) for label, rs in runs.items()}
def joins_all(label):
    return not first_only[label] and not requests_only[label]

def timing_key(label, page, width, act):
    control = re.match(r"[ci]_(ctl\d+)", label)
    return page, width, act, control.group(1) if control else "original"

# Main's timed runs of each act at each width, over every Job (the request gate's pool).
def width_act(label):
    return label[0], re.sub(r"^[ci]_", "", label)
# A log that decides the first-save bound alone has a pool of its own: its figures are read against its own main, and
# no other log's gate sees its runs.
def pool_key(label, page, act):
    return label if first_only[label] else label[0], page, act
# v33's share rule reads the head's runs "over the same runs" as main's, those of every Job of the act at this width. A
# control's label reads a build that holds a planted fault, so no act's share takes its runs.
def head_key(label, page, act):
    return (label, page, act) if re.match(r"[ci]_ctl", label) else pool_key(label, page, act)
pool_main = collections.defaultdict(list)       # (width, act record name) -> main counted runs
pool_warm = collections.defaultdict(list)
pool_head = collections.defaultdict(list)       # the same key, or a control's label -> (label, log, head paired run)
for label, rs in runs.items():
    for side, r, job in rs:
        if side == "head" and r.get("set") == "paired":
            pool_head[head_key(label, r.get("page"), r.get("act"))].append((label, job, r))
        if side != "main":
            continue
        key = pool_key(label, r.get("page"), r.get("act"))
        if r.get("set") in ("paired", "spread-1", "spread-2"):
            pool_main[key].append(r)
        elif r.get("set") == "warm":
            pool_warm[key].append((job, r))

# Save gate, Verification v29, block #c-page. Each clause quoted beside the code that implements it.
def v29_save(label):
    """One act's save gate in one Job; None for the status move and for an act with no main paired runs."""
    rs = runs[label]
    head = [r for s, r, _ in rs if s == "head"]
    # v29: "On both pages, each listed act's save but the status move's, ..."
    if not head or (head[0].get("act") or "").startswith("Status move"):
        return None
    by_run = lambda xs: sorted(xs, key=lambda x: x.get("run"))
    hp = by_run([r for s, r, _ in rs if s == "head" and r.get("set") == "paired"])
    mp = by_run([r for s, r, _ in rs if s == "main" and r.get("set") == "paired"])
    m1 = by_run([r for s, r, _ in rs if s == "main" and r.get("set") == "spread-1"])
    m2 = by_run([r for s, r, _ in rs if s == "main" and r.get("set") == "spread-2"])
    if not mp:
        return None
    isfirst = lambda side, x: first.get((label, side, x.get("run"))) == "yes"
    # v29: "That p90 is taken, on each server, by nearest rank over the timed turns, head and main paired, in which
    # neither server's save is the first save of that act on its database connection, so that both p90s rank the
    # same number of saves: a turn that holds a first save on either server leaves out both of its saves."
    # "Head and main run in turns, run by run": the head's k-th paired run and main's k-th paired run form turn k,
    # main's run being the head run's next turn (checked; a turn that does not line up is named).
    turns = list(zip(hp, mp))
    misaligned = [(a.get("run"), b.get("run")) for a, b in turns
                  if a.get("turn") is None or b.get("turn") is None or b.get("turn") != a.get("turn") + 1]
    shared = [(a, b) for a, b in turns if a.get("save_ms") is not None and b.get("save_ms") is not None
              and not isfirst("head", a) and not isfirst("main", b)]
    h = [a["save_ms"] for a, _ in shared]
    m = [b["save_ms"] for _, b in shared]
    # v29: "the Job first runs the act on main twice, and that spread is the difference of the two p90s, each taken by
    # nearest rank over the same number of saves: each set's latest saves that are not the first save of that act on
    # their connection, as many as the smaller set has."
    s1 = [x["save_ms"] for x in m1 if x.get("save_ms") is not None and not isfirst("main", x)]
    s2 = [x["save_ms"] for x in m2 if x.get("save_ms") is not None and not isfirst("main", x)]
    n = min(len(s1), len(s2))
    k1, k2 = s1[len(s1) - n:], s2[len(s2) - n:]
    out = {"page": head[0].get("page"), "width": head[0].get("width"), "act": head[0].get("act"),
           "key": timing_key(label, head[0].get("page"), head[0].get("width"), head[0].get("act")),
           "job": next(j for s, _, j in rs if s == "head"),
           "turns": len(turns), "unpaired": abs(len(hp) - len(mp)), "misaligned": misaligned, "h": h, "m": m,
           "s1": s1, "s2": s2, "k1": k1, "k2": k2,
           "first_head": sum(1 for a, b in turns if isfirst("head", a) and not isfirst("main", b)),
           "first_main": sum(1 for a, b in turns if isfirst("main", b) and not isfirst("head", a)),
           "first_both": sum(1 for a, b in turns if isfirst("head", a) and isfirst("main", b))}
    spread = abs(p(k1, 90) - p(k2, 90)) if k1 else None
    # v29: "takes at most main's p90 for the same save plus the larger of 5 ms and the spread that main shows against
    # itself, in the same Job."
    bound = p(m, 90) + max(5, spread) if h and k1 else None
    # v29: "Where fewer than 15 of the 20 timed turns remain, the act runs again in a new Job, so that each p90 against
    # main ranks at least 15 saves on each side"
    if len(shared) < 15:
        v = "new-job"
    elif not k1:
        v = "incomplete"
    # v29: "The spread counts at most 15 ms: where main against main differs by more than 15 ms for an act, the Job is
    # too noisy for that act, and the act is run again in a new Job, with no wider bound."
    elif spread > 15:
        v = "noisy"
    else:
        v = "pass" if p(h, 90) <= bound else "fail"
    out.update(spread=spread, bound=bound, verdict=v)
    return out

save_v29 = {label: v29_save(label) for label in runs}
# v29: "after three such Jobs for one act and width, the act goes to INFRA-7172's architect with them, and no result of
# that act is recorded until that architect rules." The count runs over the Jobs (logs) given to this run.
counted = [s for label, s in save_v29.items() if s and joins_all(label)]
new_jobs = collections.Counter(s["key"] for s in counted if s["verdict"] == "new-job")
noisy_jobs = collections.Counter(s["key"] for s in counted if s["verdict"] == "noisy")
for label, s in save_v29.items():
    if s and joins_all(label) and s["verdict"] == "new-job" and new_jobs[s["key"]] >= 3:
        s["verdict"] = "architect"
log_order = {path: i for i, path in enumerate(sys.argv[1:])}
click_v29 = {}                                  # label -> today's click gate of one Job, for the pooled judgement

def rank(values):
    """'k-th largest of n' for nearest rank's p90 of values."""
    n = len(values)
    if not n:
        return "no saves"
    k = n - max(0, math.ceil(90 / 100 * n) - 1)
    return f"{k}{({1: 'st', 2: 'nd', 3: 'rd'}.get(k, 'th') if k not in (11, 12, 13) else 'th')} largest of {n}"

verdicts = {}
for label in sorted(runs):
    rs = runs[label]
    head = [r for s, r, _ in rs if s == "head"]
    main = [r for s, r, _ in rs if s == "main"]
    if not head:
        say(f"ACT {label} | no head runs")
        continue
    page, act = head[0].get("page"), head[0].get("act")
    width = head[0].get("width")
    sets = collections.defaultdict(list)
    for s, r, _ in rs:
        sets[(s, r.get("set"))].append(r)
    hp, mp = sets[("head", "paired")], sets[("main", "paired")]
    m1, m2 = sets[("main", "spread-1")], sets[("main", "spread-2")]
    lines = [f"ACT {label} | page={page} width={width} act={act} | runs head={len(head)} main={len(main)}"]
    for side in ("head", "main"):
        status = pair_status.get((label, side))
        if status is not None:
            lines.append(f"  Playwright {side}: status={status}; verdict={'pass' if status == 0 else 'fail'}")
            verdicts[(label, f"playwright_{side}")] = "pass" if status == 0 else "fail"
    is_status = act.startswith("Status move")
    # Save.
    if is_status:
        def status_reading(lab):
            """The head's paired runs of lab in run order, each with its first-save flag and backend."""
            ordered = sorted((x for s, x, _ in runs[lab] if s == "head" and x.get("set") == "paired" and x.get("marks")), key=lambda x: x.get("run"))
            return [(x.get("run"), first.get((lab, "head", x.get("run"))), pid_of.get((lab, "head", x.get("run"))), x["marks"]["total_ms"], x["marks"]["self_ms"]) for x in ordered]
        ordered = status_reading(label)
        v23 = ordered[:20]
        mk = [ms for _, _, _, ms, _ in v23]
        calls = sorted({x["marks"]["calls"] for x in hp if x.get("marks")})
        v = "incomplete" if len(mk) < 20 else ("pass" if p(mk, 90) <= 15 else "fail")
        first20 = sorted(hp, key=lambda x: x.get("run"))[:20]
        selfp = p([x["marks"]["self_ms"] for x in first20 if x.get("marks")], 90)
        rec = f" | save recorded: head p90={p([x['save_ms'] for x in first20], 90)} main p90={p([x['save_ms'] for x in sorted(mp, key=lambda x: x.get('run'))[:20]], 90)}" if mp else ""
        lines.append(f"  marks (v23, the first 20 paired runs): total_time p90={p(mk, 90)} (n={len(mk)}, max={max(mk) if mk else None}) self_time p90={selfp} bound=15 calls/save={calls}{rec} verdict={v}")
        # Mark bounds use one Job's timed runs, through its 20th non-first save or
        # its 100th timed run. Reaching 100 short is fail; ending earlier without 20 is short.
        later, firsts, sampled = [], [], []
        for run, f, pid, ms, sms in ordered:
            if len(later) == 20 or len(sampled) == 100:
                break
            sampled.append((run, f, pid, ms, sms))
            if f == "no":
                later.append((run, pid, ms, sms))
            elif f == "yes":
                firsts.append((run, pid, ms, sms))
        if first_only[label]:
            firsts = [(run, pid, ms, sms) for run, f, pid, ms, sms in ordered[:100] if f == "yes"]
        lv = [ms for _, _, ms, _ in later]
        lself = [sms for _, _, _, sms in later]
        fv = [ms for _, _, ms, _ in firsts]
        mark_p90 = p(lv, 90)
        self_p90 = p(lself, 90)
        complete = len(later) == 20
        reach = "pass" if complete else ("fail" if len(sampled) == 100 else "short")
        p90_verdict = ("pass" if mark_p90 <= 15 else "fail") if complete else reach
        fmean = statistics.mean(fv) if fv else None
        if not first_only[label]:
            first_verdict = "recorded, decides nothing"
        elif len(ordered) < 100:
            # The mean of at most 100 first saves is above 15 ms once they sum to more than 1,500 ms.
            first_verdict = "fail" if sum(fv) > 1500 else f"no reading ({len(ordered)} of the 100 timed turns)"
        elif fmean is None:
            first_verdict = "no reading (no timed first save in the 100 turns)"
        else:
            first_verdict = "pass" if fmean <= 15 else "fail"
        unnamed = [run for run, f, *_ in (ordered[:100] if first_only[label] else sampled) if f not in ("yes", "no")]
        paired_main = [(x.get("run"), first.get((label, "main", x.get("run"))),
                        pid_of.get((label, "main", x.get("run")))) for x in mp]
        lines.append(f"  marks (v24, per Job): non-first-save p90={mark_p90} self_time p90={self_p90}"
                     f" (n={len(lv)}, range={min(lv) if lv else None}-{max(lv) if lv else None})"
                     f" bound=15 verdict={p90_verdict}; reaches 20 within 100 timed runs:"
                     f" used={len(sampled)} verdict={reach}; first-save mean={None if fmean is None else round(fmean, 4)}"
                     f" (n={len(fv)}) bound=15 verdict={first_verdict}")
        lines.append(f"  status sample (run, backend, total_ms): non-first={[(r, pid, ms) for r, pid, ms, _ in later]}; first={[(r, pid, ms) for r, pid, ms, _ in firsts]}; unnamed={unnamed}")
        lines.append(f"  status backends over every paired run:"
                     f" head runs={len(hp)} first={sum(first.get((label, 'head', x.get('run'))) == 'yes' for x in hp)}"
                     f" distinct={len({pid_of.get((label, 'head', x.get('run'))) for x in hp} - {None})};"
                     f" main runs={len(mp)} first={sum(f == 'yes' for _, f, _ in paired_main)}"
                     f" distinct={len({pid for _, _, pid in paired_main} - {None})}")
        if "ctl10" in label:
            measured = {x.get("run"): x["marks"]["by_function"] for x in hp if x.get("marks")}
            slowed = [(run, pid, ms, {name: stats[1] for name, stats in measured[run].items() if stats[1] >= 100})
                      for run, pid, ms, _ in firsts]
            lines.append(f"  tenth control first saves, functions with >=100 ms total_time in the save's sample:"
                         f" (run, backend, total_ms, functions)={slowed}")
            log_paid = [(run, pid, sorted(paid.get((label, pid), ()))) for run, pid, _, _ in firsts]
            lines.append(f"  tenth control retained first-call LOG evidence: {log_paid}")
        verdicts[(label, "marks")] = v
        verdicts[(label, "marks_v25_p90")] = p90_verdict
        if first_only[label]:
            verdicts[(label, "marks_v25_first")] = first_verdict
        verdicts[(label, "marks_v25_reach")] = reach
    elif mp:
        sv = save_v29[label]
        h, m, k1, k2 = sv["h"], sv["m"], sv["k1"], sv["k2"]
        spread, bound, v = sv["spread"], sv["bound"], sv["verdict"]
        fh = [x["save_ms"] for x in head if first.get((label, "head", x.get("run"))) == "yes"]
        fm = [x["save_ms"] for x in main if first.get((label, "main", x.get("run"))) == "yes"]
        mh, mm = (statistics.median(fh) if fh else None), (statistics.median(fm) if fm else None)
        fv = "pass" if mh is None or (mm is not None and mh <= mm + 15) else "fail"
        ah, am = (round(statistics.mean(fh), 2) if fh else None), (round(statistics.mean(fm), 2) if fm else None)
        fv24 = "pass" if ah is None or (am is not None and ah <= am + 15) else "fail"
        unnamed = {s: sum(1 for x in xs if (label, s, x.get("run")) not in first) for s, xs in (("head", head), ("main", main))}
        key = sv["key"]
        lines.append(f"  save (v29: timed turns, head and main paired, where neither server's save is a first save on its connection):"
                     f" shared turns {len(h)} of {sv['turns']} (left out for a first save: head {sv['first_head']}, main {sv['first_main']}, both {sv['first_both']});"
                     f" head p90={p(h, 90)} = {rank(h)}; main p90={p(m, 90)} = {rank(m)};"
                     f" main against main spread={spread}: spread-1 p90={p(k1, 90)} = {rank(k1)}, spread-2 p90={p(k2, 90)} = {rank(k2)}"
                     f" (each set's latest non-first saves, as many as the smaller set has; non-first saves {len(sv['s1'])} and {len(sv['s2'])});"
                     f" bound={bound} verdict={v}")
        if v in ("pass", "fail"):
            applied = (f"against the bound: head p90 {p(h, 90)} {'<=' if v == 'pass' else '>'} {bound}"
                       + ("; a save that fails its bound runs again once in a new Job" if v == "fail" else ""))
        elif v in ("new-job", "architect"):
            applied = (f"new Job: {len(h)} of the {sv['turns']} timed turns remain, fewer than 15; new-Job readings for this act and width"
                       f" in the logs read: {new_jobs[key]}"
                       + ("; three reached: the act goes to INFRA-7172's architect, and no result of it is recorded until that architect rules"
                          if v == "architect" else "; the third sends the act to INFRA-7172's architect"))
        elif v == "noisy":
            applied = (f"too noisy: main against main {spread} ms > 15; the act runs again in a new Job, with no wider bound;"
                       f" noisy readings for this act and width in the logs read: {noisy_jobs[key]}"
                       + ("; three reached: v29 judges the act over three of these Jobs' runs pooled (the 'pooled (v29) save' line)"
                          if noisy_jobs[key] >= 3 else ""))
        else:
            applied = "incomplete: a spread set has no save that is not a first save, so there is no spread to rank"
        if sv["unpaired"] or sv["misaligned"]:
            applied += f"; turns that do not line up: unpaired runs {sv['unpaired']}, misaligned (head run, main run) {sv['misaligned']}"
        lines.append(f"  save rule applied (v29): {applied}")
        lines.append(f"  first saves: head n={len(fh)} median={mh} mean={ah} {sorted(fh)}; main n={len(fm)} median={mm} mean={am} {sorted(fm)};"
                     f" v23 median diff={None if mh is None or mm is None else round(mh - mm, 1)} bound=+15 verdict={fv};"
                     f" v24 mean diff={None if ah is None or am is None else round(ah - am, 2)} bound=+15 verdict={fv24}"
                     f" | runs whose connection the reader did not name: head {unnamed['head']}, main {unnamed['main']}")
        verdicts[(label, "save")] = v
        verdicts[(label, "first")] = fv
        verdicts[(label, "first_v24")] = fv24
    # Today's page: requests and click.
    if page == "today" and mp:
        pool = pool_main[pool_key(label, page, act)]
        hc, mc = [counts(r) for r in hp], [counts(r) for r in pool]
        dist = lambda xs: "{" + ", ".join(f"{v}x{xs.count(v)}" for v in sorted(set(xs))) + "}"
        failing, shares, dropped, parts, never = [], [], [], [], []
        warm = pool_warm[pool_key(label, page, act)]
        act_runs = pool_head[head_key(label, page, act)]
        act_heads = [r for _, _, r in act_runs]
        ac = [counts(r) for r in act_heads]
        maxes = {k: max(c.get(k, 0) for c in mc) for k in set().union(*mc)}
        def over_main(r):
            """Each route that r sends more times than any one of main's counted runs, with the place of its first such request."""
            seen, at = collections.Counter(), {}
            for i, req in enumerate(r.get("requests") or []):
                k = route_of(req, r.get("page_issue"))
                seen[k] += 1
                if seen[k] > maxes.get(k, 0) + ((r.get("notices") or 0) if k == OWN else 0):
                    at.setdefault(k, i)
            return at
        def main_chain(job, r, bad_at):
            """The requests of r, a run of job, from bad_at on, and main's warm-up run there that sent the same sequence, or None."""
            tail = [route_of(x, r.get("page_issue"), True) for x in r["requests"][bad_at:]]
            for w in [w for at_job, w in warm if at_job == job]:
                seq = [route_of(x, w.get("page_issue"), True) for x in w.get("requests") or []]
                if any(seq[j:j + len(tail)] == tail for j in range(len(seq) - len(tail) + 1)):
                    return tail, f"main warm-up run {w.get('run')} ({job.rsplit('/', 1)[-1]})"
            return tail, None
        unexplained, sampled, sample = set(), {}, []
        sampling = not first_only[label] and not re.match(r"[ci]_ctl", label)
        for _, job, r in act_runs if sampling else []:
            at = over_main(r)
            if at and not main_chain(job, r, min(at.values()))[1]:
                unexplained.update(at)
        above, mine = [], set().union(*hc, *mc)
        for k in sorted(mine.union(*ac)):
            hv, mv = [c.get(k, 0) for c in hc], [c.get(k, 0) for c in mc]
            most = max(mv)
            usual = max(set(mv), key=lambda x: (mv.count(x), -x))
            own_notices = lambda r: (r.get("notices") or 0) if k == OWN else 0
            head_share = lambda rs, cs: sum(1 for r, c in zip(rs, cs) if max(0, c.get(k, 0) - own_notices(r)) > usual) / len(rs) * 100
            hs, label_share = head_share(act_heads, ac), head_share(hp, hc)
            ms = sum(1 for v in mv if v > usual) / len(mv) * 100
            told = f"{k}: head {hs:.1f}% of the act's {len(act_heads)} runs, main {ms:.1f}% of its {len(mv)}, this label's head {label_share:.1f}% of {len(hp)} (usual {usual})"
            if hs or ms:
                above.append(told)
            beyond = hs > ms + 2.0 + 1e-9
            if sampling and (k in unexplained or beyond) and hs <= 10 + 1e-9:
                sampled[k] = ("needs the larger sample" if min(len(act_heads), len(mv)) < SAMPLE_RUNS
                              else "fail" if beyond else "waits for forced runs")
                sample.append(f"{told}: {sampled[k]}")
            elif beyond:
                shares.append(f"{told}: more than main's + 2")
            if k not in mine:
                continue
            if most == 0:
                never.append(k)
            if all(v > 0 for v in mv) and not any(c.get(k, 0) for c in ac):
                dropped.append(k)
            parts.append(f"{k}: head {dist(hv)} main {dist(mv)}")
        for job, r in [(job, r) for own, job, r in act_runs if own == label]:
            at = over_main(r)
            if not at:
                continue
            bad_at, c = min(at.values()), counts(r)
            over = lambda routes: "; ".join(f"{k} sent {c[k]}, main at most {maxes.get(k, 0)} in its {len(pool)} counted runs" for k in sorted(routes))
            tail, chain = main_chain(job, r, bad_at)
            if chain:
                lines.append(f"  requests: run {r.get('run')} is main's own chain from request {bad_at}: {tail} as in {chain}")
            elif at.keys() - sampled.keys():
                failing.append(f"run {r.get('run')}: {over(at.keys() - sampled.keys())}")
            rare = at.keys() & sampled.keys()
            if rare:
                lines.append(f"  requests above every run of main: run {r.get('run')} of {'/'.join(job.split('/')[-2:])}: {over(rare)};"
                             f" its requests up to there: {r['requests'][:max(at[k] for k in rare) + 1]}")
        missing = [f"{x.get('server')} run {x.get('run')}" for x in hp + pool if not (isinstance(x.get("request_window"), dict) and x["request_window"].get("found") is True)]
        rv = ("no-flush" if missing else "fail" if failing or shares or dropped or "fail" in sampled.values()
              else next((s for s in ("needs the larger sample", "waits for forced runs") if s in sampled.values()), "pass"))
        late = collections.Counter()
        for x in hp + pool:
            for q in (x.get("request_window") or {}).get("late_requests") or []:
                late[(x.get("server"), q.split(" +")[0].split("?")[0])] += 1
        lines.append(f"  requests (against main's {len(pool)} timed runs of the act at this width in every Job): {'; '.join(parts)}"
                     f" | routes main sent in none of them: {', '.join(never) or 'none'}"
                     f" | head notices {dist([r.get('notices') or 0 for r in hp])}"
                     f"{' | missing flush: ' + '; '.join(missing[:8]) if missing else ''}"
                     f"{' | failing runs: ' + '; '.join(failing) if failing else ''}"
                     f" | runs above main's usual count: {'; '.join(above) or 'none'}"
                     f"{' | share: ' + '; '.join(shares) if shares else ''}{' | larger sample: ' + '; '.join(sample) if sample else ''}"
                     f"{' | dropped: ' + ', '.join(dropped) if dropped else ''}"
                     f" | requests in the window's last 100 ms: {dict(late) or 'none'} verdict={rv}")
        verdicts[(label, "requests")] = rv
        c1, c2 = [x["elapsed_ms"] for x in m1], [x["elapsed_ms"] for x in m2]
        cm, ch = [x["elapsed_ms"] for x in mp], [x["elapsed_ms"] for x in hp]
        if min(len(c1), len(c2), len(cm), len(ch)) >= 20:
            cs = abs(statistics.median(c1) - statistics.median(c2))
            cb = statistics.median(cm) + 25
            cv = "noisy" if cs > 15 else ("pass" if statistics.median(ch) <= cb else "fail")
            lines.append(f"  click: head median={statistics.median(ch):.1f} main median={statistics.median(cm):.1f} bound={cb:.1f} main against main={cs:.1f}"
                         f" | recorded: head p90={p(ch, 90):.1f} main p90={p(cm, 90):.1f}; above 200 ms head {sum(1 for x in ch if x > 200)} of {len(ch)}, main {sum(1 for x in cm + c1 + c2 if x > 200)} of {len(cm + c1 + c2)} verdict={cv}")
            verdicts[(label, "click")] = cv
            verdicts[(label, "click_median")] = statistics.median(ch)
            click_v29[label] = {"key": timing_key(label, page, width, act), "job": next(j for s, _, j in rs if s == "head"),
                                "c1": c1, "c2": c2, "cm": cm, "ch": ch, "spread": cs, "verdict": cv}
        else:
            lines.append(f"  click: incomplete (main spread-1={len(c1)} spread-2={len(c2)} paired={len(cm)} head paired={len(ch)})")
            verdicts[(label, "click")] = "incomplete"
    if page == "new" and hp:
        def over_limits(x):
            lim = x.get("limits")
            if lim:
                return [f"{k}={v}" for k, v in lim.items() if v is not None and v > 200]
            return [f"click={x['elapsed_ms']}"] if x.get("elapsed_ms") is not None and x["elapsed_ms"] > 200 else []
        # v24 holds each run to R43, warm-ups included (the spec writes their lines too).
        ho = [(x.get("set"), x.get("run"), over_limits(x)) for x in head if over_limits(x)]
        mo = [(x.get("set"), x.get("run"), over_limits(x)) for x in main if over_limits(x)]
        lv = "main-too-slow" if mo else ("fail" if ho else "pass")
        lines.append(f"  R43 (200 ms each, every run, warm-ups included): head runs over: {ho or 'none'} of {len(head)}; main runs over: {mo or 'none'} of {len(main)}"
                     f" | head click p50={p([x['elapsed_ms'] for x in hp], 50)} p90={p([x['elapsed_ms'] for x in hp], 90)} max={max(x['elapsed_ms'] for x in head)} verdict={lv}")
        verdicts[(label, "r43")] = lv
    # How many saves opened a new connection, per side and run set, so the record shows each Job's connection churn.
    for side in ("head", "main"):
        parts = []
        for set_name in ("paired", "spread-1", "spread-2", "warm"):
            ns = [r.get("run") for s, r, _ in rs if s == side and r.get("set") == set_name]
            if not ns:
                continue
            keys = [(label, side, n) for n in ns if (label, side, n) in pid_of]
            part = (f"{set_name}: saves {len(ns)}, first saves {sum(first[k] == 'yes' for k in keys)},"
                    f" distinct backends {len({pid_of[k] for k in keys})}")
            if len(keys) < len(ns):
                part += f" (backend logged for {len(keys)})"
            parts.append(part)
        lines.append(f"  churn {side}: " + "; ".join(parts))
    only = {"marks_v25_first"} if first_only[label] else {"requests", "playwright_head", "playwright_main"} if requests_only[label] else None
    if only:
        for key in [k for k in verdicts if k[0] == label and k[1] not in only]:
            del verdicts[key]
        lines.append(f"  this Job decides {'the first-save bound' if first_only[label] else 'the request gate'} alone: every other verdict above is recorded and decides nothing")
    for l in lines:
        say(l)

# v29: "After three Jobs too noisy for one act, that act, whether its save or the click time of today's page, is judged
# over the runs of those three Jobs pooled, against the same bound, and the record names each Job's spread and the
# pooled spread of main against main for that act. Where the pooled spread still passes 15 ms, the act is not judged by
# the pooled runs: it goes to INFRA-7172's architect with the three Jobs"
def three_noisy(readings):
    """Per act and width with three or more noisy Jobs among the logs read: those Jobs, in the order the logs were given."""
    by_act = collections.defaultdict(list)
    for label, r in readings.items():
        if r and r["verdict"] == "noisy" and joins_all(label):
            by_act[r["key"]].append((log_order.get(r["job"], len(log_order)), label, r))
    return {key: sorted(xs, key=lambda x: (x[0], x[1])) for key, xs in by_act.items() if len(xs) >= 3}

pooled = []
for key, js in sorted(three_noisy(save_v29).items(), key=lambda kv: str(kv[0])):
    used, later = js[:3], js[3:]
    # Save, pooled: the three Jobs' shared-turn saves on each side, and each Job's equalised spread sets (its latest
    # non-first saves, as many as its smaller set has), concatenated, so both pooled spread sets hold the same count.
    H = [x for _, _, r in used for x in r["h"]]
    M = [x for _, _, r in used for x in r["m"]]
    K1 = [x for _, _, r in used for x in r["k1"]]
    K2 = [x for _, _, r in used for x in r["k2"]]
    spread = abs(p(K1, 90) - p(K2, 90))
    bound = p(M, 90) + max(5, spread)
    v = "architect" if spread > 15 else ("pass" if p(H, 90) <= bound else "fail")
    each = "; ".join(f"{label} ({r['job'].rsplit('/', 1)[-1]}) spread={r['spread']}" for _, label, r in used)
    rest = f"; later noisy Jobs not pooled: {', '.join(label for _, label, _ in later)}" if later else ""
    rule = ("pooled spread passes 15 ms: not judged by the pooled runs; the act goes to INFRA-7172's architect with the three Jobs"
            if v == "architect" else f"head p90 {p(H, 90)} {'<=' if v == 'pass' else '>'} {bound}")
    pooled.append(f"pooled (v29) save: page={key[0]} width={key[1]} act={key[2]} family={key[3]} | Jobs: {each}{rest} | shared turns {len(H)};"
                  f" head p90={p(H, 90)} = {rank(H)}; main p90={p(M, 90)} = {rank(M)}; spread-1 p90={p(K1, 90)} = {rank(K1)},"
                  f" spread-2 p90={p(K2, 90)} = {rank(K2)}; pooled spread={spread}; bound={bound} verdict={v} ({rule})")
    for _, label, _ in used:
        verdicts[(label, "save_pooled")] = v
for key, js in sorted(three_noisy(click_v29).items(), key=lambda kv: str(kv[0])):
    used, later = js[:3], js[3:]
    # Click time of today's page, pooled: the three Jobs' runs in the click gate's own form (medians; main against main
    # over the two spread sets; bound main's median + 25 ms), concatenated.
    C1 = [x for _, _, r in used for x in r["c1"]]
    C2 = [x for _, _, r in used for x in r["c2"]]
    CM = [x for _, _, r in used for x in r["cm"]]
    CH = [x for _, _, r in used for x in r["ch"]]
    cs = abs(statistics.median(C1) - statistics.median(C2))
    cb = statistics.median(CM) + 25
    v = "architect" if cs > 15 else ("pass" if statistics.median(CH) <= cb else "fail")
    each = "; ".join(f"{label} ({r['job'].rsplit('/', 1)[-1]}) main against main={r['spread']:.1f}" for _, label, r in used)
    rest = f"; later noisy Jobs not pooled: {', '.join(label for _, label, _ in later)}" if later else ""
    rule = ("pooled main against main passes 15 ms: not judged by the pooled runs; the act goes to INFRA-7172's architect with the three Jobs"
            if v == "architect" else f"head median {statistics.median(CH):.1f} {'<=' if v == 'pass' else '>'} {cb:.1f}")
    pooled.append(f"pooled (v29) click: page={key[0]} width={key[1]} act={key[2]} family={key[3]} | Jobs: {each}{rest} |"
                  f" head median={statistics.median(CH):.1f} over {len(CH)}; main median={statistics.median(CM):.1f} over {len(CM)};"
                  f" spread-1 median={statistics.median(C1):.1f} over {len(C1)}, spread-2 median={statistics.median(C2):.1f} over {len(C2)};"
                  f" pooled main against main={cs:.1f}; bound={cb:.1f} verdict={v} ({rule})")
    for _, label, _ in used:
        verdicts[(label, "click_pooled")] = v
if pooled:
    say("# pooled (v29)")
    for l in pooled:
        say(l)


say("# groups and rows")
for job, l in groups + rows:
    say(f"{l[:600]}")
say("# failed requests (status 499 or 5xx) in the servers' logs, by Job and pair side")
for (job, k), n in sorted(failed_req.items()):
    say(f"FAILED-REQUEST {job.rsplit('/', 1)[-1]} {k} lines={n}")
json.dump({f"{a}|{b}": v for (a, b), v in verdicts.items()}, sys.stderr)
sys.stderr.write("\n")
