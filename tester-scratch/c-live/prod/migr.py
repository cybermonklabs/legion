"""migr.py JOB SINCE: the lines of a migrate Job that say something about locks, retries, failures and its end."""
import sys,re,json,os
sys.path.insert(0,os.path.dirname(os.path.abspath(__file__))); import gcplog
B=f'resource.type="k8s_container" AND resource.labels.cluster_name="dispatch" AND resource.labels.namespace_name="dispatch" AND timestamp>="{sys.argv[2]}" AND resource.labels.pod_name:"{sys.argv[1]}"'
rows=gcplog.read(B,'theorem-agent-infra',3000); n=0
for r in rows:
    d=r.get('jsonPayload') or {}; s=r.get('textPayload') or json.dumps(d)
    if 'Accepted connection' in s or 'client closed' in s or 'does not know' in s: continue
    n+=1
    if re.search(r'gave up|lock|tries it again|ERROR|WARN|complet|fail|session_projects|took=|"took"',s): print(r['timestamp'][11:23],s[:420])
print('lines of the Job',len(rows),'of them not the proxy\'s',n, 'last',(rows[-1]['timestamp'][11:19] if rows else None))
