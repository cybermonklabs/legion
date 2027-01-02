import sys,os,http.client,socket,json
sock=os.environ.get("DISPATCH_PROXY_SOCKET") or (sys.argv[1] if len(sys.argv)>1 else None)
class C(http.client.HTTPConnection):
    def __init__(s): super().__init__("localhost",timeout=60)
    def connect(s):
        s.sock=socket.socket(socket.AF_UNIX); s.sock.connect(sock)
def get(p):
    c=C(); c.request("GET",p); r=c.getresponse(); b=r.read().decode(); return r.status,b[:420]
I="/api/v2/issues/INFRA-10574"
for p in ["/api/v2/comments/not-an-id","/api/v2/comments/7430fab","/api/v2/comments/00000000-0000-4000-8000-000000000000",
 I+"/comment-threads?limit=1&person=none",I+"/comment-threads?limit=201",I+"/comment-threads?limit=101",I+"/comment-threads?person=out",I+"/comment-threads?before=x",I+"/comment-threads?order=activity"]:
    print(p,*get(p))
