import subprocess
F='packages/envoy/internal/dispatch/api/tests/routes/as_of_routes_test.go'
EDIT={F: lambda _: subprocess.run(['git','-C','/legion/scratch/tmp/i10462/clone1','cat-file','-p','ed43e65a59555ad74372f193a2cce0db5e35139d:'+F],stdout=subprocess.PIPE,text=True,check=True).stdout}
