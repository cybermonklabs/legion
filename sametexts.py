"""sametexts.py <same-texts.tsv> <schema text>: prints the schema with each listed line in its second form. PostgreSQL prints one trigger's condition in two ways, by which migration made it: with nested ORs, or with one flat OR of the same four comparisons. Only a line that is one of the listed texts to the letter is changed."""
import sys
form = dict(line.rstrip('\n').split('\t') for line in open(sys.argv[1]))
for line in open(sys.argv[2], errors='surrogateescape'):
    line = line.rstrip('\n'); sys.stdout.buffer.write((form.get(line, line) + '\n').encode(errors='surrogateescape'))
