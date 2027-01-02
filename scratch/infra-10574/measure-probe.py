import json
m={}
exec(compile(open("/legion/scratch/infra-10574-measure/same.py").read().split("\nfor key in sys.argv[1:]:")[0],"same.py","exec"),m)
read=m["read"]
p=read("/api/v2/projects/INFRA/artifacts?limit=3"); print(json.dumps(p)[:900])
i=read("/api/v2/issues/INFRA-6722/asks?limit=2"); print(len(i["items"]),i["total"])
