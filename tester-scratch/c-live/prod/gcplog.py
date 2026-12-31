"""gcplog.read(filter, project, limit, order): Cloud Logging's entries over its API, without the slow gcloud program. The access token is kept for 40 minutes."""
import json, os, stat, subprocess, time, urllib.error, urllib.request
HELD = os.path.join(os.path.dirname(os.path.abspath(__file__)), '.token')

def token(fresh=False):
    if not fresh and os.path.exists(HELD) and time.time() - os.path.getmtime(HELD) < 2400:
        return open(HELD).read()
    got = subprocess.run(['gcloud', 'auth', 'print-access-token'], capture_output=True, text=True, timeout=170).stdout.strip()
    if not got: raise SystemExit('no access token')
    with open(os.open(HELD, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, stat.S_IRUSR | stat.S_IWUSR), 'w') as f: f.write(got)
    return got

def read(query, project, limit=5000, order='asc'):
    rows, page, tries = [], None, 0
    while len(rows) < limit:
        body = {'resourceNames': ['projects/' + project], 'filter': query, 'orderBy': 'timestamp ' + order, 'pageSize': min(1000, limit - len(rows))}
        if page: body['pageToken'] = page
        try:
            answer = json.load(urllib.request.urlopen(urllib.request.Request('https://logging.googleapis.com/v2/entries:list', json.dumps(body).encode(), {'Authorization': 'Bearer ' + token(tries == 1), 'Content-Type': 'application/json'}), timeout=60))
        except (urllib.error.URLError, TimeoutError) as e:
            tries += 1
            if tries > 5: raise SystemExit(f'the log cannot be read: {e}')
            time.sleep(3 * tries); continue
        rows += answer.get('entries', []); page = answer.get('nextPageToken')
        if not page: break
    return rows
