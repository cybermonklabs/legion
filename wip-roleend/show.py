import json,sys
for l in open(sys.argv[1]):
    d=json.loads(l)
    if len(sys.argv)>2 and not any(a in f"{d['path']} {d['who']} {d['end']} {d['offset']}" for a in sys.argv[2:]): continue
    print(f"{d['path'][:1]} {d['who']:13} {d['end']:23} {d['offset']:11} end={d['afterEnd']:20} live={d['liveAfterEnd']:20} ch={len(d['endChanges'])} | left={d['left']:20} live={d['live']:20} late={d['late'][-4:]} ask={d['ask']}" + (f" listed={d['listed']}" if d.get('listed') is not None else '') + (f" {d['told'][0]}" if d['told'][0] else ''))
