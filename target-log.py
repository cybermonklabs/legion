import sys,re
text=open(sys.argv[1],errors="replace",newline="").read().replace("\r","\n").replace("\x16","")
for m in re.finditer(r"=+ Test output for (//\S+?):\n(.*?)\n={60,}\n",text,re.S):
    if m.group(1).endswith(sys.argv[2]): sys.stdout.write(m.group(2)+"\n")
