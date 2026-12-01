#!/usr/bin/env python3
"""Fills job.yaml from the environment and prints the Job.

    python3 render-job.py < job.yaml > "$TMPDIR/job.yaml"

Each ${NAME} of job.yaml is the variable NAME. job.yaml's header names them and says what each
means. A variable it marks optional drops the line that names it when it is unset or empty; a size
(SIZES) left unset takes its measured value; every other variable is required, and the render
refuses when one is missing. The render also computes what follows from the mode and the sizes: the
driver container's CPU (the pod's CPU less the server's and Postgres's), one attempt's deadline (two
hours, four in mode k14, three in modes tab and k22; an interleaved run of mode tab takes an hour
and its pairs' time where that is more than three hours) and the Job's (three attempts'), and the
CPU-hours and memory GiB-hours of the Job's cost annotations at one attempt's length. It names no
compute class, runtime class, machine size, issue or session: the deployment and the run that render
the Job choose them.
"""
import os
import re
import sys

REQUIRED = (
    "COMMIT", "BASE", "MODE", "SCALE", "TEN_TIMES", "JOB_NAME", "OWNER", "BRANCH", "OMP_SESSION", "OMP_SESSION_TITLE",
    "LABEL_DOMAIN", "COMPUTE_CLASS", "COST_USD",
)
# Each container's size where the run sets none: the server's is the deployment's this judges;
# Postgres's and the volume's are their measured peaks with a margin, Postgres's 3.05 CPUs and
# 8.8 GiB and the volume's 13.5 GiB over the tab runs of 2026-11-24 to 2026-11-30 (job.yaml's
# header; dispatch://INFRA-898/comment/fdb3f43c-6487-453a-958b-bd5e021e30dc). The driver ran at its
# 4-CPU limit (4.01 CPUs), where the kernel can throttle Chromium in a timed load, so it takes 9:
# the pod's 24 CPUs then leave a 32-CPU machine fewer than the server's 9, which job.sh's shape
# requires of a run it judges (dispatch://INFRA-2918/comment/c0ea003c-8ff0-4906-9015-5b82ed858216).
# Its memory, 8Gi, holds its 6.5 GiB peak.
SIZES = {
    "SERVER_CPU": "9", "SERVER_MEMORY": "21Gi", "PG_CPU": "6", "PG_MEMORY": "12Gi", "POD_CPU": "24",
    "DRIVER_MEMORY": "8Gi", "SCRATCH": "32Gi",
}
OPTIONAL = (
    "RUNTIME_CLASS", "GATING_CLASS", "PAINT_RUNS", "CATCHUP", "SPLIT", "FRESH_PROFILE", "BOTH_WAYS",
    "INTERLEAVE_PAIRS", "FROZEN_PATCH_URL", "FROZEN_PATCH_SHA256",
)
# The three of the interleaved mode (mode tab alone, job.yaml's header): set together or not at all.
INTERLEAVE = ("INTERLEAVE_PAIRS", "FROZEN_PATCH_URL", "FROZEN_PATCH_SHA256")
# tab builds the web app and drives Chromium through the paint's cases and the recompute beside the
# measurement; k22 loads and catches up two databases of the one-project fixture, one at the base
# the checks name and one at this head: each takes three hours at most (dispatch://INFRA-2918, T27).
ATTEMPT_HOURS = {"head": 2, "base": 2, "k14": 4, "tab": 3, "k22": 3}
# An interleaved run (INTERLEAVE_PAIRS) runs each of the paint's 4 cases twice a pair, each run with
# a server start and a Chromium of its own and a restart before two of its three loads. A paint case
# took 2 min 46 s in the tab run of 2026-11-29 whose log shows its first case's start and its
# second's, and each run is given 4 minutes. Before its first run the load and the catch-up took
# 27 minutes in that tab run; the interleaved run adds the frozen patch's fetch and the frozen web
# build to the candidate's, and an hour covers them. The recompute drive, which the mode skips, is
# not in it.
INTERLEAVE_RUN_MINUTES = 4
INTERLEAVE_RUNS_PER_PAIR = 4 * 2
INTERLEAVE_BASE_HOURS = 1
ATTEMPTS = 3


def count(name, value, unit="CPUs"):
    if not re.fullmatch(r"[1-9][0-9]*", value):
        sys.exit(f"render-job.py: {name} is a whole number of {unit} from 1, not {value!r}")
    return int(value)


def gib(name, value):
    if not re.fullmatch(r"[1-9][0-9]*Gi", value):
        sys.exit(f"render-job.py: {name} is a whole number of Gi, such as 24Gi, not {value!r}")
    return int(value[:-2])


def main():
    values = {name: os.environ.get(name, "") for name in REQUIRED + OPTIONAL}
    values.update({name: os.environ.get(name) or size for name, size in SIZES.items()})
    missing = [name for name in REQUIRED if not values[name]]
    if missing:
        sys.exit("render-job.py: set " + ", ".join(missing))
    if values["MODE"] not in ATTEMPT_HOURS:
        sys.exit(f"render-job.py: MODE is head, base, k14, tab or k22, not {values['MODE']!r}")
    if values["TEN_TIMES"] not in ("0", "1"):
        sys.exit(f"render-job.py: TEN_TIMES is 0 or 1, not {values['TEN_TIMES']!r}")
    if not re.fullmatch(r"[a-z0-9]([-a-z0-9]{0,40}[a-z0-9])?", values["JOB_NAME"]):
        sys.exit(f"render-job.py: JOB_NAME is a Job name prefix of lower-case letters, digits and dashes, not {values['JOB_NAME']!r}")
    server, pg, pod = count("SERVER_CPU", values["SERVER_CPU"]), count("PG_CPU", values["PG_CPU"]), count("POD_CPU", values["POD_CPU"])
    if pod <= server + pg:
        sys.exit(f"render-job.py: POD_CPU {pod} leaves the driver no CPU beside the server's {server} and Postgres's {pg}")
    memory = gib("SERVER_MEMORY", values["SERVER_MEMORY"]) + gib("PG_MEMORY", values["PG_MEMORY"]) + gib("DRIVER_MEMORY", values["DRIVER_MEMORY"])
    gib("SCRATCH", values["SCRATCH"])
    if values["PAINT_RUNS"]:
        runs = count("PAINT_RUNS", values["PAINT_RUNS"], "runs")
        # k14 judges each project's two reads each as the first read after a restart once.
        if values["MODE"] == "k14" and runs < 2:
            sys.exit(f"render-job.py: PAINT_RUNS is at least 2 in mode k14, so each project's two reads are each the first after a restart once, not {runs}")
    if values["CATCHUP"] and not re.fullmatch(r"[1-9][0-9]*[hm]", values["CATCHUP"]):
        sys.exit(f"render-job.py: CATCHUP is a whole number of hours or minutes, such as 150m, not {values['CATCHUP']!r}")
    for switch in ("SPLIT", "FRESH_PROFILE", "BOTH_WAYS"):
        if values[switch] and (values["MODE"] != "tab" or values[switch] not in ("0", "1")):
            sys.exit(f"render-job.py: {switch} is 1 or 0, in mode tab alone, not {values[switch]!r} in mode {values['MODE']!r}")
    pairs = 0
    given = [name for name in INTERLEAVE if values[name]]
    if given:
        if len(given) != len(INTERLEAVE):
            unset = ", ".join(name for name in INTERLEAVE if not values[name])
            sys.exit("render-job.py: " + ", ".join(INTERLEAVE) + f" are set together or not at all; unset: {unset}")
        if values["MODE"] != "tab":
            sys.exit(f"render-job.py: the interleaved run (INTERLEAVE_PAIRS) is in mode tab alone, not {values['MODE']!r}")
        pairs = count("INTERLEAVE_PAIRS", values["INTERLEAVE_PAIRS"], "pairs")
        # The object goes into a shell variable and a URL path of job.sh: a bucket and an object of
        # plain characters, which job.sh reads (it names no bucket itself).
        if not re.fullmatch(r"gs://[a-z0-9][a-z0-9._-]*/[A-Za-z0-9._/-]+", values["FROZEN_PATCH_URL"]):
            sys.exit(f"render-job.py: FROZEN_PATCH_URL is gs://<bucket>/<object> of letters, digits and . _ - /, not {values['FROZEN_PATCH_URL']!r}")
        if not re.fullmatch(r"[0-9a-f]{64}", values["FROZEN_PATCH_SHA256"]):
            sys.exit(f"render-job.py: FROZEN_PATCH_SHA256 is 64 lower-case hexadecimal digits, not {values['FROZEN_PATCH_SHA256']!r}")
        # The interleaved run measures the first paint alone, on the plain page: none of the three
        # switches is its own.
        on = [switch for switch in ("SPLIT", "FRESH_PROFILE", "BOTH_WAYS") if values[switch] == "1"]
        if on:
            sys.exit("render-job.py: the interleaved run (INTERLEAVE_PAIRS) measures the plain first paint, so " + ", ".join(on) + " is 0 or unset")
    hours = ATTEMPT_HOURS[values["MODE"]]
    if pairs:
        hours = max(hours, INTERLEAVE_BASE_HOURS + -(-pairs * INTERLEAVE_RUNS_PER_PAIR * INTERLEAVE_RUN_MINUTES // 60))
    values["DRIVER_CPU"] = str(pod - server - pg)
    values["ATTEMPT_SECONDS"] = str(hours * 3600)
    values["JOB_DEADLINE_SECONDS"] = str(ATTEMPTS * hours * 3600)
    values["CPU_HOURS"] = str(pod * hours)
    values["MEMORY_GIB_HOURS"] = str(memory * hours)
    names = "|".join(sorted(values, key=len, reverse=True))
    placeholder = re.compile(r"\$\{(" + names + r")\}")
    out = []
    for line in sys.stdin.read().splitlines(keepends=True):
        named = placeholder.findall(line)
        if any(name in OPTIONAL and not values[name] for name in named):
            continue
        out.append(placeholder.sub(lambda m: values[m[1]], line))
    sys.stdout.write("".join(out))


main()
