b='/legion/scratch/tmp/reviewer/'
def sizes():
    import json
    rec=lambda topics,asked:len(json.dumps({"format":1,"required":True,"sessionId":"s"*36,"journalId":"j"*36,"id":"i"*36,"recordedAt":1767225677000,"kind":"follow-change","payload":{"operation":"change","added":{"topics":topics,"asked":asked},"removed":{}}},separators=(',',':')))+1
    A=["notifications.team.one"]; B=["notifications.team.two"]
    print("main's one line",rec(A+B,A+B),"head's first line",rec(A,A),"head's both",rec(A,A)+rec(B,B))
sizes()
