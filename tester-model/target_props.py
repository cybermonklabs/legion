import re
import sys

rule = open(sys.argv[1]).read()
size = re.search(r'^\s*size = "([^"]*)"', rule, re.M)
tags = re.search(r'^\s*tags = \[([^\]]*)\]', rule, re.M)
tags = re.findall(r'"([^"]*)"', tags.group(1)) if tags else []
size = size.group(1) if size else '(unset: medium by default)'
checks = [('size small', size == 'small'), ('no manual tag', 'manual' not in tags),
          ('external tag prevents Bazel test cache answers', 'external' in tags),
          ('matrix-leg.sh run dispatch-fence', all(word in rule for word in ('matrix-leg.sh', 'run', 'dispatch-fence')))]
print('size', size, 'tags', tags)
for what, ok in checks:
    print('PASS' if ok else 'FAIL', what)
sys.exit(not all(ok for _, ok in checks))
