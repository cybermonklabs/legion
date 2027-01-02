import sys
p=sys.argv[1]; s=open(p).read()
def one(a,b):
    global s
    assert s.count(a)==1,(a,s.count(a)); s=s.replace(a,b)
tests=["TestZBatchOf100","TestZBatchOf300","TestZStoppedBeforeItsMove","TestZServedAndToldNative","TestZOneRunningAgent","TestZJobOf10InShort","TestZJobOf100","TestZJobOf300","TestZStoppedJobOf100","TestZLongStopped","TestZKilledJob"]
names=["cipherd_zz_batch_100_test","cipherd_zz_batch_300_test","cipherd_zz_stopped_test","cipherd_zz_told_native_test","cipherd_zz_one_agent_test","cipherd_zz_job_short_test","cipherd_zz_job_100_test","cipherd_zz_job_300_test","cipherd_zz_job_stopped_100_test","cipherd_zz_long_stopped_test","cipherd_zz_killed_job_test"]
last='    "TestASessionWithoutAPathIsServedByOneSide",\n]\n'
one(last,last[:-2]+''.join('    "%s",\n'%t for t in tests)+']\n')
n='            "cipherd_session_without_a_path_test",\n'
one(n+'        ],\n        _SESSION_MOVE_TESTS,',n+''.join('            "%s",\n'%x for x in names)+'        ],\n        _SESSION_MOVE_TESTS,')
f='        "session_without_a_path_live_test.go",\n'
one(f,f+'        "zz_batch_test.go",\n        "zz_job_cadence_test.go",\n        "zz_job_more_test.go",\n        "zz_job_test.go",\n        "zz_stopped_test.go",\n')
i=s.index('name = "cipherd_test"'); d='        "//packages/envoy/internal/cipher/answer",\n'; j=s.index(d,i)
s=s[:j]+''.join('        "//packages/envoy/internal/%s",\n'%x for x in ["catchup/listentry","catchup/stores","fanout/signkey"] if '"//packages/envoy/internal/%s",\n'%x not in s[i:])+s[j:]
k=s.index('"cipherd_session_move_back_test",\n')
j=s.rindex('        deadline = 60,\n',0,k); s=s[:j]+'        deadline = 3000,\n'+s[j+len('        deadline = 60,\n'):]
k=s.index('"cipherd_session_move_back_test",\n'); q=s.rindex('size = "small"',0,k); s=s[:q]+'size = "enormous"'+s[q+len('size = "small"'):]
open(p,'w').write(s)
