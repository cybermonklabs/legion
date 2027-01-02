"""warm.py <rows> <name=port>...: opens connections in each program's pool in the same way before a lane: eight searches at a time, sixteen in all, the same at each"""
import concurrent.futures as cf, json, os, sys
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__))); import rt
rows = [x for x in json.load(open(sys.argv[1])) if rt.real(x)][:16]
for one in sys.argv[2:]:
    name, port = one.split('=')
    with cf.ThreadPoolExecutor(8) as pool: got = list(pool.map(lambda x: rt.search(int(port), x, wait=60)['status'], rows))
    print(f'WARM {name}: {len(got)} searches, eight at a time, {got.count(200)} answered', flush=True)
