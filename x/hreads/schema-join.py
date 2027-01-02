"""Schema's join: both new test cases of the registry stay."""
import sys
sys.path.insert(0, '/legion/scratch/tmp/i10462/x/hreads')
from union import UNION, P, union
EDIT = {**UNION, P + 'platform/routing/registry_test.go': union(False)}
