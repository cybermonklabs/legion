"""watch6h.py UNTIL: every 3 minutes, production's answered sends of the last five minutes and the age of its oldest unsent event.
Ends with a line when the count is 0 or gone, or the age over 60 s, in two reads in a row; or at UNTIL."""
import datetime as D, json, subprocess, sys, time, urllib.parse, urllib.request
U = D.datetime.fromisoformat(sys.argv[1].replace('Z', '+00:00')); B = 'https://monitoring.googleapis.com/v1/projects/theorem-agent-infra/location/global/prometheus/api/v1/query?'
Q = {'sends': 'sum(increase(envoy_dispatch_outbox_publish_round_trip_seconds_count[5m]))', 'unsent': 'max(envoy_dispatch_outbox_oldest_unsent_seconds)'}
bad = fail = 0
while D.datetime.now(D.timezone.utc) < U:
    try:
        tok = subprocess.run(['gcloud', 'auth', 'print-access-token'], capture_output=True, text=True, timeout=60).stdout.strip(); v = {}
        for k, q in Q.items():
            r = json.load(urllib.request.urlopen(urllib.request.Request(B + urllib.parse.urlencode({'query': q}), headers={'Authorization': 'Bearer ' + tok}), timeout=40))['data']['result']
            v[k] = float(r[0]['value'][1]) if r else None
        fail = 0; now = D.datetime.now(D.timezone.utc).strftime('%H:%M:%S'); print(now, v, flush=True)
        bad = bad + 1 if not v['sends'] or (v['unsent'] or 0) > 60 else 0
        if bad >= 2: print('ALARM: two reads in a row are bad'); sys.exit(1)
    except (OSError, ValueError, KeyError, subprocess.SubprocessError) as e:
        fail += 1; print('read failed', type(e).__name__, str(e)[:120], flush=True)
        if fail >= 5: print('THE WATCH CANNOT READ'); sys.exit(2)
    time.sleep(180 if not bad and not fail else 45)
print('SECOND LOOK DUE')
