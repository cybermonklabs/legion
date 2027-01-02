import sys
W="/legion/scratch/tmp/impl/w-log/"
def sub(p,*pairs):
    s=open(W+p).read()
    for o,n in pairs:
        assert s.count(o)==1,(p,s.count(o),o[:90]); s=s.replace(o,n)
    open(W+p,"w").write(s)
C="packages/envoy/internal/cipher/signinlog/compare"
if sys.argv[1]=="test":
    both='[]signinlog.Row{undecided(listener)}, undecided: []signinlog.Undecided{{Program: "cipher", Label: "let in, unread: %s", Count: 1}, {Program: "envoy-login", Label: "let in, unread: %s", Count: 1}}},\n'
    ends='		"neither could read the ends":        {cipher: lines{cipher(service, unread)}, judge: lines{judge(service, unread)}, want: []signinlog.Row{same(listener, 1)}},\n'
    sub(C+"_test.go",
      ('	unread := func(l *signinlog.Line) { l.Unread = "ends" }\n','	unread := func(words string) change { return func(l *signinlog.Line) { l.Unread = words } }\n'),
      ('judge(service, unread, func(l *signinlog.Line) { l.Lasts = 60 })','judge(service, unread("ends"), func(l *signinlog.Line) { l.Lasts = 60 })'),
      (ends, ends.replace("unread)",'unread("ends"))')
        +'		"neither could read the hold":        {cipher: lines{cipher(service, unread("hold"))}, judge: lines{judge(service, unread("hold"))}, want: '+both%("hold","hold")
        +'		"neither could read ends and hold":   {cipher: lines{cipher(service, unread("ends hold"))}, judge: lines{judge(service, unread("ends hold"))}, want: '+both%("ends hold","ends hold")))
else:
    sub(C+".go",('func bothDecided(a, b Line) bool { return !a.Undecided && !b.Undecided && a.Unread == b.Unread }\n',
      'func bothDecided(a, b Line) bool {\n	return !a.Undecided && !b.Undecided && a.Unread == b.Unread && !slices.Contains(strings.Fields(a.Unread), "hold")\n}\n'))
    sub("docs/site/src/content/docs/broker/operate.md",
      ("Two different releases are compared like any others, so a right that only one of them gives is a difference.\n",
       "Two different releases are compared like any others, so a right that only one of them gives is a difference.\n"
       "A sign-in was not compared where one program has no line of it, where one could not decide it, where one let it in without something that the other had read, and where one could not read the hold.\n"),
      ("a name that had to sign in was not, or more than that 1% had no line of one program, or one that says it could not decide. The output names them.",
       "a name that had to sign in was not, or more than that 1% of the sign-ins were not. The output names them."))
