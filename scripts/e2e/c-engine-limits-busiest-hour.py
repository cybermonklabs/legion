"""c-engine-limits' read of production's busiest hour of Dispatch requests, counts only.

Usage: LOGGING_PROJECT=<project of the container logs> python3 c-engine-limits-busiest-hour.py CHECKPOINT_DIR [--days N]

It prints counts and times only, never a log line's text.

1. From Cloud Monitoring it reads the log entries Dispatch's server containers (namespace
   dispatch, container envoy-dispatch) wrote in each whole UTC hour of the last N days (default
   30, the default log bucket's retention), into CHECKPOINT_DIR/hours.json, or takes that file
   when it is there.
2. It reads hours in descending entry total. For each it counts every request line
   (`msg="dispatch: request"`) by method and route from Cloud Logging, and writes the counts to
   CHECKPOINT_DIR/hour-<start>.json as soon as the hour is read; an hour with a file is not read
   again.
3. It stops once the next unread hour's entry total is below the most request lines of an hour
   read. A request line is one of the containers' entries, so no unread hour can hold more request
   lines than that: it prints that proof, then the busiest hour's counts by route, most first.

The access token is asked for again every 10 minutes and after a 401. A 429 or 503 is asked again
after a pause. A run without LOGGING_PROJECT or CHECKPOINT_DIR is refused with exit 2.
"""
import datetime
import json
import os
import re
import subprocess
import sys
import time
import urllib.error
import urllib.parse
import urllib.request

MONITORING = os.environ.get("MONITORING_URL", "https://monitoring.googleapis.com")
LOGGING = os.environ.get("LOGGING_URL", "https://logging.googleapis.com")
CONTAINERS = ('resource.type="k8s_container" AND resource.labels.namespace_name="dispatch" '
              'AND resource.labels.container_name="envoy-dispatch"')
REQUEST_LINE = re.compile(r"\bmethod=([A-Z]+) route=(\S+)")
TOKEN_LIFE = 600


class Token:
    def __init__(self):
        self.value, self.taken = "", 0.0

    def get(self, fresh=False):
        if fresh or not self.value or time.monotonic() - self.taken > TOKEN_LIFE:
            supplied = os.environ.get("ACCESS_TOKEN_COMMAND")
            command = supplied.split() if supplied else ["gcloud", "auth", "print-access-token"]
            self.value = subprocess.run(command, check=True, stdout=subprocess.PIPE, text=True).stdout.strip()
            self.taken = time.monotonic()
        return self.value


def call(url, token, body=None):
    """The JSON answer of one GET (or POST of body); a new token after 401, a pause after 429 and 503."""
    fresh = False
    for attempt in range(10):
        data = None if body is None else json.dumps(body).encode()
        request = urllib.request.Request(url, data=data, headers={"Authorization": "Bearer " + token.get(fresh),
                                                                  "Content-Type": "application/json"})
        fresh = False
        try:
            with urllib.request.urlopen(request, timeout=120) as answer:
                return json.load(answer)
        except urllib.error.HTTPError as err:
            if attempt == 9 or err.code not in (401, 429, 503):
                raise
            fresh = err.code == 401
            time.sleep(1 if fresh else min(60, 5 * 2 ** attempt))
    raise AssertionError("unreachable")


def stamp(when):
    return when.strftime("%Y-%m-%dT%H:%M:%SZ")


def hourly_entries(project, token, start, end):
    """The containers' log entries in each whole hour of [start, end), by the hour's start."""
    query = urllib.parse.urlencode({
        "filter": 'metric.type="logging.googleapis.com/log_entry_count" AND ' + CONTAINERS,
        "interval.startTime": stamp(start), "interval.endTime": stamp(end),
        "aggregation.alignmentPeriod": "3600s", "aggregation.perSeriesAligner": "ALIGN_SUM",
        "aggregation.crossSeriesReducer": "REDUCE_SUM",
    })
    hours, page = {}, ""
    while True:
        url = f"{MONITORING}/v3/projects/{project}/timeSeries?{query}" + (f"&pageToken={page}" if page else "")
        answer = call(url, token)
        for series in answer.get("timeSeries", []):
            for point in series.get("points", []):
                ended = datetime.datetime.fromisoformat(point["interval"]["endTime"].replace("Z", "+00:00"))
                hour = stamp(ended - datetime.timedelta(hours=1))
                hours[hour] = hours.get(hour, 0) + int(point["value"].get("int64Value", 0))
        page = answer.get("nextPageToken", "")
        if not page:
            return hours


def request_counts(project, token, hour):
    """The hour's request lines, counted by 'METHOD route'."""
    start = datetime.datetime.fromisoformat(hour.replace("Z", "+00:00"))
    end = start + datetime.timedelta(hours=1)
    log_filter = (CONTAINERS + ' AND (textPayload:"msg=\\"dispatch: request\\"" OR jsonPayload.message="dispatch: request")'
                  f' AND timestamp>="{stamp(start)}" AND timestamp<"{stamp(end)}"')
    fields = urllib.parse.urlencode({"fields": "nextPageToken,entries(textPayload,jsonPayload)"})
    counts, page = {}, ""
    while True:
        body = {"resourceNames": [f"projects/{project}"], "filter": log_filter, "pageSize": 1000}
        if page:
            body["pageToken"] = page
        answer = call(f"{LOGGING}/v2/entries:list?{fields}", token, body)
        for entry in answer.get("entries", []):
            payload = entry.get("jsonPayload") or {}
            if payload.get("route"):
                key = f'{payload.get("method", "?")} {payload["route"]}'
            else:
                found = REQUEST_LINE.search(entry.get("textPayload", ""))
                key = " ".join(found.groups()) if found else "? (no route)"
            counts[key] = counts.get(key, 0) + 1
        page = answer.get("nextPageToken", "")
        if not page:
            return counts


def write(path, value):
    partial = path + ".partial"
    with open(partial, "w") as out:
        json.dump(value, out, indent=1, sort_keys=True)
    os.replace(partial, path)


def main(argv) -> int:
    args, days = list(argv), 30
    if len(args) == 3 and args[1] == "--days" and args[2].isdigit() and int(args[2]) > 0:
        days = int(args[2])
        args = args[:1]
    project = os.environ.get("LOGGING_PROJECT", "")
    if len(args) != 1 or not project:
        print("usage: LOGGING_PROJECT=<project of the container logs> python3 c-engine-limits-busiest-hour.py CHECKPOINT_DIR [--days N]",
              file=sys.stderr)
        return 2
    directory = args[0]
    os.makedirs(directory, exist_ok=True)
    token = Token()
    hours_path = os.path.join(directory, "hours.json")
    if os.path.exists(hours_path):
        with open(hours_path) as stored:
            hours = json.load(stored)
    else:
        end = datetime.datetime.now(datetime.timezone.utc).replace(minute=0, second=0, microsecond=0)
        hours = hourly_entries(project, token, end - datetime.timedelta(days=days), end)
        write(hours_path, hours)
    print(f"hourly entry totals: {len(hours)} whole UTC hours, {min(hours)} to {max(hours)} (from {hours_path})")
    best = None
    ranked = sorted(hours.items(), key=lambda item: (-item[1], item[0]))
    for index, (hour, entries) in enumerate(ranked):
        if best is not None and entries < best[1]:
            print(f"proof: the next unread hour, {hour}, holds {entries} log entries, fewer than the {best[1]} request lines of "
                  f"{best[0]}; every other unread hour holds at most {entries} entries, and a request line is one entry")
            break
        path = os.path.join(directory, f"hour-{hour}.json")
        if os.path.exists(path):
            with open(path) as stored:
                counts = json.load(stored)
        else:
            counts = request_counts(project, token, hour)
            write(path, counts)
        total = sum(counts.values())
        print(f"read {hour}: log entries {entries}, request lines {total}")
        if best is None or total > best[1]:
            best = (hour, total, counts)
    else:
        print("every hour was read")
    hour, total, counts = best
    print(f"busiest hour {hour}: {total} request lines")
    for route, count in sorted(counts.items(), key=lambda item: (-item[1], item[0])):
        print(f"{count:>9} {route}")
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
