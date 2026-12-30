"""smalltargets.py <dsn> <out.json>: for the small database, whose projects and times are not those of list-targets.json: 6 lists at 12 past times, as countstep.py takes them."""
import datetime, json, subprocess, sys, urllib.parse as u
one = lambda t: subprocess.run(['psql', sys.argv[1], '-XAtq', '-F', '|', '-v', 'ON_ERROR_STOP=1', '-c', t], capture_output=True, text=True, check=True).stdout.strip()
new, old = (datetime.datetime.fromtimestamp(float(x), datetime.timezone.utc) for x in one('select extract(epoch from max(created_at)), extract(epoch from min(created_at)) from public.events').split('|')); p = one('select project_key from public.issues group by 1 order by count(*) desc, 1 limit 1')
cuts = [(new - (new - old) * f).strftime('%Y-%m-%dT%H:%M:%S.%fZ') for f in (.0001, .001, .01, .03, .08, .15, .25, .4, .5, .6, .7, .8)]
json.dump([dict(target=f'/api/v1/issues?{k}&as_of={u.quote(c)}') for c in cuts for k in ('limit=50', 'limit=250', f'project={p}&limit=250', f'project={p}&open=true&limit=250', 'priority=none&limit=250', f'project={p}&status=in_progress')], open(sys.argv[2], 'w'))
