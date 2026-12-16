"""Tests of census.py over fixture repositories, each built in a temporary directory.

Each fixture repository has a base commit and a head commit. The head adds and changes Go, Bun
and Python tests, keeps others alike, and adds production code and a test helper, so that the
census has tests to list and tests to leave out, and BUILD-FAILED causes of each reading.

The Bun census reads TypeScript with the typescript package: CENSUS_TYPESCRIPT names its
directory, or else the runfiles of Bazel's install (CENSUS_BUN_DEPS_MANIFEST, the runfiles path of
@bun_deps//:package.json), or else the node_modules of the checkout this file is in.
"""
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import textwrap
import unittest

CENSUS = Path(os.path.abspath(__file__)).with_name('census.py')

BASE_FILES = {
    'calc/calc.go': '''\
        package calc

        // Add adds.
        func Add(a, b int) int { return a + b }

        // Pair holds two numbers.
        type Pair struct {
        	Right int
        }
        ''',
    'calc/calc_test.go': '''\
        package calc

        import "testing"

        func TestAddKeepsZero(t *testing.T) {
        	if Add(0, 0) != 0 {
        		t.Fatal("zero")
        	}
        }

        func TestAddChanged(t *testing.T) {
        	if Add(1, 1) != 2 {
        		t.Fatal("two")
        	}
        }

        func TestAddCommented(t *testing.T) {
        	if Add(2, 2) != 4 {
        		t.Fatal("four")
        	}
        }
        ''',
    'calc/go.mod': '''\
        module example.com/calc

        go 1.21
        ''',
    'calc/shared_test.go': '''\
        package calc

        func shared() int { return 1 }
        ''',
    'calc/uses_shared_test.go': '''\
        package calc

        import "testing"

        func TestUsesShared(t *testing.T) {
        	if shared() < 1 {
        		t.Fatal("shared")
        	}
        }
        ''',
    'web/words.ts': '''\
        export const words = ["a", "bc"];
        ''',
    'calc/steps_test.go': '''\
        package calc

        import "testing"

        type walk struct{ n int }

        func (w *walk) step(name string, run func()) { run() }

        func (w *walk) first() { w.n++ }

        func TestWalksItsSteps(t *testing.T) {
        	w := &walk{}
        	w.step("first", w.first)
        	if w.n != 1 {
        		t.Fatal("first")
        	}
        }
        ''',
    'calc/rounds_test.go': '''\
        package calc

        import "testing"

        type rounds struct{ n int }

        func (r rounds) step() int { return r.n + 1 }

        func (r rounds) peek() int { return r.n }

        func unusedHelper() int { return 1 }

        func TestRoundsStep(t *testing.T) {
        	r := rounds{n: 1}
        	if r.step() < 2 {
        		t.Fatal("step")
        	}
        }

        func TestRoundsPeek(t *testing.T) {
        	r := rounds{n: 1}
        	if r.peek() != 1 {
        		t.Fatal("peek")
        	}
        }

        func twoSteps(r rounds) int { return r.step() + 1 }

        func TestRoundsTwice(t *testing.T) {
        	if twoSteps(rounds{n: 1}) < 3 {
        		t.Fatal("two steps")
        	}
        }
        ''',
    'web/test/sizes.ts': '''\
        export function size(text: string): number {
          return text.length;
        }
        ''',
    'web/math.ts': '''\
        export function half(n: number): number {
          return n / 2;
        }
        ''',
    'web/sum.test.ts': '''\
        import { describe, expect, test } from "bun:test";
        import { words } from "./words";
        import { size } from "./test/sizes";
        import { half } from "./math";

        describe("sum", () => {
          test("keeps zero", () => {
            expect(0 + 0).toBe(0);
          });
          test("adds two", () => {
            expect(1 + 1).toBe(2);
          });
        });

        test.each(["a", "b"])("names %s", (name) => {
          expect(name.length).toBe(1);
        });

        for (const [label, n] of [
          ["one", 1],
          ["two", 2],
        ]) {
          test(`${label} is positive`, () => {
            expect(n > 0).toBe(true);
          });
        }

        for (const word of words) {
          test(`${word} has letters`, () => {
            expect(word.length > 0).toBe(true);
          });
        }

        function twice(n: number): number {
          return n * 2;
        }

        function unusedTwice(n: number): number {
          return n * 2;
        }

        test("doubles", () => {
          expect(twice(2)).toBe(4);
        });

        test("sizes a word", () => {
          expect(size("ab")).toBe(2);
        });

        test("halves", () => {
          expect(half(4)).toBe(2);
        });
        ''',
    'tools/fmt.py': '''\
        def shout(text):
            return text.upper()
        ''',
    'tools/fmt_test.py': '''\
        import unittest

        from fmt import shout


        class FmtTest(unittest.TestCase):
            def test_keeps(self):
                self.assertEqual(shout("a"), "A")

            def test_changes(self):
                self.assertEqual(shout("b"), "B")
        ''',
}

HEAD_FILES = {
    'calc/calc.go': '''\
        package calc

        // Add adds.
        func Add(a, b int) int { return a + b }

        // Sub subtracts.
        func Sub(a, b int) int { return a - b }

        // Pair holds two numbers.
        type Pair struct {
        	Left  int
        	Right int
        }

        // Sum adds the two.
        func (p Pair) Sum() int { return p.Left + p.Right }
        ''',
    'calc/calc_test.go': '''\
        package calc

        import "testing"

        func TestAddKeepsZero(t *testing.T) {
        	if Add(0, 0) != 0 {
        		t.Fatal("zero")
        	}
        }

        func TestAddChanged(t *testing.T) {
        	if Add(1, 2) != 3 {
        		t.Fatal("three")
        	}
        }

        func TestAddCommented(t *testing.T) {
        	// Two and two.
        	if Add(2, 2) != 4 {

        		t.Fatal("four")
        	}
        }

        func TestSubAdded(t *testing.T) {
        	if Sub(3, 1) != 2 {
        		t.Fatal("two")
        	}
        }

        func TestPairs(t *testing.T) {
        	if pairOf(1).Left != 1 {
        		t.Fatal("left")
        	}
        }
        ''',
    'calc/calctest/calctest.go': '''\
        // Package calctest is a test-support package.
        //
        //ci:reads calc/calctest/seed.json Seed's value at run time
        package calctest

        // Seed is a value of a test-support package.
        func Seed() int { return 1 }
        ''',
    'calc/calctest/seed.json': '''\
        {"seed": 1}
        ''',
    'calc/round/round.go': '''\
        package round

        // Half halves.
        func Half(n int) int { return n / 2 }
        ''',
    'calc/helpers_test.go': '''\
        package calc

        func pairOf(n int) Pair { return Pair{Left: n} }
        ''',
    'calc/go.mod': '''\
        module example.com/calc

        go 1.21
        ''',
    'calc/shared_test.go': '''\
        package calc

        func shared() int { return 2 }
        ''',
    'calc/uses_shared_test.go': '''\
        package calc

        import "testing"

        func TestUsesShared(t *testing.T) {
        	if shared() < 1 {
        		t.Fatal("shared")
        	}
        }
        ''',
    'calc/seeded_test.go': '''\
        package calc

        import (
        	"testing"

        	"example.com/calc/calctest"
        )

        func TestSeeded(t *testing.T) {
        	if Add(calctest.Seed(), 0) != 1 {
        		t.Fatal("seed")
        	}
        }
        ''',
    'calc/live_test.go': '''\
        //go:build e2e

        package calc

        import "testing"

        func TestCalcLive(t *testing.T) {
        	if Sub(2, 1) != 1 {
        		t.Fatal("one")
        	}
        }
        ''',
    'scripts/e2e/calc.sh': '''\
        #!/usr/bin/env bash
        echo "== calc-live"
        go test -tags e2e -count=1 -run '^TestCalcLive$' ./calc && echo "ok calc-live"
        ''',
    'calc/steps_test.go': '''\
        package calc

        import "testing"

        type walk struct{ n int }

        func (w *walk) step(name string, run func()) { run() }

        func (w *walk) first() { w.n += 1 }

        func TestWalksItsSteps(t *testing.T) {
        	w := &walk{}
        	w.step("first", w.first)
        	if w.n != 1 {
        		t.Fatal("first")
        	}
        }
        ''',
    'calc/rounds_test.go': '''\
        package calc

        import "testing"

        type rounds struct{ n int }

        func (r rounds) step() int { return r.n + 2 }

        func (r rounds) peek() int { /* the count as it stands */ return r.n }

        func unusedHelper() int { return 2 }

        func TestRoundsStep(t *testing.T) {
        	r := rounds{n: 1}
        	if r.step() < 2 {
        		t.Fatal("step")
        	}
        }

        func TestRoundsPeek(t *testing.T) {
        	r := rounds{n: 1}
        	if r.peek() != 1 {
        		t.Fatal("peek")
        	}
        }

        func twoSteps(r rounds) int { return r.step() + 1 }

        func TestRoundsTwice(t *testing.T) {
        	if twoSteps(rounds{n: 1}) < 3 {
        		t.Fatal("two steps")
        	}
        }
        ''',
    'web/test/sizes.ts': '''\
        export function size(text: string): number {
          return [...text].length;
        }
        ''',
    'web/math.ts': '''\
        export function half(n: number): number {
          return n * 0.5;
        }

        export function double(n: number): number {
          return n * 2;
        }
        ''',
    'web/sum.test.ts': '''\
        import { describe, expect, test } from "bun:test";
        import { words } from "./words";
        import { size } from "./test/sizes";
        import { half } from "./math";

        describe("sum", () => {
          test("keeps zero", () => {
            expect(0 + 0).toBe(0);
          });
          test("adds two", async () => {
            expect(1 + 2).toBe(3);
          });
        });

        test.each(["a", "b", "c"])("names %s", (name) => {
          expect(name.length).toBe(1);
        });

        for (const [label, n] of [
          ["one", 1],
          ["two", 3],
        ]) {
          test(`${label} is positive`, () => {
            expect(n > 0).toBe(true);
          });
        }

        for (const word of words) {
          test(`${word} has letters`, () => {
            expect(word.length > 0).toBe(true);
          });
        }

        function twice(n: number): number {
          return n + n;
        }

        function unusedTwice(n: number): number {
          return n + n;
        }

        test("doubles", () => {
          expect(twice(2)).toBe(4);
        });

        test("sizes a word", () => {
          expect(size("ab")).toBe(2);
        });

        test("halves", () => {
          expect(half(4)).toBe(2);
        });
        ''',
    'tools/fmt.py': '''\
        def shout(text):
            return text.upper()
        ''',
    'tools/fmt_test.py': '''\
        import unittest

        from fmt import shout


        class FmtTest(unittest.TestCase):
            def test_keeps(self):
                self.assertEqual(shout("a"), "A")

            def test_changes(self):
                self.assertEqual(shout("bc"), "BC")

            def test_added(self):
                self.assertEqual(shout(""), "")
        ''',
    'tools/newfmt.py': '''\
        def whisper(text):
            return text.lower()
        ''',
}

# A row for each test the head adds or changes, through its own body or a helper of its own file,
# each copying the test files its build at the base needs.
FULL_LIST = r'''# The fixture's red list.
go calc ^TestAddChanged$ calc/calc_test.go calc/helpers_test.go
go calc ^TestSubAdded$ calc/calc_test.go calc/helpers_test.go
go calc ^TestPairs$ calc/calc_test.go calc/helpers_test.go
e2e scripts/e2e/calc.sh calc-live scripts/e2e/calc.sh calc/live_test.go
bun web ^sum\sadds\stwo$ web/sum.test.ts
bun web ^names\sc$ web/sum.test.ts
bun web two\sis\spositive$ web/sum.test.ts
python tools fmt_test.FmtTest.test_changes tools/fmt.py tools/fmt_test.py
python tools fmt_test.FmtTest.test_added tools/fmt.py tools/fmt_test.py
go calc ^TestRoundsStep$ calc/rounds_test.go
bun web ^doubles$ web/sum.test.ts
go calc ^TestSeeded$ calc/seeded_test.go calc/calctest/calctest.go calc/calctest/seed.json
go calc ^TestRoundsTwice$ calc/rounds_test.go
go calc ^TestWalksItsSteps$ calc/steps_test.go
'''


def typescript_package():
    explicit = os.environ.get('CENSUS_TYPESCRIPT')
    if explicit:
        return explicit
    manifest = os.environ.get('CENSUS_BUN_DEPS_MANIFEST')
    if manifest and os.environ.get('TEST_SRCDIR'):
        install = Path(os.path.realpath(Path(os.environ['TEST_SRCDIR']) / manifest)).parent
        return str(install / 'node_modules' / 'typescript')
    top = subprocess.run(['git', 'rev-parse', '--show-toplevel'], cwd=CENSUS.parent,
                         capture_output=True, text=True)
    if top.returncode == 0:
        return str(Path(top.stdout.strip()) / 'node_modules' / 'typescript')
    return ''


def git(repo, env, *args):
    return subprocess.run(['git', '-C', str(repo), *args], env=env, check=True, capture_output=True,
                          text=True).stdout.strip()


def write(repo, files):
    for name, text in files.items():
        path = repo / name
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(textwrap.dedent(text))


class Fixture:
    """One fixture repository, its two commits, and runs of census.py in it."""

    def __init__(self, root):
        self.root = root
        self.repo = root / 'repo'
        self.repo.mkdir()
        self.env = dict(os.environ)
        self.env.update({
            'GIT_CONFIG_GLOBAL': os.devnull,
            'GIT_CONFIG_NOSYSTEM': '1',
            'GIT_AUTHOR_NAME': 'census',
            'GIT_AUTHOR_EMAIL': 'census@example.com',
            'GIT_COMMITTER_NAME': 'census',
            'GIT_COMMITTER_EMAIL': 'census@example.com',
            'CENSUS_TYPESCRIPT': typescript_package(),
        })
        if 'HOME' not in self.env:
            self.env['HOME'] = str(root / 'home')
        if 'GOCACHE' not in self.env and 'HOME' not in os.environ:
            self.env['GOCACHE'] = str(root / 'gocache')
        git(self.repo, self.env, 'init', '--quiet', '--initial-branch=main')
        write(self.repo, BASE_FILES)
        git(self.repo, self.env, 'add', '-A')
        git(self.repo, self.env, 'commit', '--quiet', '-m', 'base')
        self.base = git(self.repo, self.env, 'rev-parse', 'HEAD')
        write(self.repo, HEAD_FILES)
        git(self.repo, self.env, 'add', '-A')
        git(self.repo, self.env, 'commit', '--quiet', '-m', 'head')
        self.head = git(self.repo, self.env, 'rev-parse', 'HEAD')
        # A commit after the head that changes a case whose name no literal gives.
        write(self.repo, {'web/sum.test.ts': HEAD_FILES['web/sum.test.ts'].replace(
            'expect(word.length > 0).toBe(true);', 'expect(word.length).toBeGreaterThan(0);')})
        git(self.repo, self.env, 'commit', '--quiet', '-am', 'unnamed')
        self.unnamed = git(self.repo, self.env, 'rev-parse', 'HEAD')
        # A commit after that one that adds a test only a build with the tag farm holds.
        write(self.repo, {'calc/farm_test.go': '''\
            //go:build farm

            package calc

            import "testing"

            func TestFarm(t *testing.T) {
            \tif Add(1, 1) != 2 {
            \t\tt.Fatal("two")
            \t}
            }
            '''})
        git(self.repo, self.env, 'add', '-A')
        git(self.repo, self.env, 'commit', '--quiet', '-m', 'farm')
        self.farm = git(self.repo, self.env, 'rev-parse', 'HEAD')

    def census(self, *args):
        return subprocess.run([sys.executable, str(CENSUS), *args], cwd=self.repo, env=self.env,
                              capture_output=True, text=True)

    def rows(self, listing, base=None, head=None, *extra):
        path = self.root / 'list.red.txt'
        path.write_text(listing)
        return self.census('rows', '--base', base or self.base, '--head', head or self.head,
                           '--list', str(path), *extra)

    def copies(self, listing):
        path = self.root / 'list.red.txt'
        path.write_text(listing)
        return self.census('copies', '--base', self.base, '--head', self.head, '--list', str(path))

    def causes(self, output):
        path = self.root / 'native.out'
        path.write_text(textwrap.dedent(output))
        return self.census('causes', '--base', self.base, '--head', self.head, '--output', str(path))


def without(listing, needle):
    kept = [line for line in listing.splitlines(keepends=True) if needle not in line]
    assert len(kept) == len(listing.splitlines()) - 1, needle
    return ''.join(kept)


class CensusTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        # The guard red-at-base.sh's python-verdict reads to say BUILD-FAILED where the base has no
        # census.py: a FileNotFoundError whose message ends "production implementation missing: <path>".
        if not CENSUS.is_file():
            raise FileNotFoundError(f"census-py production implementation missing: {CENSUS}")
        cls.tmp = tempfile.mkdtemp(prefix='census-test.')
        cls.fixture = Fixture(Path(cls.tmp))
        # The census of the head against an unrelated list: every test the head adds or changes.
        cls.all = cls.fixture.rows('go other ^TestNothing$ other/x_test.go\n')

    @classmethod
    def tearDownClass(cls):
        shutil.rmtree(cls.tmp, ignore_errors=True)

    def missing(self):
        return [line for line in self.all.stdout.splitlines() if line.startswith('NO ROW ')]

    def assertMissing(self, text):
        self.assertTrue(any(text in line for line in self.missing()),
                        f'{text!r} not listed:\n{self.all.stdout}\n{self.all.stderr}')

    def assertNotMissing(self, text):
        # A census that listed nothing would leave out every test; only a run that counted the
        # tests it read says a test was left out.
        self.assertIn('census: 14 tests', self.all.stdout, self.all.stderr)
        self.assertFalse(any(text in line for line in self.missing()),
                         f'{text!r} listed:\n{self.all.stdout}\n{self.all.stderr}')

    def test_an_added_go_test_is_listed(self):
        self.assertEqual(self.all.returncode, 1, self.all.stderr)
        self.assertMissing('go calc TestSubAdded ')

    def test_a_changed_bun_test_is_listed(self):
        self.assertMissing('bun web "sum adds two" ')

    def test_an_unchanged_test_before_a_changed_one_is_not_listed(self):
        self.assertNotMissing('sum keeps zero')
        self.assertNotMissing('TestAddKeepsZero')
        self.assertMissing('go calc TestAddChanged ')

    def test_a_change_of_comments_and_blank_lines_alone_is_not_listed(self):
        self.assertNotMissing('TestAddCommented')

    def test_each_case_of_a_table_and_of_a_loop_is_listed_by_its_own_name(self):
        self.assertMissing('bun web "names c" ')
        self.assertNotMissing('"names a"')
        self.assertNotMissing('"names b"')
        self.assertMissing('bun web "two is positive" ')
        self.assertNotMissing('"one is positive"')

    def test_python_methods_are_listed_by_module_class_and_method(self):
        self.assertMissing('python tools fmt_test.FmtTest.test_changes ')
        self.assertMissing('python tools fmt_test.FmtTest.test_added ')
        self.assertNotMissing('test_keeps')

    def test_an_e2e_test_is_listed(self):
        self.assertMissing('go calc TestCalcLive ')

    def test_a_test_whose_own_files_helper_changed_is_listed(self):
        # Control A: each of these tests has the body it had at the base, and a helper of its own
        # file that it calls changed: a method (rounds.step) or a function (twice).
        self.assertMissing('go calc TestRoundsStep (calc/rounds_test.go:13, changed through rounds.step)')
        self.assertMissing('bun web "doubles" (web/sum.test.ts:42, changed through twice)')

    def test_without_its_line_a_test_changed_through_its_own_files_helper_fails(self):
        run = self.fixture.rows(without(FULL_LIST, '^TestRoundsStep$'))
        self.assertEqual(run.returncode, 1, run.stdout + run.stderr)
        self.assertIn('NO ROW go calc TestRoundsStep (calc/rounds_test.go:13, changed through rounds.step)',
                      run.stdout)

    def test_a_helper_no_test_calls_and_production_code_add_no_test(self):
        # Control B: a helper no test calls changed (unusedHelper, unusedTwice), a helper a test
        # calls did not (rounds.peek), and the production module a test imports changed
        # (web/math.ts's half). None of them lists a test.
        self.assertIn('census: 14 tests', self.all.stdout, self.all.stderr)
        self.assertNotMissing('TestRoundsPeek')
        self.assertNotMissing('"halves"')
        self.assertNotIn('unused', self.all.stdout)

    def test_a_test_whose_helper_calls_a_changed_helper_of_its_file_is_listed(self):
        # twoSteps is the base's own text; the rounds.step it calls changed.
        self.assertMissing('go calc TestRoundsTwice (calc/rounds_test.go:29, changed through rounds.step)')

    def test_a_comment_alone_in_a_helper_adds_no_test(self):
        # rounds.peek gains only a comment, and TestRoundsPeek calls it.
        self.assertNotMissing('TestRoundsPeek')
        self.assertNotIn('peek', self.all.stdout)

    def test_a_test_that_passes_a_changed_method_of_its_file_as_a_value_is_listed(self):
        # TestWalksItsSteps hands walk.first to walk.step uncalled; walk.first changed.
        self.assertMissing('go calc TestWalksItsSteps (calc/steps_test.go:11, changed through walk.first)')

    def test_a_helper_of_another_file_is_information_and_needs_no_line(self):
        self.assertNotMissing('"sizes a word"')
        self.assertNotMissing('TestUsesShared')
        self.assertIn('ANOTHER FILE bun web "sizes a word" (web/sum.test.ts:46, changed through '
                      'web/test/sizes.ts size)', self.all.stdout)
        self.assertIn('information: 1 changed only through another file\'s helper (Go read with --typed only)',
                      self.all.stdout)

    def test_the_typed_reading_finds_a_go_test_changed_through_another_files_helper(self):
        run = self.fixture.rows(FULL_LIST, None, None, '--typed')
        self.assertEqual(run.returncode, 0, run.stdout + run.stderr)
        self.assertIn('ANOTHER FILE go calc TestUsesShared (calc/uses_shared_test.go:5, changed through '
                      'calc/shared_test.go shared)', run.stdout)
        self.assertNotIn('TestRoundsPeek', run.stdout)
        self.assertNotIn('TestAddKeepsZero', run.stdout)
        self.assertIn('information: 2 changed only through another file\'s helper\n', run.stdout + '\n')

    def test_a_case_one_record_stands_for_a_test_changed_only_through_a_helper(self):
        listing = without(FULL_LIST, '^TestRoundsStep$') + '# case 1: go calc TestRoundsStep\n'
        run = self.fixture.rows(listing)
        self.assertEqual(run.returncode, 0, run.stdout + run.stderr)
        self.assertIn('; 1 by case 1; 0 case-1 records refused', run.stdout)
        self.assertIn('CASE 1 line 15: go calc TestRoundsStep (calc/rounds_test.go:13, changed through rounds.step)',
                      run.stdout)

    def test_a_case_one_record_of_a_test_whose_own_text_changes_is_refused(self):
        listing = without(FULL_LIST, '^TestAddChanged$') + '# case 1: go calc TestAddChanged\n'
        run = self.fixture.rows(listing)
        self.assertEqual(run.returncode, 1, run.stdout + run.stderr)
        self.assertIn('CASE 1 REFUSED line 15: go calc TestAddChanged (calc/calc_test.go:', run.stdout)
        self.assertIn('its own text changes', run.stdout)

    def test_a_case_one_record_beside_a_line_or_of_no_test_is_refused(self):
        listing = FULL_LIST + '# case 1: go calc TestRoundsStep\n# case 1: go calc TestNothing\n'
        run = self.fixture.rows(listing)
        self.assertEqual(run.returncode, 1, run.stdout + run.stderr)
        self.assertIn('CASE 1 REFUSED line 16: go calc TestRoundsStep', run.stdout)
        self.assertIn('line 11 runs it as well', run.stdout)
        self.assertIn('CASE 1 STALE line 17: go calc TestNothing', run.stdout)

    def test_each_line_copies_the_test_files_its_build_at_the_base_needs(self):
        run = self.fixture.copies(FULL_LIST)
        self.assertEqual(run.returncode, 0, run.stdout + run.stderr)
        self.assertIn('census: 7 go lines read against', run.stdout)
        self.assertIn('; 0 do not copy each test file they need', run.stdout)

    def test_a_line_that_leaves_out_a_test_helper_it_needs_fails_naming_it(self):
        listing = (FULL_LIST.replace('go calc ^TestAddChanged$ calc/calc_test.go calc/helpers_test.go',
                                     'go calc ^TestAddChanged$ calc/calc_test.go')
                   .replace(' calc/calctest/calctest.go', ''))
        run = self.fixture.copies(listing)
        self.assertEqual(run.returncode, 1, run.stdout + run.stderr)
        self.assertIn('COPY line 2: go calc ^TestAddChanged$ -- needs calc/helpers_test.go (pairOf: the base lacks it)',
                      run.stdout)
        self.assertIn('COPY line 13: go calc ^TestSeeded$ -- needs calc/calctest/calctest.go (Seed: the base lacks it)',
                      run.stdout)
        self.assertNotIn('calc/calc.go', run.stdout)
        self.assertIn('; 2 do not copy each test file they need', run.stdout)

    def test_a_line_that_leaves_out_a_file_a_copied_file_reads_fails_naming_it(self):
        run = self.fixture.copies(FULL_LIST.replace(' calc/calctest/seed.json', ''))
        self.assertEqual(run.returncode, 1, run.stdout + run.stderr)
        self.assertIn('COPY line 13: go calc ^TestSeeded$ -- needs calc/calctest/seed.json '
                      '(ci:reads: the base lacks it)', run.stdout)

    def test_a_line_that_leaves_out_a_changed_helper_fails_naming_it(self):
        listing = FULL_LIST + 'go calc ^TestUsesShared$ calc/uses_shared_test.go\n'
        run = self.fixture.copies(listing)
        self.assertEqual(run.returncode, 1, run.stdout + run.stderr)
        self.assertIn('COPY line 16: go calc ^TestUsesShared$ -- needs calc/shared_test.go '
                      '(shared: the base holds it otherwise)', run.stdout)

    def test_the_census_counts_each_test_it_lists(self):
        self.assertEqual(len(self.missing()), 14, self.all.stdout)
        self.assertIn('census: 14 tests', self.all.stdout)

    def test_a_row_for_each_test_passes(self):
        run = self.fixture.rows(FULL_LIST)
        self.assertEqual(run.returncode, 0, run.stdout + run.stderr)
        self.assertIn('census: 14 tests', run.stdout)
        self.assertIn('0 without a row', run.stdout)

    def test_a_row_naming_a_file_the_head_lacks_fails_naming_it(self):
        # The control: a row that covers its test but also names a file no commit holds, as a row
        # can name a support file that was never written. The same row with the real file passes.
        real = 'go calc ^TestPairs$ calc/calc_test.go calc/helpers_test.go'
        assert real in FULL_LIST
        absent = FULL_LIST.replace(real, real + ' calc/confirm_rig_test.go')
        run = self.fixture.rows(absent)
        self.assertEqual(run.returncode, 1, run.stdout + run.stderr)
        self.assertIn('NO FILE line 4: go calc ^TestPairs$ -- calc/confirm_rig_test.go', run.stdout)
        self.assertIn('0 without a row', run.stdout)
        self.assertIn('; 1 naming a file the head lacks', run.stdout)
        run = self.fixture.rows(FULL_LIST)
        self.assertEqual(run.returncode, 0, run.stdout + run.stderr)
        self.assertIn('; 0 naming a file the head lacks', run.stdout)

    def test_a_python_rows_production_file_and_an_e2e_rows_script_are_files_of_the_head(self):
        listing = (FULL_LIST.replace('python tools fmt_test.FmtTest.test_added tools/fmt.py',
                                     'python tools fmt_test.FmtTest.test_added tools/nofmt.py')
                   .replace('e2e scripts/e2e/calc.sh calc-live', 'e2e scripts/e2e/nocalc.sh calc-live'))
        run = self.fixture.rows(listing)
        self.assertEqual(run.returncode, 1, run.stdout + run.stderr)
        self.assertIn('NO FILE line 10: python tools fmt_test.FmtTest.test_added -- tools/nofmt.py', run.stdout)
        self.assertIn('NO FILE line 5: e2e scripts/e2e/nocalc.sh calc-live -- scripts/e2e/nocalc.sh', run.stdout)

    def test_a_removed_row_fails_naming_its_test(self):
        run = self.fixture.rows(without(FULL_LIST, '^TestSubAdded$'))
        self.assertEqual(run.returncode, 1, run.stdout + run.stderr)
        missing = [line for line in run.stdout.splitlines() if line.startswith('NO ROW ')]
        self.assertEqual(len(missing), 1, run.stdout)
        self.assertIn('go calc TestSubAdded (calc/calc_test.go:', missing[0])

    def test_a_row_that_does_not_copy_the_tests_file_does_not_cover_it(self):
        listing = FULL_LIST.replace('go calc ^TestAddChanged$ calc/calc_test.go calc/helpers_test.go',
                                    'go calc ^TestAddChanged$ calc/helpers_test.go')
        run = self.fixture.rows(listing)
        self.assertEqual(run.returncode, 1, run.stdout + run.stderr)
        self.assertIn('NO ROW go calc TestAddChanged ', run.stdout)
        self.assertIn('does not copy calc/calc_test.go', run.stdout)

    def test_a_removed_bun_row_fails_naming_its_case(self):
        run = self.fixture.rows(without(FULL_LIST, r'^names\sc$'))
        self.assertEqual(run.returncode, 1, run.stdout + run.stderr)
        self.assertIn('NO ROW bun web "names c" (web/sum.test.ts:', run.stdout)

    def test_an_e2e_test_needs_a_row_whose_script_runs_it(self):
        listing = without(FULL_LIST, 'scripts/e2e/calc.sh') + \
            'go calc ^TestCalcLive$ calc/live_test.go\n'
        run = self.fixture.rows(listing)
        self.assertEqual(run.returncode, 1, run.stdout + run.stderr)
        self.assertIn('NO ROW go calc TestCalcLive (calc/live_test.go:', run.stdout)

    def test_a_diff_with_no_test_is_unknown_and_fails(self):
        run = self.fixture.rows(FULL_LIST, base=self.fixture.head)
        self.assertEqual(run.returncode, 1, run.stdout + run.stderr)
        self.assertIn('UNKNOWN', run.stdout)

    def test_a_case_whose_name_no_literal_gives_is_compared_by_its_text(self):
        self.assertIn('; 0 unnamed', self.all.stdout, self.all.stderr)
        run = self.fixture.rows(FULL_LIST, base=self.fixture.head, head=self.fixture.unnamed)
        self.assertEqual(run.returncode, 1, run.stdout + run.stderr)
        self.assertIn('UNNAMED bun web/sum.test.ts:29: ', run.stdout)
        self.assertIn('${word} has letters', run.stdout)

    def test_a_production_identifier_reads_production(self):
        run = self.fixture.causes('''\
            BUILD-FAILED line 2: go calc ^TestSubAdded$ -- ./calc_test.go:24:5: undefined: Sub
            RED line 5: bun web ^sum\\sadds\\stwo$ -- (fail) sum adds two
            ''')
        self.assertEqual(run.returncode, 0, run.stdout + run.stderr)
        self.assertIn('PRODUCTION line 2: go calc ^TestSubAdded$ -- Sub: ', run.stdout)
        self.assertIn('calc/calc.go', run.stdout)

    def test_a_test_helper_reads_test_helper_and_fails(self):
        run = self.fixture.causes('''\
            BUILD-FAILED line 2: go calc ^TestSubAdded$ -- ./calc_test.go:24:5: undefined: Sub
            BUILD-FAILED line 3: go calc ^TestPairs$ -- ./calc_test.go:30:5: undefined: pairOf
            ''')
        self.assertEqual(run.returncode, 1, run.stdout + run.stderr)
        self.assertIn('PRODUCTION line 2: ', run.stdout)
        self.assertIn('TEST-HELPER line 3: go calc ^TestPairs$ -- pairOf: ', run.stdout)
        self.assertIn('calc/helpers_test.go', run.stdout)

    def test_a_test_helper_after_a_production_name_on_one_line_reads_test_helper(self):
        run = self.fixture.causes('''\
            BUILD-FAILED line 3: go calc ^TestPairs$ -- ./calc_test.go:30:5: undefined: Sub; ./calc_test.go:31:5: undefined: pairOf
            ''')
        self.assertEqual(run.returncode, 1, run.stdout + run.stderr)
        self.assertIn('TEST-HELPER line 3: go calc ^TestPairs$ -- Sub: PRODUCTION (', run.stdout)
        self.assertIn('; pairOf: TEST-HELPER (', run.stdout)

    def test_a_name_of_a_test_support_package_reads_test_helper(self):
        run = self.fixture.causes('''\
            BUILD-FAILED line 3: go calc ^TestPairs$ -- ./calc_test.go:30:5: undefined: calctest.Seed
            ''')
        self.assertEqual(run.returncode, 1, run.stdout + run.stderr)
        self.assertIn('TEST-HELPER line 3: go calc ^TestPairs$ -- calctest.Seed: TEST-HELPER '
                      '(declared at HEAD only in test files: calc/calctest/calctest.go)', run.stdout)

    def test_each_compile_error_is_looked_up_in_the_package_of_its_own_file(self):
        run = self.fixture.causes('''\
            BUILD-FAILED line 3: go calc ^TestPairs$ -- ./calc_test.go:30:5: undefined: Sub; ./round/use.go:4:9: undefined: Half
            ''')
        self.assertEqual(run.returncode, 0, run.stdout + run.stderr)
        self.assertIn('Half: PRODUCTION (declared at HEAD in calc/round/round.go', run.stdout)

    def test_a_field_error_before_another_error_on_one_line_reads_its_type(self):
        # red-at-base.sh joins a line's compile errors with "; ", so a type can end at that ";".
        run = self.fixture.causes('''\
            BUILD-FAILED line 3: go calc ^TestPairs$ -- ./calc_test.go:30:5: unknown field Left in struct literal of type Pair; ./calc_test.go:31:7: undefined: Sub
            ''')
        self.assertEqual(run.returncode, 0, run.stdout + run.stderr)
        self.assertIn('PRODUCTION line 3: go calc ^TestPairs$ -- Pair.Left: PRODUCTION (', run.stdout)
        self.assertIn('; Sub: PRODUCTION (', run.stdout)

    def test_a_field_or_method_production_adds_reads_production(self):
        run = self.fixture.causes('''\
            BUILD-FAILED line 3: go calc ^TestPairs$ -- ./calc_test.go:30:5: unknown field Left in struct literal of type calc.Pair
            BUILD-FAILED line 4: go calc ^TestPairs$ -- ./calc_test.go:31:7: p.Sum undefined (type Pair has no field or method Sum)
            ''')
        self.assertEqual(run.returncode, 0, run.stdout + run.stderr)
        self.assertIn('PRODUCTION line 3: go calc ^TestPairs$ -- Pair.Left: ', run.stdout)
        self.assertIn('PRODUCTION line 4: go calc ^TestPairs$ -- Pair.Sum: ', run.stdout)

    def test_a_name_the_base_declares_too_is_unjudged(self):
        run = self.fixture.causes('''\
            BUILD-FAILED line 1: go calc ^TestAddChanged$ -- ./calc_test.go:12:5: undefined: Add
            ''')
        self.assertEqual(run.returncode, 1, run.stdout + run.stderr)
        self.assertIn('UNJUDGED line 1: go calc ^TestAddChanged$ -- Add: ', run.stdout)

    def test_an_error_the_census_cannot_read_is_unjudged(self):
        run = self.fixture.causes('''\
            BUILD-FAILED line 1: go calc ^TestAddChanged$ -- ./calc_test.go:12:5: too many arguments in call to Add
            ''')
        self.assertEqual(run.returncode, 1, run.stdout + run.stderr)
        self.assertIn('UNJUDGED line 1: ', run.stdout)

    def test_an_e2e_drivers_compile_errors_are_read(self):
        run = self.fixture.causes('''\
            BUILD-FAILED line 4: e2e scripts/e2e/calc.sh calc-live -- the e2e driver in calc (go test -c -tags e2e) does not build with the line's files; what the base lacks: Sub, calc.Pair.Left: ./live_test.go:9:5: undefined: Sub; ./live_test.go:10:7: unknown field Left in struct literal of type calc.Pair
            ''')
        self.assertEqual(run.returncode, 0, run.stdout + run.stderr)
        self.assertIn('PRODUCTION line 4: e2e scripts/e2e/calc.sh calc-live -- Sub: PRODUCTION (', run.stdout)
        self.assertIn('; Pair.Left: PRODUCTION (', run.stdout)

    def test_an_e2e_drivers_list_is_read_where_no_compile_error_names_a_file(self):
        run = self.fixture.causes('''\
            BUILD-FAILED line 4: e2e scripts/e2e/calc.sh calc-live -- the e2e driver in calc (go test -c -tags e2e) does not build with the line's files; what the base lacks: Sub, calc.Pair.Left: the build failed
            ''')
        self.assertEqual(run.returncode, 0, run.stdout + run.stderr)
        self.assertIn('PRODUCTION line 4: e2e scripts/e2e/calc.sh calc-live -- Sub: PRODUCTION (', run.stdout)
        self.assertIn('; calc.Pair.Left: PRODUCTION (', run.stdout)

    def test_a_test_no_build_of_the_platform_holds_is_unchecked_and_fails(self):
        run = self.fixture.rows(FULL_LIST, base=self.fixture.unnamed, head=self.fixture.farm)
        self.assertEqual(run.returncode, 1, run.stdout + run.stderr)
        self.assertIn('UNCHECKED go calc TestFarm (calc/farm_test.go:7, added)', run.stdout)
        self.assertIn('; 1 unchecked', run.stdout)

    def test_a_missing_production_file_or_export_reads_production(self):
        run = self.fixture.causes('''\
            BUILD-FAILED line 9: python tools fmt_test.FmtTest.test_added -- FileNotFoundError: check-db-skips production implementation missing: /tmp/red-at-base.AbC123/base/tools/newfmt.py
            BUILD-FAILED line 6: bun web ^names\\sc$ -- the file does not load at the base: SyntaxError: Export named 'double' not found in module '/tmp/red-at-base.AbC123/base/web/math.ts'.
            ''')
        self.assertEqual(run.returncode, 0, run.stdout + run.stderr)
        self.assertIn('PRODUCTION line 9: python tools fmt_test.FmtTest.test_added -- tools/newfmt.py: ', run.stdout)
        self.assertIn('PRODUCTION line 6: bun web ^names\\sc$ -- web/math.ts double: ', run.stdout)

    def test_an_output_with_no_verdict_is_unknown_and_fails(self):
        run = self.fixture.causes('red-at-base.sh: the list holds no line\n')
        self.assertEqual(run.returncode, 1, run.stdout + run.stderr)
        self.assertIn('UNKNOWN', run.stdout)


if __name__ == '__main__':
    unittest.main()
