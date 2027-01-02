import sys
p=sys.argv[1]+'/CONTRIBUTING.md'
s=open(p).read()
a="""  printing each with the record's reason, only at its recorded SHA-256 and against the previous releases its audit read.
"""
b=a+"""  A record can also list the `words` its audit looked for in those releases, such as the tables a migration deletes rows from and each check that passes over such a row.
  It then applies against a later release too, while each line of the daemon's Go and SQL files, outside tests and `testdata`, that holds one of the words is the same as in the newest release its audit read.
  The check prints how many lines it compared, or refuses and prints each line that is only in one of the two.
  The comparison does not see a later release that treats these rows differently without adding, removing or changing a line that holds one of the words, so choose words that every such line has.
  The reviewer of the record judges its words once: would each line that reads or sends such a row hold one of them?
  The check refuses a word that neither the migration nor the audited release holds.
"""
assert s.count(a)==1
open(p,'w').write(s.replace(a,b))
