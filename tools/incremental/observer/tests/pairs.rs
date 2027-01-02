//! That a unit is not kept over what another one did to its places while the two were at work at the same time.
//!
//! One rule judges every case, those that are written down and those that chance makes: if nothing in the record of a unit says
//! that it has to run again, then the unit alone, with nobody beside it, sees what it saw. It is tried on the files as they were
//! before the two ran, and as the two left them.
//!
//! `PAIRS=<how many>` makes that many cases by chance, and `PAIRS_FROM=<number>` says from which one.

mod common;

use common::{Lists, Scratch, Worker, settings};
use observer::{Ask, Fact, Got, answer};
use std::collections::{BTreeMap, BTreeSet};
use std::io::{BufRead, BufReader, Write};
use std::os::unix::fs::{MetadataExt, PermissionsExt, symlink};
use std::path::{Path, PathBuf};
use std::process::{Child, ChildStdout, Command, Stdio};

/// What is at each path below a directory, with its mode. A file has its content, and its number says which are one file.
#[derive(Clone, Debug, PartialEq)]
enum What {
    Dir(u32),
    File(Vec<u8>, u32, u64),
    Link(PathBuf),
}

fn files(at: &Path) -> BTreeMap<PathBuf, What> {
    let mut all = BTreeMap::new();
    let mut dirs = vec![at.to_owned()];
    while let Some(dir) = dirs.pop() {
        for entry in std::fs::read_dir(&dir).expect("a directory") {
            let path = entry.expect("an entry").path();
            let there = path.symlink_metadata().expect("what is there");
            let what = if there.is_dir() {
                dirs.push(path.clone());
                What::Dir(there.mode() & 0o777)
            } else if there.is_symlink() {
                What::Link(path.read_link().expect("a link"))
            } else {
                What::File(std::fs::read(&path).expect("a file"), there.mode() & 0o777, there.ino())
            };
            all.insert(path.strip_prefix(at).expect("below it").to_owned(), what);
        }
    }
    all
}

fn set_mode(path: &Path, mode: u32) {
    std::fs::set_permissions(path, PermissionsExt::from_mode(mode)).expect("its mode");
}

/// Takes a directory away, also where nobody may write to it.
fn take_away(at: &Path) {
    let mut dirs = vec![at.to_owned()];
    while let Some(dir) = dirs.pop() {
        if !dir.is_symlink() && dir.is_dir() {
            set_mode(&dir, 0o755);
            dirs.extend(std::fs::read_dir(&dir).expect("a directory").map(|entry| entry.expect("an entry").path()));
        }
    }
    let _ = std::fs::remove_dir_all(at);
}

fn put_back(at: &Path, all: &BTreeMap<PathBuf, What>) {
    take_away(at);
    std::fs::create_dir_all(at).expect("the directory");
    let mut first: BTreeMap<u64, PathBuf> = BTreeMap::new();
    for (path, what) in all {
        let path = at.join(path);
        match what {
            What::Dir(_) => std::fs::create_dir(&path).expect("a directory"),
            What::Link(to) => symlink(to, &path).expect("a link"),
            What::File(_, _, number) if first.contains_key(number) => {
                std::fs::hard_link(&first[number], &path).expect("another name");
            }
            What::File(content, mode, number) => {
                std::fs::write(&path, content).expect("a file");
                set_mode(&path, *mode);
                first.insert(*number, path);
            }
        }
    }
    for (path, what) in all {
        if let What::Dir(mode) = what {
            set_mode(&at.join(path), *mode);
        }
    }
}

/// The files before each case: `d1` with a file of two names and a directory, and three links that lead there.
fn before() -> BTreeMap<PathBuf, What> {
    let file = |what: &str, number| What::File(what.as_bytes().to_vec(), 0o644, number);
    let link = |to: &str| What::Link(PathBuf::from(to));
    let all = [
        ("r", What::Dir(0o755)),
        ("r/d1", What::Dir(0o755)),
        ("r/d1/x", file("0", 1)),
        ("r/d1/y", file("0", 1)),
        ("r/d1/f", file("f", 2)),
        ("r/d1/s", What::Dir(0o755)),
        ("r/d1/s/n", file("n", 3)),
        ("r/d2", What::Dir(0o755)),
        ("r/l", link("d1")),
        ("r/ll", link("l")),
        ("r/k", link("d1/x")),
    ];
    all.into_iter().map(|(path, what)| (PathBuf::from(path), what)).collect()
}

/// What one unit was told to do, and what it saw.
type Saw = Vec<(String, String)>;

/// What became of one unit of a case.
#[derive(Debug)]
struct End {
    saw: Saw,
    gaps: Vec<String>,
    facts: Vec<Fact>,
    /// What of its record holds no more on the files as they were before, and as the two left them.
    broken: [Vec<Fact>; 2],
    /// What it saw alone on them, where its record holds or a case that is written down asks for it.
    alone: [Option<Saw>; 2],
}

impl End {
    fn is_kept(&self, on: usize) -> bool {
        self.gaps.is_empty() && self.broken[on].is_empty()
    }

    /// The facts that could tell it, and what it saw beside what it sees alone.
    fn text(&self) -> String {
        let is_of_case = |fact: &&Fact| format!("{fact:?}").contains("/r/");
        let facts: Vec<&Fact> = self.facts.iter().filter(is_of_case).collect();
        let on: Vec<_> = (0..2).filter(|on| self.is_kept(*on)).map(|on| (on, &self.alone[on])).collect();
        format!("saw {:?}\nalone {on:?}\nfacts {facts:?}", self.saw)
    }

    fn is_wrong(&self) -> bool {
        (0..2).any(|on| self.is_kept(on) && self.alone[on].as_ref().is_some_and(|alone| *alone != self.saw))
    }
}

fn pair() -> &'static str {
    common::program(env!("CARGO_BIN_EXE_pair"))
}

/// The files with more than one name, by all their names.
fn names_of_one(all: &BTreeMap<PathBuf, What>) -> BTreeSet<Vec<&PathBuf>> {
    let mut names: BTreeMap<u64, Vec<&PathBuf>> = BTreeMap::new();
    for (path, what) in all {
        if let What::File(_, _, number) = what {
            names.entry(*number).or_default().push(path);
        }
    }
    names.into_values().filter(|names| names.len() > 1).collect()
}

/// Whether a question about the files of a case has this answer for the files in another directory. All else is as it was.
fn holds(case: &str, root: &Path, (ask, got): &Fact) -> bool {
    let there = |path: &String| {
        let below = Path::new(path).strip_prefix(case).ok()?;
        Some(root.join(below).to_str().expect("a text").to_owned())
    };
    let ask = match ask {
        Ask::File(path) => there(path).map(Ask::File),
        Ask::Link(path) => there(path).map(Ask::Link),
        Ask::Dir(path, without) => there(path).map(|path| Ask::Dir(path, without.clone())),
        Ask::Others(path, own) => there(path).map(|path| Ask::Others(path, own.clone())),
        Ask::May(path, what) => there(path).map(|path| Ask::May(path, what.clone())),
        Ask::Variable(_) | Ask::Host(_) | Ask::Place(_) | Ask::Told(..) => None,
    };
    ask.is_none_or(|ask| *got != Got::Unknown && answer::now(&ask) == *got)
}

/// The same program, watched by nobody.
struct Free {
    process: Child,
    from: BufReader<ChildStdout>,
}

impl Drop for Cases {
    fn drop(&mut self) {
        take_away(&self.scratch.at);
    }
}

impl Free {
    fn start(top: &Path) -> Self {
        let mut one = Command::new(pair());
        let one = one.env("INCREMENTAL_MARK", top.join("marks")).stdin(Stdio::piped()).stdout(Stdio::piped());
        let mut process = one.spawn().expect("the program");
        let from = BufReader::new(process.stdout.take().expect("its output"));
        Self { process, from }
    }

    fn ask(&mut self, line: &str) -> String {
        writeln!(self.process.stdin.as_mut().expect("its input"), "{line}").expect("it takes it");
        let mut said = String::new();
        self.from.read_line(&mut said).expect("it answers");
        said.trim_end().to_owned()
    }

    /// One unit does its orders with nobody else at work.
    fn alone(&mut self, root: &Path, orders: &Saw) -> Saw {
        assert_eq!(self.ask(&format!("in {}", root.to_str().expect("a text"))), "ok");
        orders.iter().map(|(order, _)| (order.clone(), self.ask(&format!("a {order}")))).collect()
    }
}

impl Drop for Free {
    fn drop(&mut self) {
        drop(self.process.stdin.take());
        let _ = self.process.wait();
    }
}

/// A look of one unit, by which call it is made, what it says if nobody is there, and what the other unit does and takes back.
struct Flight {
    look: &'static str,
    call: libc::c_long,
    alone: &'static str,
    does: &'static str,
    back: &'static str,
}

/// What lies at a path: what is in it, who may use it and how many names it has.
type Lies = Option<(Vec<u8>, u32, u64)>;

fn lies(at: &Path) -> Lies {
    let there = at.symlink_metadata().ok()?;
    let there = at.metadata().unwrap_or(there);
    Some((std::fs::read(at).unwrap_or_default(), there.mode(), there.nlink()))
}

/// The places for which a client answers itself, each with what it says of what lies there, if it says that.
type Answered = Vec<(PathBuf, Option<Lies>)>;

/// What a client can answer for itself in the record of a unit: what was not there whenever the unit looked, and the files of its
/// start that were the same at each use. Each has what lies there now. What only the start used has none: for that the client
/// says what it is made of, so it means the file that lay there at first.
fn answered(worker: &Worker, unit: &str, top: &Path, case: &str) -> Answered {
    let root = top.join(case);
    let of_dir = |dir| ["x", "y", "z", "f", "n", "s/n", "s/z", "t/n"].map(|name| root.join(dir).join(name));
    let files = [&["r/d1", "r/l", "r/ll", "r/d2", "r/d1/s"].map(of_dir).concat()[..], &[root.join("r/k")]].concat();
    let at_start = worker.watched.at_start(unit, &files);
    let mut unchanged = worker.watched.unchanged(unit, &files);
    unchanged.retain(|path| !at_start.contains(path));
    let missed =
        worker.watched.missed(unit, std::slice::from_ref(&root), &[]).into_iter().map(|path| (path, Some(None)));
    let now = |path: String| (path.clone(), Some(lies(&top.join(path))));
    let all = missed.chain(unchanged.into_iter().map(now)).chain(at_start.into_iter().map(|path| (path, None)));
    all.map(|(path, had)| (PathBuf::from(path), had)).collect()
}

/// One recorder for many cases, each in a directory of its own.
struct Cases {
    /// Whether the client answers for what [`answered`] gives. Then a unit is judged only where the same lies there at first.
    answers: bool,
    /// How many places it answered for.
    answered: usize,
    scratch: Scratch,
    worker: Option<Worker>,
    free: Free,
    lists: Lists,
    many: usize,
}

impl Cases {
    fn new(name: &str) -> Self {
        let scratch = Scratch::new(name);
        let free = Free::start(&scratch.at);
        Self { answers: false, answered: 0, scratch, worker: None, free, lists: Lists::default(), many: 0 }
    }

    /// Does a case: each line is `a <order>`, `b <order>` or `both <order>|<order>`. Gives the end of both units. After the line
    /// `a end` or `b end` that process goes on, but no more for its unit. A line `early <order>` is done before a unit begins, and
    /// a line `out <order>` by a program that no recorder watches.
    fn case(&mut self, orders: &[String], always: bool) -> [End; 2] {
        self.begun(orders, always, &mut |_, _| {})
    }

    /// The same, with something else that is done first. It adds what the first unit saw.
    fn begun(
        &mut self,
        orders: &[String],
        always: bool,
        first_of_all: &mut dyn FnMut(&mut Worker, &mut Saw),
    ) -> [End; 2] {
        // What a recorder knows grows with each case.
        if self.many > 0
            && self.many.is_multiple_of(40)
            && let Some(worker) = self.worker.take()
        {
            worker.end();
            self.lists = Lists::default();
            // The next unit has what was asked about them before it began, so they stayed until now.
            for number in self.many - 39..=self.many {
                take_away(&self.scratch.at.join(format!("case{number}")));
            }
        }
        self.many += 1;
        let top = &self.scratch.at;
        let worker = self.worker.get_or_insert_with(|| {
            let mut settings = settings(top);
            settings.variables = vec!["PATH".to_owned(), observer::MARK.to_owned()];
            settings.mark = Some(top.join("marks"));
            settings.accepted = vec![observer::PLUG_IN.to_owned()];
            Worker::start(&[pair()], top, &settings)
        });
        let name = format!("case{}", self.many);
        let root = &top.join(&name);
        put_back(root, &before());
        assert_eq!(worker.ask(&format!("in {}", root.to_str().expect("a text"))), "ok");
        let early = orders.iter().filter_map(|line| line.strip_prefix("early "));
        early.for_each(|order| assert_eq!(worker.ask(&format!("a {order}")), "ok", "{order}"));
        let first = files(root);
        let mut saw = [Saw::new(), Saw::new()];
        let units = ["a", "b"].map(|unit| format!("{unit}{}", self.many));
        for (who, (unit, saw)) in ["a", "b"].iter().zip(units.iter().zip(&mut saw)) {
            saw.push((format!("begin {unit}"), worker.ask(&format!("{who} begin {unit}"))));
        }
        first_of_all(worker, &mut saw[0]);
        let mut has_ended = [false; 2];
        // The engine asks for the record of a unit when that ends, and then another one can still be at work.
        let mut seen = [None, None];
        let orders = orders.iter().map(String::as_str).filter(|line| !line.starts_with("early "));
        for line in orders.chain(["a end", "b end"]) {
            let (who, order) = line.split_once(' ').expect("whose order it is");
            if let ("a" | "b", "end") = (who, order) {
                let at = usize::from(who == "b");
                if !std::mem::replace(&mut has_ended[at], true) {
                    let order = format!("end {}", units[at]);
                    let said = worker.ask(&format!("{who} {order}"));
                    saw[at].push((order, said));
                    let own = if self.answers { answered(worker, &units[at], top, &name) } else { Vec::new() };
                    let parts: Vec<PathBuf> = own.iter().map(|(path, _)| top.join(path)).collect();
                    let of_it = worker.watched.seen(&units[at], &[], &parts);
                    let raced = of_it.raced.iter().map(|one| format!("raced: {}: {}", one.path, one.unit));
                    self.answered += own.len();
                    seen[at] = Some((of_it.gaps.iter().cloned().chain(raced).collect(), self.lists.all(&of_it), own));
                }
                continue;
            }
            // The same unit once more, in the process that has what the first time left there, or its own code begins.
            if let ("a" | "b", "begin" | "ready") = (who, order) {
                let at = usize::from(who == "b");
                let order = format!("{order} {}", units[at]);
                let said = worker.ask(&format!("{who} {order}"));
                saw[at].push((order, said));
                continue;
            }
            if who == "out" {
                assert_eq!(self.free.ask(&format!("in {}", root.to_str().expect("a text"))), "ok");
                assert_eq!(self.free.ask(&format!("a {order}")), "ok", "{order}");
                continue;
            }
            let said = worker.ask(line);
            let mut sees = |at: usize, order: &str, said: &str| {
                if !has_ended[at] {
                    saw[at].push((order.to_owned(), said.to_owned()));
                }
            };
            match who {
                "a" => sees(0, order, &said),
                "b" => sees(1, order, &said),
                _ => {
                    let (orders, said) =
                        (order.split_once('|').expect("two"), said.split_once('|').expect("two answers"));
                    sees(0, orders.0, said.0);
                    sees(1, orders.1, said.1);
                }
            }
        }
        let states = [first, files(root)];
        let mut both =
            seen.into_iter().flatten().zip(saw).map(|(seen, saw)| self.end_of(&name, &states, seen, saw, always));
        [both.next().expect("a"), both.next().expect("b")]
    }

    /// The first unit looks, and the second one does something there once the recorder has let the first one go and before the
    /// kernel has made its call, if that comes late enough. Then it takes that back.
    fn flight(&mut self, slow: &dyn Fn(i32), Flight { look, call, does, back, .. }: &Flight) -> End {
        let [mut end, _] = self.begun(&[], false, &mut |worker, saw| {
            let pid = worker.ask("a pid").parse::<i32>().expect("its number");
            slow(pid);
            let idle: libc::sched_param = unsafe { std::mem::zeroed() };
            assert_eq!(unsafe { libc::sched_setscheduler(pid, libc::SCHED_IDLE, &raw const idle) }, 0);
            let now = || std::fs::read_to_string(format!("/proc/{pid}/syscall")).unwrap_or_default();
            let waits = format!("{call} ");
            assert_eq!(worker.ask(&format!("go {look}")), "ok");
            let since = std::time::Instant::now();
            let is_late = || since.elapsed().as_millis() > 200;
            while !now().starts_with(&waits) && !is_late() {}
            while now().starts_with(&waits) && !is_late() {}
            does.split("; ").for_each(|order| assert_eq!(worker.ask(&format!("b {order}")), "ok", "{order}"));
            saw.push(((*look).to_owned(), worker.ask("hear a")));
            back.split("; ").for_each(|order| assert_eq!(worker.ask(&format!("b {order}")), "ok", "{order}"));
        });
        end.alone = [None, None];
        end
    }

    /// The first unit looks again and again for a file that is not in the directory that it made, and something outside the work
    /// puts a directory with such a file in the place of that one in one call. No file of the unit's own tells it.
    fn swapped_at_once(&mut self) -> End {
        let root = self.scratch.at.join(format!("case{}", self.many + 1));
        let [end, _] = self.begun(&[], false, &mut |worker, saw| {
            std::fs::create_dir(root.join("r/w")).expect("another directory");
            std::fs::write(root.join("r/w/p"), "1").expect("a file in it");
            saw.push(("mkdir r/d2/m".to_owned(), worker.ask("a mkdir r/d2/m")));
            assert_eq!(worker.ask("go until r/d2/m/p"), "ok");
            std::thread::sleep(std::time::Duration::from_millis(5));
            let [one, other] = ["r/w", "r/d2/m"].map(|path| {
                std::ffi::CString::new(root.join(path).into_os_string().into_encoded_bytes()).expect("a path")
            });
            let (at, how) = (libc::AT_FDCWD, libc::RENAME_EXCHANGE);
            assert_eq!(unsafe { libc::renameat2(at, one.as_ptr(), at, other.as_ptr(), how) }, 0);
            saw.push(("until r/d2/m/p".to_owned(), worker.ask("hear a")));
        });
        end
    }

    /// Does orders of one unit, and gives whether its record still holds once others were done, and what it sees then.
    fn after(&mut self, orders: &str, change: &str) -> (bool, Saw, Saw) {
        let [mut end, _] = self.case(&lines(orders), false);
        let root = self.scratch.at.join("alone");
        put_back(&root, &before());
        let change: Saw = lines(change).into_iter().map(|line| (line, String::new())).collect();
        assert!(self.free.alone(&root, &change).iter().all(|(_, said)| said == "ok"), "{change:?}");
        let case = format!("case{}", self.many);
        end.broken[0] = end.facts.iter().filter(|fact| !holds(&case, &root, fact)).cloned().collect();
        let now = self.free.alone(&root, &end.saw);
        println!("{:?}: {:?} {:?}", end.saw, end.gaps, end.broken[0]);
        (end.is_kept(0), end.saw, now)
    }

    /// What became of a unit, by what it does alone.
    fn end_of(
        &mut self,
        case: &str,
        states: &[BTreeMap<PathBuf, What>; 2],
        (gaps, facts, own): (Vec<String>, Vec<Fact>, Answered),
        saw: Saw,
        always: bool,
    ) -> End {
        let root = &self.scratch.at.join("alone");
        let mut end = End { saw, gaps, facts, broken: [Vec::new(), Vec::new()], alone: [None, None] };
        // A move of a file to another name of it does nothing, and whether two names are of one file is no question.
        let moves = end.saw.iter().any(|(order, _)| order.starts_with("rename "));
        for (on, state) in states.iter().enumerate() {
            if on == 1 && moves && names_of_one(state) != names_of_one(&states[0]) {
                continue;
            }
            put_back(root, state);
            let is_same = |(path, had): &(PathBuf, Option<Lies>)| {
                had.as_ref().is_none_or(|had| lies(&root.join(path.strip_prefix(case).unwrap())) == *had)
            };
            if on == 0 && !own.iter().all(is_same) {
                end.gaps.push("something else was there at first, and the client answers for it".to_owned());
            }
            // What the unit made there itself is the client's too.
            if on == 1 && self.answers {
                continue;
            }
            end.broken[on] = end.facts.iter().filter(|fact| !holds(case, root, fact)).cloned().collect();
            if end.is_kept(on) || always {
                end.alone[on] = Some(self.free.alone(root, &end.saw));
            }
        }
        end
    }
}

fn lines(orders: &str) -> Vec<String> {
    orders.split(';').map(|line| line.trim().to_owned()).collect()
}

/// Does cases in which `a` sees what it does not see alone, so that it may not be kept. Gives those that show nothing and those
/// in which it is kept all the same.
fn kept_wrongly(cases: &mut Cases, all: impl Iterator<Item = String>) -> Vec<String> {
    let mut wrong = Vec::new();
    for orders in all {
        let [a, _] = cases.case(&lines(&orders), true);
        if a.alone[0].as_ref() == Some(&a.saw) {
            wrong.push(format!("shows nothing: {orders}: {:?}", a.saw));
        } else if a.is_kept(0) || a.is_kept(1) {
            wrong.push(format!("kept wrongly: {orders}: {:?}: {:?}", a.saw, a.facts));
        }
    }
    wrong
}

/// What another unit does to a place while this one looks at it by some name.
#[test]
fn a_unit_is_not_kept_over_what_another_one_did_under_any_name() {
    let mut cases = Cases::new("pairs-names");
    // The name of `r/d1`, and in which directory the unit is.
    let names = [
        ("r/d1", ""),
        ("r//d1/.", ""),
        ("../d1", "r/d2"),
        ("../d1", "r/l"),
        ("r/l", ""),
        ("r/ll", ""),
        ("r/l/../d1", ""),
        ("r/d2/../l", ""),
        ("/proc/self/cwd/r/l", ""),
        ("/proc/self/cwd", "r/d1"),
        ("/proc/self/cwd/../l", "r/d2"),
    ];
    // What `a` does with a name, what `b` does by the plain name, and how it takes that back.
    let looks = [
        ("stat @/z", "write r/d1/z new", "remove r/d1/z"),
        ("lstat @/z", "write r/l/z new", "remove r/ll/z"),
        ("read @/z", "rename r/d1/f r/d1/z", "rename r/d1/z r/d1/f"),
        ("read @/x", "write r/d1/x new", "write r/d1/x 0"),
        ("read @/x", "write r/d1/y new", "write r/l/y 0"),
        ("list @", "new r/d1/z", "remove r/d1/z"),
        ("list @/s", "mkdir r/d1/s/m", "rmdir r/d1/s/m"),
        ("stat @/s/n", "rename r/d1/s r/d1/t", "rename r/d1/t r/d1/s"),
        ("stat @/t/n", "rename r/d1/s r/d1/t", "rename r/d1/t r/d1/s"),
        ("stat @/t/n", "symlink s r/d1/t", "remove r/d1/t"),
    ];
    let all = names.iter().flat_map(|(name, dir)| {
        looks.iter().map(move |(look, does, back)| {
            let look = look.replace('@', name);
            let start = if dir.is_empty() { String::new() } else { format!("a cd {dir}; ") };
            format!("{start}a {look}; b {does}; a {look}; b {back}")
        })
    });
    let wrong = kept_wrongly(&mut cases, all);
    assert!(wrong.is_empty(), "{} of 110: {wrong:#?}", wrong.len());
}

/// The places that a unit changed itself, and a change by another one that no question would show.
#[test]
fn what_another_unit_did_to_ones_own_place_is_not_ones_own() {
    let mut cases = Cases::new("pairs-own");
    let all = [
        "a write r/d1/z mine; b remove r/d1/z; a stat r/d1/z",
        "a write r/l/z mine; b remove r/d1/z; a stat r/l/z",
        "a mkdir r/d2/m; a new r/d2/m/p; b remove r/d2/m/p; a list r/d2/m; a rmdir r/d2/m",
        "a new r/d2/p; b remove r/d2/p; a list r/d2",
        "a write r/l/z mine; b write r/d1/z theirs; a read r/l/z; a remove r/l/z",
        "a write r/d1/z mine; a link r/d1/z r/d2/z; b write r/d2/z theirs; a read r/d1/z; a remove r/d1/z; a remove r/d2/z",
        "a write r/d1/x mine; b write r/d1/x 0; a read r/d1/x",
        "a write r/d1/x mine; b write r/d1/y 0; a read r/d1/x",
        "b hold r/d1/x; a write r/d1/x mine; b put 0; a read r/d1/x",
        "a remove r/d1/f; b write r/d1/f f; a read r/d1/f",
        // What it opened held something else for a moment, and has the old content again.
        "b hold r/d1/f; a open r/d1/f; b cut; a get; b put f",
        "b hold r/l/f; a sleep 30; a open r/ll/f; b cut; a get; b put f",
        "a remove r/l/f; b write r/d1/f f; a read r/d1/f",
        // The way of a path leads elsewhere, or nowhere, once another one was there.
        "b remove r/l; a write r/d1/z n; a stat r/ll/z; a remove r/d1/z; b symlink d1 r/l",
        "b remove r/l; a write r/d1/z n; a list r/ll; a remove r/d1/z; b symlink d1 r/l",
        "a write r/d1/x f; b remove r/d1/x; b write r/d1/y 0; a read r/l/y; b link r/d1/y r/d1/x",
        "a symlink x r/d1/t/n; b write r/d1/t 1; a lstat r/d1/t/n; b remove r/d1/t",
        // The kernel refuses to take the link away like that, and it still leads there.
        "a symlink d2 r/d1/z; b write r/d1/z n; a rmdir r/d1/z; a stat r/d1/z; b remove r/d1/d2; a remove r/d1/z",
        // It has the file open and reads it once another one wrote there.
        "a open r/d1/y; b write r/d1/y 1; a get; b write r/d1/y 0",
        "a write r/d2/../d1/y 1; b remove r/d1/x; b write r/d1/x 0; a read r/d1/x; b remove r/d1/x; b link r/d1/y r/d1/x",
        "a stat r/d1/t/n; b mkdir r/d1/t; b new r/d1/t/n; a lstat r/d1/t/n; b remove r/d1/t/n; b rmdir r/d1/t",
        // It lists a name that is another one's, and makes that name itself once it is gone.
        "b write r/d1/z n; a list r/l; b remove r/d1/z; a new r/l/z",
        "a remove r/d1/f; b write r/d1/f f; a list r/d1; a remove r/l/f",
        // It wrote to the file by its other name, and that one was gone by then.
        "a read r/d1/y; b remove r/d1/y; a write r/d1/x n; a stat r/d1/y; b link r/d1/x r/d1/y",
        // The kernel refuses to take it away: it is a link and no directory, or a directory that is not empty.
        "b cd r/d1/s; a symlink d2 r/l/../d1/z; b write ../../d1/z n; a rmdir r/l/../d1/z; a stat r//d1/./z",
        // The directory in which it works gets another name, or goes.
        "a cd r/d1/s; b rename r/d1/s r/d1/z; a list ../../d1/s; b rename r/d1/z r/d1/s",
        "a cd r/d1/s; a stat ../z; b rename r/d1/s r/d1/z; a list ../../d1/s; b rename r/d1/z r/d1/s",
        "b cd r/d2; b rmdir ../d2; a write r/d1/z mine; b remove ../d1/z; a stat r/d1/z",
        "b mkdir r/d2/m; b cd r/d2/m; b rmdir ../m; b rmdir ../../d2; a write r/d1/z mine; b remove ../../d1/z; a stat r/d1/z",
        "a cd r/d1/s; b remove r/d1/s/n; b rmdir r/d1/s; a stat ../../d1/s/../s; b mkdir r/d1/s; b write r/d1/s/n n",
        "a mkdir r/d2/m; a new r/d2/m/p; b rename r/d2/m r/d2/n; a stat r/d2/m/p; b rename r/d2/n r/d2/m; a remove r/d2/m/p; \
         a rmdir r/d2/m",
        "a symlink d2 r/o; b remove r/o; b symlink d1 r/o; a stat r/o/x; b remove r/o",
        "a mkdir r/d2/m; b new r/d2/m/p; a rename r/d2/m r/d2/n; a stat r/d2/n/p; a remove r/d2/n/p; a rmdir r/d2/n",
    ];
    let mut wrong = kept_wrongly(&mut cases, all.into_iter().map(str::to_owned));
    // One writes through the link that the other one takes away, and which of the two is first is another one each time.
    let through = "b symlink d2 r/d1/s/z; both write r/l/s/z n|remove r/d1/s/z; b lstat r/d1/s/z";
    let mut saw = 0;
    for _ in 0..60 {
        let [_, end] = cases.case(&lines(through), false);
        saw += usize::from(end.saw.iter().any(|(order, said)| order.starts_with("lstat") && said != "nothing"));
        if end.is_wrong() {
            wrong.push(end.text());
        }
    }
    assert!(saw > 0, "the write never came after the link was gone, so this shows nothing");
    // Who may do what binds nobody who is root.
    if unsafe { libc::geteuid() } != 0 {
        let of_rights = [
            "a chmod 400 r/d1/f; b chmod 644 r/l/f; a may r/d1/f",
            // The two are names of one file.
            "a may r/d1/x; b chmod 444 r/d1/y; a may r/d1/x; b chmod 644 r/d1/y",
            // The kernel refuses to take the link away, for the rights of its directory, and it still leads there.
            "a symlink ../z r/d1/s/z; a chmod 555 r/d1/s; a remove r/d1/s/z; b new r/d1/z; a stat r/d1/s/z; b remove r/d1/z; \
             a chmod 755 r/d1/s; a remove r/d1/s/z",
        ];
        wrong.extend(kept_wrongly(&mut cases, of_rights.into_iter().map(str::to_owned)));
    }
    assert!(wrong.is_empty(), "{wrong:#?}");
}

/// A removal finds nothing and is let go, another unit makes the file, and then the kernel makes the call and takes that away.
/// To the recorder that call was to do nothing. Which of the two is first is another one each time, and about one time in ten
/// meets this.
#[test]
fn a_unit_is_not_kept_where_a_removal_that_had_found_nothing_took_its_file() {
    let mut cases = Cases::new("pairs-tried");
    let orders = "b cd r/d2; both write r/l/z 0|remove ../d1/z; a mkdir r/l/../d1/z; b mkdir ../d1/x";
    let (mut gone, mut wrong) = (0, Vec::new());
    for _ in 0..100 {
        let [end, _] = cases.case(&lines(orders), false);
        gone += usize::from(end.saw.iter().any(|(order, said)| order.starts_with("mkdir") && said == "ok"));
        if end.is_wrong() {
            wrong.push(end.text());
        }
    }
    println!("{gone} of 100 files were taken away, {} units kept wrongly", wrong.len());
    assert!(gone > 0, "no file was taken away, so this shows nothing");
    assert!(wrong.is_empty(), "{wrong:#?}");
}

/// A unit read a file and writes to it by its other name. Where it read it, there is another unit's own file by then, which that write
/// leaves as it is. So the other unit raced with nobody, and it is kept.
#[test]
fn a_unit_is_kept_where_another_one_wrote_only_to_the_file_that_was_at_its_place_before() {
    let mut cases = Cases::new("pairs-was-there");
    let orders = "a read r/d1/y; b remove r/d1/y; b write r/d1/y 1; a write r/d1/x n";
    let [reads, makes] = cases.case(&lines(orders), true);
    assert_eq!(makes.gaps, Vec::<String>::new(), "{}", makes.text());
    assert!(makes.is_kept(0) && !makes.is_wrong(), "{}", makes.text());
    // What it read was taken away while it ran.
    assert!(reads.gaps.iter().any(|gap| gap.starts_with("raced: ")), "{:?}", reads.gaps);
}

/// Its record holds two answers about one right, so it would run again anyway. It says beside whom it ran too, so that it runs
/// without that one then.
#[test]
fn a_unit_says_who_changed_only_rights_beside_it() {
    if unsafe { libc::geteuid() } == 0 {
        return; // rights bind nobody who is root
    }
    let orders = "a may r/d2; b chmod 555 r/d2; a new r/d2/p; b chmod 755 r/d2; a remove r/d2/p";
    let [a, _] = Cases::new("pairs-rights").case(&lines(orders), true);
    assert!(a.saw.iter().any(|(order, said)| order == "new r/d2/p" && said == "error 13"), "{:?}", a.saw);
    assert!(a.gaps.iter().any(|gap| gap.starts_with("raced: ")), "{:?}", a.gaps);
}

/// Both only write to one file, each by its own name for it. No look of the one is at the other's name, and still the file is not
/// what one of them alone leaves.
#[test]
fn a_unit_that_only_wrote_to_a_file_says_who_wrote_to_it_by_another_name() {
    let mut cases = Cases::new("pairs-wrote");
    let apart = "a write r/d1/z 1; b link r/d1/z r/d1/v; a append r/d1/z 1";
    let [a, _] = cases.case(&lines(apart), true);
    assert!(a.is_kept(0), "a second name alone changes nothing in the file: {:?} {:?}", a.gaps, a.broken[0]);
    let [a, _] = cases.case(&lines(&format!("{apart}; b write r/d1/v 2")), true);
    assert_eq!(a.alone[0].as_ref(), Some(&a.saw), "it saw the other one, so this shows nothing of who only writes");
    assert!(a.gaps.iter().any(|gap| gap.starts_with("raced: ")), "{:?}", a.gaps);
}

/// Each of them makes sure that a directory is there, and it was there before. So nobody raced. That the process which made it
/// found nothing there is a question of its own.
#[test]
fn units_that_find_what_was_made_before_them_did_not_race() {
    let mut cases = Cases::new("pairs-early");
    for orders in [
        "early mkdir r/t; a mkdir r/t; b mkdir r/t; a stat r/t; b stat r/t",
        "early mkdir r/t; a mkdir r/t; b mkdir r/t; a new r/t/a; b new r/t/b; a stat r/t; b stat r/t; a remove r/t/a; b remove r/t/b",
        "early remove r/d1/x; a remove r/d1/x; b remove r/d1/x; a stat r/d1/x; b stat r/d1/x",
        // Whoever made it makes sure of it again and again, for no unit.
        "early mkdir r/t; b end; b mkdir r/t; a stat r/t; b mkdir r/t",
        "early mkdir r/t; b end; b mkdir r/t; a mkdir r/t; a new r/t/a; b mkdir r/t; a remove r/t/a; a stat r/t",
    ] {
        for (unit, end) in ["a", "b"].iter().zip(cases.case(&lines(orders), true)) {
            assert_eq!(end.alone[0].as_ref(), Some(&end.saw), "{unit} saw the other one: {orders:?}");
            assert_eq!(end.gaps, Vec::<String>::new(), "{unit}: {orders:?}");
        }
    }
}

/// What the kernel refuses changes nothing for anybody.
#[test]
fn units_beside_one_whose_removals_were_refused_did_not_race() {
    let mut cases = Cases::new("pairs-refused");
    let orders =
        "a stat r/d1; b rmdir r/d1; b remove r/d1/s; b rmdir r/d1/f; a stat r/d1; a stat r/d1/s; a read r/d1/f";
    for (unit, end) in ["a", "b"].iter().zip(cases.case(&lines(orders), true)) {
        assert_eq!(end.alone[0].as_ref(), Some(&end.saw), "{unit} saw the other one");
        assert!(end.is_kept(0), "{unit}: {:?} {:?}", end.gaps, end.broken[0]);
    }
}

/// Two units that share a place and do not disturb each other are both kept.
#[test]
fn units_that_find_what_they_left_are_kept() {
    let mut cases = Cases::new("pairs-kept");
    for orders in [
        "a stat r/d1/z; b stat r/l/z; a read r/ll/x; b read r/d1/x",
        "a write r/a mine; b write r/b mine; a read r/a; b read r/b; a remove r/a; b remove r/b",
        "a new r/l/a; b new r/d1/b; a stat r/d1/a; b stat r/ll/b; a remove r/d1/a; b remove r/d1/b",
        "a mkdir r/a; a new r/a/z; b mkdir r/b; b new r/b/z; a list r/a; a remove r/a/z; a rmdir r/a; b remove r/b/z; b rmdir r/b",
        "both stat r/d1/x|stat r/d1/x; both read r/l/x|read r/l/x; both list r/d1|list r/ll",
        // The two are names of one file, and it changes the rights itself of which it was told by the other name.
        "a may r/d1/x; a chmod 444 r/d1/y; b stat r/d1/f",
    ] {
        for (unit, end) in ["a", "b"].iter().zip(cases.case(&lines(orders), true)) {
            assert_eq!(end.alone[0].as_ref(), Some(&end.saw), "{unit} saw the other one: {orders:?}");
            assert!(end.is_kept(0), "{unit} is not kept: {orders:?}: {:?} {:?}", end.gaps, end.broken[0]);
        }
    }
}

/// Two units that take one lock file in turn while both are at work saw nothing of each other, but nothing in their records says
/// so. This is what the rule gives up: it asks for no order. One after the other they are kept.
#[test]
fn units_that_take_one_lock_file_in_turn_raced() {
    let mut cases = Cases::new("pairs-lock");
    let mut raced = |orders: &str| {
        cases.case(&lines(orders), true).map(|end| {
            assert_eq!(end.alone[0].as_ref(), Some(&end.saw), "{orders:?}");
            end.gaps.iter().filter(|gap| gap.starts_with("raced: ")).count()
        })
    };
    assert_eq!(
        raced("a new r/lock; a remove r/lock; b new r/lock; b remove r/lock; a new r/lock; a remove r/lock"),
        [1, 1]
    );
    assert_eq!(raced("a new r/lock; a remove r/lock; a end; b new r/lock; b remove r/lock"), [0, 0]);
}

/// A unit that had ended before the other one looked at a place did all that it did before that look.
#[test]
fn a_unit_that_looks_after_the_other_one_ended_is_kept() {
    let mut cases = Cases::new("pairs-ended");
    for (orders, saw) in [
        ("b write r/d1/x 1; b end; a read r/d1/x", "\"1\""),
        ("b write r/d1/z n; b remove r/d1/z; b end; a stat r/d1/z", "nothing"),
        ("a new r/lock; a remove r/lock; a end; b new r/lock; b remove r/lock; b stat r/lock", "nothing"),
    ] {
        let looks = usize::from(orders.starts_with("a new"));
        let end = &cases.case(&lines(orders), true)[looks];
        assert!(end.saw.iter().any(|(_, said)| said == saw), "it did not see {saw}: {:?}", end.saw);
        assert_eq!(end.alone[1].as_ref(), Some(&end.saw), "{orders:?}");
        assert!(end.is_kept(1), "it is not kept: {orders:?}: {:?} {:?}", end.gaps, end.broken[1]);
    }
}

/// A unit made a file, another one has it open, and the kernel refuses to take it away for the first one. Then somebody else writes there, the
/// other unit reads that, and he puts back what was there. That the two units raced does not say so, and a client may know better than the
/// recorder what such a race means.
#[test]
fn a_file_that_another_unit_was_to_take_away_and_did_not_is_looked_at_again() {
    let mut cases = Cases::new("pairs-not-taken");
    let start = "a write r/d2/z A; b open r/d2/z; a refused r/d2/z";
    for (then, said, is_moved) in
        [("b get", "\"A\"", false), ("out write r/d2/z B; b get; out write r/d2/z A", "\"B\"", true)]
    {
        let [a, b] = cases.case(&lines(&format!("{start}; {then}")), true);
        assert!(a.saw.iter().any(|(order, said)| order.starts_with("refused ") && said == "error 14"), "{:?}", a.saw);
        assert!(b.saw.iter().any(|(order, got)| order == "get" && got == said), "{then}: {:?}", b.saw);
        let moved = b.gaps.iter().filter(|gap| gap.contains("r/d2/z: its content changed while the work ran")).count();
        assert_eq!(moved, usize::from(is_moved), "{then}: {:?}", b.gaps);
    }
}

/// Its end says nothing of a look before it.
#[test]
fn a_unit_is_not_kept_over_what_the_other_one_did_after_a_look() {
    let mut cases = Cases::new("pairs-end");
    let all = [
        "a open r/d1/y; b write r/d1/y 1; b end; a get",
        "a open r/d1/y; b write r/d1/y 1; b end; a begin; a get",
        "a cd r/d1/s; a write ../z mine; a stat ../z; b remove r/d1/z; b end; a stat ../z",
        "a open r/d1/y; b write r/d1/y 1; a get; b write r/d1/y 0; b end; a stat r/d1/y",
        "a stat r/d1/z; b write r/d1/z n; a list r/d1; b remove r/d1/z; b end; a stat r/d1/z",
    ];
    let wrong = kept_wrongly(&mut cases, all.into_iter().map(str::to_owned));
    assert!(wrong.is_empty(), "{wrong:#?}");
}

/// What a process does after the end of its unit belongs to no unit, and so does what a process does that the unit left running.
#[test]
fn a_unit_is_not_kept_over_what_no_unit_did_beside_it() {
    let mut cases = Cases::new("pairs-nobody");
    let all = [
        "b end; a open r/d1/y; b write r/d1/y 1; a get; b write r/d1/y 0",
        "b end; b write r/d1/z n; a stat r/d1/z; b remove r/d1/z",
        "b end; b link r/k r/d1/t; a write r/l/../d1/t 0",
        "a cd r/l; b end; b link r/l/../d1/x r/d2/../d1/z; a readlink ..//d1/./z",
        "b end; b remove r/ll; a stat r/ll/x",
        "b cd r/d2; b end; b write ../d1/t f; a lstat r/d1/t/n",
    ];
    let wrong = kept_wrongly(&mut cases, all.into_iter().map(str::to_owned));
    assert!(wrong.is_empty(), "{wrong:#?}");
    // The first write is there for 60 ms only, and on a machine with much to do the look can come later than that.
    let mut saw = 0;
    for turn in 0..50 {
        if turn >= 5 && saw > 0 {
            break;
        }
        let orders = "b later r/d1/y 0; b end; a open r/d1/y; a sleep 90; a get; a sleep 90";
        let [end, _] = cases.case(&lines(orders), false);
        assert!(!end.is_wrong(), "{}", end.text());
        saw += usize::from(end.saw.iter().any(|(order, said)| order == "get" && said == "\"1\""));
    }
    assert!(saw > 0, "it never saw what the process that was left wrote, so this shows nothing");
}

/// Somebody whom no recorder watches puts another directory, or a link to one, where a unit made its own, between two looks of the
/// unit, or takes it away and makes it anew. No call says so, and what the unit does not see alone is at a place of its own, about
/// which there is no question.
#[test]
fn a_unit_is_not_kept_where_a_stranger_swapped_its_own_directory() {
    let mut cases = Cases::new("pairs-stranger");
    let swaps = [
        ("out rename r/d2/m r/old; out rename r/w r/d2/m", "out rename r/d2/m r/w; out rename r/old r/d2/m"),
        ("out rename r/d2/m r/old; out symlink ../w r/d2/m", "out remove r/d2/m; out rename r/old r/d2/m"),
        (
            "out remove r/d2/m/p; out remove r/d2/m/s/n; out rmdir r/d2/m/s; out rmdir r/d2/m; out mkdir r/d2/m; out write r/d2/m/x 1",
            "out new r/d2/m/p",
        ),
    ];
    let looks = ["stat r/d2/m/p", "read r/d2/m/x", "list r/d2/m", "stat r/d2/m/s/n"];
    let start = "out mkdir r/w; out write r/w/x 1; a mkdir r/d2/m; a new r/d2/m/p; a mkdir r/d2/m/s; a new r/d2/m/s/n; \
                 a stat r/d2/m/p; a stat r/d2/m/s/n";
    for look in looks {
        let [a, _] = cases.case(&lines(&format!("{start}; a {look}")), true);
        assert_eq!(a.alone[0].as_ref(), Some(&a.saw), "{look}");
        assert!(a.is_kept(0), "with nothing swapped it is not kept, so the rest shows nothing: {look}: {:?}", a.gaps);
    }
    let all = swaps.iter().flat_map(|(swap, back)| {
        looks.iter().flat_map(move |look| {
            // The recorder looks once in each tick of the clock.
            let swapped = format!("{start}; {swap}; a sleep 15; a {look}");
            let taken_back = format!("{swapped}; {back}; a stat r/d2/m/p");
            [swapped, taken_back]
        })
    });
    let wrong = kept_wrongly(&mut cases, all);
    assert!(wrong.is_empty(), "{} of 24: {wrong:#?}", wrong.len());
}

/// The same where the unit took something away, and somebody else put something there before it looked again, by either name of the place.
#[test]
fn a_unit_is_not_kept_where_a_stranger_made_anew_what_it_took_away() {
    let mut cases = Cases::new("pairs-put-back");
    for own in [
        "a remove r/d1/x; a stat r/l/x; a read r/d1/x",
        "a remove r/d1/x; a stat r/l/x; a write r/l/x 2; a read r/d1/x",
        "a rename r/d1/f r/d1/there; a stat r/l/f; a read r/l/there",
        "a rmdir r/d1/s; a stat r/d1/s; a read r/d1/s/n",
        "a remove r/d1/s/n; a rmdir r/d1/s; a stat r/d1/s; a stat r/d1/s/n",
    ] {
        let [a, _] = cases.case(&lines(own), true);
        assert!(a.is_kept(0), "it is not kept though nobody else is there: {own}: {:?}", a.gaps);
    }
    // The recorder hears of the look before the work gets its answer, so nobody knows which of the two was first.
    for late in [
        "a remove r/d1/x; a stat r/l/x; out write r/d1/x B",
        "a remove r/d1/s/n; a rmdir r/d1/s; a stat r/d1/s/n; out mkdir r/d1/s; out write r/d1/s/n B",
    ] {
        let [a, _] = cases.case(&lines(late), true);
        assert!(!a.is_kept(0), "it is kept though somebody was there after its last look: {late}");
    }
    let all = [
        "a remove r/d1/x; out write r/d1/x B; a read r/l/x",
        "a remove r/d1/x; out write r/d1/x B; a stat r/d1/x",
        "a remove r/l/x; out symlink f r/d1/x; a read r/d1/x",
        "a rename r/d1/f r/d1/there; out write r/d1/f B; a read r/l/f",
        "a remove r/d1/s/n; a rmdir r/d1/s; out mkdir r/d1/s; out write r/d1/s/n B; a read r/d1/s/n",
        "a remove r/d1/s/n; a rmdir r/d1/s; out mkdir r/d1/s; a list r/d1/s",
    ];
    let wrong = kept_wrongly(&mut cases, all.into_iter().map(str::to_owned));
    assert!(wrong.is_empty(), "{} of 6: {wrong:#?}", wrong.len());
}

/// The same for a directory in which the work changes nothing. The unit asked for a file there before the swap, so its next read of that
/// file asks nothing. What it asks for in between is the same in both directories, or is in neither. So only a look at the directory
/// itself says that the read was of another file, and the stranger puts it back before the unit ends.
#[test]
fn a_unit_is_not_kept_where_a_stranger_swapped_a_directory_for_a_while_that_it_only_reads() {
    let mut cases = Cases::new("pairs-while");
    let start = "out mkdir r/w; out write r/w/x 1; out write r/w/f f; a sleep 15; a read r/d1/x";
    let swaps = [
        ("out rename r/d1 r/old; out rename r/w r/d1", "out rename r/d1 r/w; out rename r/old r/d1"),
        ("out rename r/d1 r/old; out symlink w r/d1", "out remove r/d1; out rename r/old r/d1"),
    ];
    let between = ["a stat r/d1/none", "a read r/d1/f", "a stat r/d1/none; a sleep 15; a stat r/d1/nothing"];
    for look in between {
        let [a, _] = cases.case(&lines(&format!("{start}; {look}; a read r/d1/x")), true);
        assert!(a.is_kept(0), "with nothing swapped it is not kept, so the rest shows nothing: {look}: {:?}", a.gaps);
    }
    let all = swaps.iter().flat_map(|(swap, back)| {
        between.iter().map(move |look| format!("{start}; {swap}; a sleep 15; {look}; a read r/d1/x; {back}"))
    });
    let wrong = kept_wrongly(&mut cases, all);
    assert!(wrong.is_empty(), "{} of 6: {wrong:#?}", wrong.len());
}

/// The same where the unit asks for nothing new in between: it only uses again what it used before. So no look comes from its calls, and
/// what lies there at the end is what lay there at first. Only the time of the last change says that it was away, at whatever is on
/// the way: the file, its directory, and each one above.
fn put_there_for_a_while(name: &str, looks: &[&str], swap: &str, back: &str) {
    let mut cases = Cases::new(name);
    let start = "out mkdir r/w; out write r/w/n 1; out new r/w/none; out mkdir r/v; out mkdir r/v/s; out write r/v/s/n 1; \
                 out new r/v/s/none; out mkdir q; out mkdir q/d1; out mkdir q/d1/s; out write q/d1/s/n 1; out new q/d1/s/none; \
                 out symlink d1 q/l; out write r/was n; out timed r/d1/s/n r/was; a sleep 15";
    // What the work itself, or another unit, makes in the directory gives it another time too.
    let besides = [
        ("", ""),
        ("a new r/d1/s/own;", ""),
        ("", "; a new r/d1/s/own"),
        ("", "; b new r/d1/s/own"),
        ("", "; b new r/d1/own"),
    ];
    let mut wrong = Vec::new();
    for look in looks {
        let again = format!("a {look}; a sleep 15");
        let [a, _] = cases.case(&lines(&format!("{start}; {again}; {again}; a {look}")), true);
        assert!(a.is_kept(0), "with nothing swapped it is not kept, so the rest shows nothing: {look}: {:?}", a.gaps);
        let all =
            besides.iter().map(|(before, after)| format!("{start}; {before} {again}; {swap}; {again}; {back}{after}"));
        wrong.extend(kept_wrongly(&mut cases, all).into_iter().map(|one| one.replace(start, "...")));
    }
    assert!(wrong.is_empty(), "{} of {}: {wrong:#?}", wrong.len(), looks.len() * besides.len());
}

/// All that a unit can ask of a directory, and the same by a link to one above.
const ASKED_BELOW: [&str; 4] = ["read r/d1/s/n", "stat r/d1/s/none", "list r/d1/s", "read r/l/s/n"];

#[test]
fn a_unit_is_not_kept_where_a_file_was_moved_away_for_a_while() {
    let (swap, back) =
        ("out rename r/d1/s/n r/old; out write r/d1/s/n 1", "out remove r/d1/s/n; out rename r/old r/d1/s/n");
    put_there_for_a_while("pairs-back-file", &["read r/d1/s/n", "read r/l/s/n"], swap, back);
}

#[test]
fn a_unit_is_not_kept_where_a_file_had_another_content_for_a_while() {
    let (swap, back) = ("out write r/d1/s/n 1", "out write r/d1/s/n n; out timed r/was r/d1/s/n");
    put_there_for_a_while("pairs-back-content", &["read r/d1/s/n", "read r/l/s/n"], swap, back);
}

#[test]
fn a_unit_is_not_kept_where_a_link_was_moved_away_for_a_while() {
    let (swap, back) = ("out rename r/l r/old; out symlink v r/l", "out remove r/l; out rename r/old r/l");
    put_there_for_a_while("pairs-back-link", &["read r/l/s/n"], swap, back);
}

#[test]
fn a_unit_is_not_kept_where_a_directory_was_moved_away_for_a_while() {
    let (swap, back) =
        ("out rename r/d1/s r/old; out rename r/w r/d1/s", "out rename r/d1/s r/w; out rename r/old r/d1/s");
    put_there_for_a_while("pairs-back-directory", &ASKED_BELOW, swap, back);
}

#[test]
fn a_unit_is_not_kept_where_the_directory_above_was_moved_away_for_a_while() {
    let (swap, back) = ("out rename r/d1 r/old; out rename r/v r/d1", "out rename r/d1 r/v; out rename r/old r/d1");
    put_there_for_a_while("pairs-back-above", &ASKED_BELOW, swap, back);
}

#[test]
fn a_unit_is_not_kept_where_a_directory_far_above_was_moved_away_for_a_while() {
    let (swap, back) = ("out rename r old; out rename q r", "out rename r q; out rename old r");
    put_there_for_a_while("pairs-back-far-above", &ASKED_BELOW, swap, back);
}

#[test]
fn a_directory_that_a_stranger_swaps_within_one_tick_is_found_at_the_end_of_the_unit() {
    let mut cases = Cases::new("pairs-at-once");
    let (mut met, mut tries) = (0, 0);
    while met < 5 && tries < 200 {
        tries += 1;
        let end = cases.swapped_at_once();
        let said = &end.saw[2].1;
        // Else the swap came before its first look.
        if said.starts_with("nothing then file 1") {
            assert!(!end.is_kept(0), "kept wrongly: {:?}: {:?}", end.saw, end.facts);
            met += usize::from(said.ends_with(" in one tick"));
        }
    }
    println!("{met} of {tries} swaps came between two looks in one tick");
    assert!(met > 0, "no swap came between two looks in one tick, so this shows nothing");
}

/// A look at a directory tells its number, and the C compiler drops the second of two include directories that have the same one.
#[test]
fn a_unit_is_not_kept_where_two_directories_are_one_now_or_one_is_two() {
    let mut cases = Cases::new("pairs-which");
    for (orders, change) in [
        ("a same r/d1 r/l", "remove r/l; symlink d2 r/l"),
        ("a same r/d1 r/ll", "remove r/l; symlink d2 r/l"),
        ("a same r/d1/s r/l/s", "remove r/l; symlink d2 r/l; mkdir r/d2/s"),
        ("a same r/d1 r/d2", "rmdir r/d2; symlink d1 r/d2"),
        ("a mkdir r/d2/s; a same r/d1/s r/d2/s; a rmdir r/d2/s", "rmdir r/d2; symlink l r/d2; rename r/d1/s r/d1/t"),
        ("a stat r/d1; a lstat r/d2; a same r/d1 r/d2", "rmdir r/d2; symlink d1 r/d2"),
        // No name that the unit used is another thing now, but the one to which its link leads.
        ("a same r/l r/d2", "rename r/d1 r/old; symlink d2 r/d1"),
    ] {
        let (is_kept, saw, now) = cases.after(orders, change);
        assert_ne!(saw, now, "it shows nothing: {orders}, {change}");
        assert!(!is_kept, "kept wrongly: {orders}, {change}: {saw:?}");
    }
    let (is_kept, saw, now) = cases.after("a same r/d1 r/l; a same r/d1 r/d2", "write r/d2/z new");
    assert_eq!((is_kept, &saw), (true, &now));
}

/// Where a link leads counts for a unit that looks through it, also for a look before anybody changed anything: each of these is
/// the first thing that its recorder hears. The link is the last one before the file, stands in the middle of the path, or is the
/// first or the second of two that lead to each other.
#[test]
fn a_unit_is_not_kept_where_a_link_leads_now_to_what_it_makes_after_its_look() {
    for (orders, change) in [
        ("a stat r/l/m; a mkdir r/d2/m; a stat r/l/m", "remove r/l; symlink d2 r/l"),
        ("a mkdir r/d2/s; a read r/l/s/m; a write r/d2/s/m 1; a read r/l/s/m", "remove r/l; symlink d2 r/l"),
        ("a read r/ll/m; a write r/d2/m 1; a read r/ll/m", "remove r/l; symlink d2 r/l"),
        ("a read r/ll/m; a write r/d2/m 1; a read r/ll/m", "remove r/ll; symlink d2 r/ll"),
    ] {
        let mut cases = Cases::new("pairs-first");
        let (is_kept, saw, now) = cases.after(orders, change);
        assert_ne!(saw, now, "it shows nothing: {orders}, {change}");
        assert!(!is_kept, "kept wrongly: {orders}, {change}: {saw:?}");
    }
}

/// While a unit looks through a link, another one turns it to another directory and turns it back, or a process does that whose unit
/// has ended. At the end everything is as it was, and the unit saw the other directory in between.
#[test]
fn a_unit_is_not_kept_where_a_link_on_its_way_was_turned_and_turned_back() {
    let mut cases = Cases::new("pairs-turned");
    let mut all = Vec::new();
    for (path, link, to) in [
        ("r/l/f", "r/l", "d1"),
        ("r/l/s/n", "r/l", "d1"),
        ("r/ll/f", "r/l", "d1"),
        ("r/ll/f", "r/ll", "l"),
        ("r/ll/s/n", "r/ll", "l"),
    ] {
        let (turned, back) =
            (format!("b remove {link}; b symlink d2 {link}"), format!("b remove {link}; b symlink {to} {link}"));
        for look in ["read", "stat"] {
            for first in ["", "b end; "] {
                all.push(format!("{first}a {look} {path}; {turned}; a {look} {path}; {back}"));
                all.push(format!("{first}{turned}; a {look} {path}; {back}"));
            }
        }
    }
    let many = all.len();
    let wrong = kept_wrongly(&mut cases, all.into_iter());
    assert!(wrong.is_empty(), "{} of {many}: {wrong:#?}", wrong.len());
}

/// The same between two runs: then the unit saw what it would see now, and is kept.
#[test]
fn a_unit_is_kept_where_a_link_on_its_way_leads_to_the_old_place_again() {
    let mut cases = Cases::new("pairs-back");
    for (link, to) in [("r/l", "d1"), ("r/ll", "l")] {
        for orders in
            ["a read r/ll/f; a stat r/ll/s/n", "a read r/ll/m; a write r/d2/m 1; a read r/ll/m; a remove r/d2/m"]
        {
            let change = format!("remove {link}; symlink d2 {link}; remove {link}; symlink {to} {link}");
            let (is_kept, saw, now) = cases.after(orders, &change);
            assert_eq!((is_kept, &saw), (true, &now), "{orders}, {change}");
        }
    }
}

/// A unit that looks through a link and makes it anew itself, as a tool does that sets its link in each run. It leads where it led, so
/// the unit is kept, also where somebody else has made the link anew since. Only where it leads counts from one run to the next.
#[test]
fn a_unit_that_makes_a_link_on_its_way_anew_itself_is_kept() {
    let mut cases = Cases::new("pairs-anew");
    for (link, to) in [("r/l", "d1"), ("r/ll", "l")] {
        let anew =
            [format!("remove {link}; symlink {to} {link}"), format!("symlink {to} r/next; rename r/next {link}")];
        for own in &anew {
            let own: Vec<_> = own.split("; ").map(|order| format!("a {order}")).collect();
            let own = own.join("; ");
            for orders in [
                format!("a read r/ll/f; {own}"),
                format!("{own}; a read r/ll/f"),
                format!("a read r/ll/f; {own}; a stat r/ll/s/n"),
                format!("a read r/ll/f; {own}; a read r/ll/f; {own}"),
            ] {
                for change in ["write r/none 1", &anew[0], &anew[1]] {
                    let (is_kept, ..) = cases.after(&orders, change);
                    assert!(is_kept, "{orders}, {change}");
                }
            }
        }
    }
}

/// A unit looks through a link, turns it itself to another directory, looks through it again and turns it back. The same path was two
/// questions, and the second one is about the other directory: what comes there makes the unit run.
#[test]
fn a_unit_that_turned_a_link_itself_is_not_kept_over_what_it_saw_behind_it() {
    let mut cases = Cases::new("pairs-own-turn");
    for (path, link, to, change) in [
        ("r/l/f", "r/l", "d1", "write r/d2/f 1"),
        ("r/l/s/n", "r/l", "d1", "mkdir r/d2/s; write r/d2/s/n 1"),
        ("r/ll/f", "r/l", "d1", "write r/d2/f 1"),
        ("r/ll/f", "r/ll", "l", "write r/d2/f 1"),
    ] {
        for look in ["read", "stat"] {
            for turn in ["a remove LINK; a symlink TO LINK", "a symlink TO r/next; a rename r/next LINK"] {
                let turn = |to: &str| turn.replace("LINK", link).replace("TO", to);
                let orders = format!("a {look} {path}; {}; a {look} {path}; {}", turn("d2"), turn(to));
                let (is_kept, saw, now) = cases.after(&orders, change);
                assert_ne!(saw, now, "it shows nothing: {orders}, {change}");
                assert!(!is_kept, "kept wrongly: {orders}, {change}: {saw:?}");
                let (is_kept, saw, now) = cases.after(&orders, "write r/d2/z new");
                assert_eq!((is_kept, &saw), (true, &now), "{orders}");
            }
        }
    }
}

/// What one unit alone does, where a path says less than it seems to.
#[test]
fn a_unit_is_not_kept_over_a_change_that_its_paths_do_not_show() {
    let mut cases = Cases::new("pairs-alone");
    for (orders, change) in [
        // Nothing is not the same as a link that leads nowhere.
        ("a new r/d1/z; a remove r/d1/z", "symlink no/where r/d1/z"),
        ("a write r/d1/z f; a lstat r/d1/z; a remove r/d1/z", "symlink ../d2/z r/d1/z"),
        ("a link r/d1/z r/k", "symlink x r/d1/z"),
        // From a directory that is gone, the kernel still gets to the one above.
        ("a mkdir r/d2/m; a cd r/d2/m; a rmdir ../m; a read ../../d1/f", "write r/d1/f 1"),
        ("a mkdir r/d2/m; a cd r/d2/m; a rmdir ../m; a read /proc/self/cwd/../../d1/f", "write r/d1/f 1"),
        // Where it had a file of its own, a link leads now to a file of somebody else.
        (
            "a mkdir r/d2/m; a write r/d2/m/f 1; a remove r/d2/m/f; a rmdir r/d2/m; a symlink ../d1 r/d2/m; a read r/d2/m/f",
            "write r/d1/f 1",
        ),
        // Nothing was there, neither where the link led nor where it leads now, but there the unit makes something itself.
        ("a mkdir r/d2/m; a stat r/l/m", "remove r/l; symlink d2 r/l"),
        ("a write r/d2/m 1; a read r/ll/m", "remove r/l; symlink d2 r/l"),
    ] {
        let (is_kept, saw, now) = cases.after(orders, change);
        assert_ne!(saw, now, "it shows nothing: {orders}, {change}");
        assert!(!is_kept, "kept wrongly: {orders}, {change}: {saw:?}");
    }
    for orders in [
        "a list r/d1; a new r/d1/z; a list r/l; a remove r/d1/z; a list r/d1; a remove r/d1/f; a write r/d1/f f; a list r/d1",
        "a mkdir r/d2/m; a cd r/d2/m; a rmdir ../m; a read ../../d1/f",
        "a mkdir r/d2/m; a cd r/d2/m; a rmdir ../m; a stat ..; a list ..; a read p; a read /proc/self/cwd/../../d1/f",
    ] {
        let (is_kept, saw, now) = cases.after(orders, "write r/d1/x new");
        assert_eq!((is_kept, &saw), (true, &now));
    }
    // It works in a directory that it made, gives it another name and takes it away, and nothing of that is uncertain.
    let orders = "a mkdir r/d2/m; a write r/d2/m/p 1; a cd r/d2/m; a read p; a rename ../m ../n; a read p; a remove p; \
                  a rmdir ../n; a stat p";
    let (is_kept, saw, now) = cases.after(orders, "write r/d2/z new");
    assert_eq!((is_kept, &saw), (true, &now));
}

/// The kernel makes a call only some time after the recorder has let its thread go. What another unit changes in between is not
/// in the answer, and may be in what the call gives.
///
/// Here that takes long: the unit runs only when its processor has nothing else to do, and a thread of this test keeps it busy.
#[test]
fn a_look_that_was_let_go_and_is_not_made_yet_is_uncertain() {
    let mut cases = Cases::new("pairs-flight");
    let mut set: libc::cpu_set_t = unsafe { std::mem::zeroed() };
    assert_eq!(unsafe { libc::sched_getaffinity(0, size_of_val(&set), &raw mut set) }, 0);
    // Another test that does this beside it has to have another processor. On the same one they wait for each other.
    let all: Vec<usize> =
        (0..libc::CPU_SETSIZE as usize).filter(|one| unsafe { libc::CPU_ISSET(*one, &set) }).collect();
    let own = all[std::process::id() as usize % all.len()];
    let pin = |pid: i32| unsafe {
        let mut one: libc::cpu_set_t = std::mem::zeroed();
        libc::CPU_SET(own, &mut one);
        assert_eq!(libc::sched_setaffinity(pid, size_of_val(&one), &raw const one), 0);
    };
    let look = |look, call, alone, does, back| Flight { look, call, alone, does, back };
    let mut all = vec![
        look("stat r/d1/z", libc::SYS_newfstatat, "nothing", "write r/d1/z new", "remove r/d1/z"),
        look("read r/d1/y", libc::SYS_openat, "\"0\"", "write r/d1/y 1", "write r/d1/y 0"),
        look("names r/d1/s", libc::SYS_getdents64, "n", "new r/d1/s/z", "remove r/d1/s/z"),
        look("read r/l/x", libc::SYS_openat, "\"0\"", "remove r/l; symlink d2 r/l", "remove r/l; symlink d1 r/l"),
        look("read r/d1/s/n", libc::SYS_openat, "\"n\"", "rename r/d1/s r/d1/t", "rename r/d1/t r/d1/s"),
    ];
    // Who may do what binds nobody who is root.
    if unsafe { libc::geteuid() } != 0 {
        // What the C library asks the kernel for `access`. Not every processor has that call.
        #[cfg(target_arch = "x86_64")]
        let may = libc::SYS_access;
        #[cfg(not(target_arch = "x86_64"))]
        let may = libc::SYS_faccessat;
        all.push(look("may r/d1/f", may, "ok", "chmod 444 r/d1/f", "chmod 644 r/d1/f"));
    }
    let is_over = std::sync::atomic::AtomicBool::new(false);
    let mut wrong = Vec::new();
    std::thread::scope(|scope| {
        scope.spawn(|| {
            pin(0);
            while !is_over.load(std::sync::atomic::Ordering::Relaxed) {
                std::hint::spin_loop();
            }
        });
        for flight in &all {
            let (mut met, mut tries, mut said) = (0, 0, BTreeSet::new());
            while met < 2 && tries < 200 {
                tries += 1;
                let end = cases.flight(&pin, flight);
                said.insert(end.saw[1].1.clone());
                if end.saw[1].1 != flight.alone {
                    met += 1;
                    if end.is_kept(0) {
                        wrong.push(format!("kept wrongly: {:?}: {:?}", end.saw, end.facts));
                    }
                }
            }
            println!("{}: {met} of {tries} looks saw what came after their answer: {said:?}", flight.look);
            if met == 0 || (tries > 2 && !said.contains(flight.alone)) {
                wrong.push(format!("shows nothing: {}: {said:?} in {tries} tries", flight.look));
            }
        }
        is_over.store(true, std::sync::atomic::Ordering::Relaxed);
    });
    assert!(wrong.is_empty(), "{wrong:#?}");
}

/// Numbers that look like chance and are the same each time.
struct Chance(u64);

impl Chance {
    fn of(&mut self, many: usize) -> usize {
        self.0 = self.0.wrapping_add(0x9e37_79b9_7f4a_7c15);
        let mut one = self.0;
        one = (one ^ (one >> 30)).wrapping_mul(0xbf58_476d_1ce4_e5b9);
        one = (one ^ (one >> 27)).wrapping_mul(0x94d0_49bb_1331_11eb);
        usize::try_from((one ^ (one >> 31)) % many as u64).expect("a small number")
    }

    fn one<'a>(&mut self, of: &[&'a str]) -> &'a str {
        of[self.of(of.len())]
    }
}

/// The places of one case, and from where a unit gets there.
struct Around<'a> {
    up: &'a str,
    places: [&'a str; 3],
}

impl Around<'_> {
    fn path(&self, chance: &mut Chance) -> String {
        let up = self.up;
        let dirs = ["d1", "d1", "l", "ll", "d2/../d1", "l/../d1", "/d1/.", "d1/s/.."];
        let place = chance.one(&self.places);
        match chance.of(24) {
            0 => format!("{up}/k"),
            1 => format!("{up}/{}", chance.one(&["l", "ll", "d2", "d2/z"])),
            2 => format!("/proc/self/cwd/{up}/{}/{place}", chance.one(&dirs)),
            _ => format!("{up}/{}/{place}", chance.one(&dirs)),
        }
    }

    fn order(&self, chance: &mut Chance) -> String {
        let (up, to) = (self.up, self.path(chance));
        match chance.of(36) {
            0..=5 => format!("stat {to}"),
            6..=7 => format!("lstat {to}"),
            8..=12 => format!("read {to}"),
            13 => format!("readlink {to}"),
            14 => ["cut", "get", "get"][chance.of(3)].to_owned(),
            15 => format!("list {up}/{}", chance.one(&["d1", "l", "d1/s", "l/s", "d1/t", "d2"])),
            16 => format!("may {to}"),
            17..=20 => format!("write {to} {}", chance.one(&["0", "1", "f", "n"])),
            21 => format!("append {to} 1"),
            22 => format!("{} {to}", chance.one(&["new", "open"])),
            23 => format!("hold {to}"),
            24 => format!("put {}", chance.one(&["0", "1", "f"])),
            25..=28 => format!("remove {to}"),
            29 => format!("rmdir {to}"),
            30 => format!("mkdir {to}"),
            31..=32 => format!("rename {to} {}", self.path(chance)),
            33 => format!("symlink {} {to}", chance.one(&["d1", "d2", "s", "x"])),
            34 => format!("link {to} {}", self.path(chance)),
            _ => format!("chmod {} {to}", chance.one(&["555", "755", "755"])),
        }
    }
}

/// A case by chance: both units look at the same few places and change them, by all kinds of names.
/// Takes orders out for as long as a unit is still kept wrongly. Where that hangs on who is first, not each run shows it.
fn smaller(cases: &mut Cases, mut orders: Vec<String>, mut end: End) -> (Vec<String>, End) {
    let mut at = 0;
    while at < orders.len() {
        let mut others = vec![Vec::new()];
        if let Some((one, other)) = orders[at].strip_prefix("both ").and_then(|both| both.split_once('|')) {
            others.extend([vec![format!("a {one}")], vec![format!("b {other}")]]);
            others.extend([
                vec![format!("a {one}"), format!("b {other}")],
                vec![format!("b {other}"), format!("a {one}")],
            ]);
        }
        let found = others.into_iter().find_map(|instead| {
            let less = [&orders[..at], &instead, &orders[at + 1..]].concat();
            let wrong = (0..3).find_map(|_| cases.case(&less, false).into_iter().find(End::is_wrong));
            wrong.map(|end| (less, end))
        });
        match found {
            Some((less, less_end)) => (orders, end, at) = (less, less_end, 0),
            None => at += 1,
        }
    }
    (orders, end)
}

fn by_chance(number: u64) -> Vec<String> {
    let mut chance = Chance(number);
    // A case has few places, so that the two meet there.
    let all = ["x", "y", "z", "f", "s", "s/n", "s/z", "t", "t/n"];
    let places = [chance.one(&all), chance.one(&all), chance.one(&["x", "z", "z"])];
    let mut orders: Vec<String> = Vec::new();
    let units = ["a", "b"].map(|unit| {
        let (dir, up) = [("", "r"), ("r/d2", ".."), ("r/l", ".."), ("r/d1/s", "../..")][chance.of(4)];
        if !dir.is_empty() {
            orders.push(format!("{unit} cd {dir}"));
        }
        Around { up, places }
    });
    for _ in 0..4 + chance.of(9) {
        orders.push(match chance.of(16) {
            0..=6 => format!("a {}", units[0].order(&mut chance)),
            7..=12 => format!("b {}", units[1].order(&mut chance)),
            // The clock of a file system is coarse, and so the recorder does something else with what is young.
            13 => "a sleep 25".to_owned(),
            _ => format!("both {}|{}", units[0].order(&mut chance), units[1].order(&mut chance)),
        });
    }
    // One of them can end before the other looks. This is drawn last, so a number gives the orders that it always gave.
    if chance.of(2) == 0 {
        let who = chance.one(&["a", "b", "b"]);
        orders.insert(1 + chance.of(orders.len()), format!("{who} end"));
    }
    orders
}

/// The search. It has to see both ends: units that are kept, and units that saw what the other one did.
#[test]
fn no_unit_of_a_pair_by_chance_is_kept_with_what_it_does_not_see_alone() {
    search(false);
}

/// The same with a client that answers for what was not there and for the files of the start.
#[test]
fn no_unit_of_a_pair_by_chance_is_kept_wrongly_by_what_its_client_answers_for() {
    search(true);
}

fn search(answers: bool) {
    if let Ok(orders) = std::env::var("PAIRS_ORDERS") {
        // For a look at one case, say with orders left out.
        let mut one = Cases::new(&format!("pairs-one-{answers}"));
        one.answers = answers;
        for (unit, end) in ["a", "b"].iter().zip(one.case(&lines(&orders), true)) {
            println!("unit {unit}: wrong {}, gaps {:?}\n{}", end.is_wrong(), end.gaps, end.text());
        }
        return;
    }
    let number = |name: &str| std::env::var(name).ok().map(|text| text.parse::<u64>().expect("a number"));
    let (from, many) = (number("PAIRS_FROM").unwrap_or(1), number("PAIRS").unwrap_or(400));
    let next = std::sync::atomic::AtomicU64::new(from);
    let threads = std::thread::available_parallelism().map_or(2, usize::from).clamp(2, 16);
    let search = |thread: usize| {
        let mut cases = Cases::new(&format!("pairs-chance-{answers}-{thread}"));
        cases.answers = answers;
        let (mut kept, mut met, mut wrong) = (0, 0, Vec::new());
        loop {
            let number = next.fetch_add(1, std::sync::atomic::Ordering::Relaxed);
            if number >= from + many || wrong.len() >= 3 {
                return (kept, met, wrong, cases.answered);
            }
            let mut orders = by_chance(number);
            if answers {
                let mut chance = Chance(!number);
                for who in ["a", "b"] {
                    orders.insert(chance.of(orders.len() + 1), format!("{who} ready"));
                }
            }
            for (unit, end) in ["a", "b"].iter().zip(cases.case(&orders, number % 8 == 0)) {
                kept += u64::from(end.is_kept(0) || !answers && end.is_kept(1));
                met += u64::from(number % 8 == 0 && end.alone[0].as_ref().is_some_and(|alone| *alone != end.saw));
                if end.is_wrong() {
                    let (orders, end) = smaller(&mut cases, orders.clone(), end);
                    let text =
                        format!("PAIRS_FROM={number} PAIRS=1, unit {unit}: {}\n{}", orders.join("; "), end.text());
                    println!("kept wrongly: {text}"); // also where nobody waits for the end
                    wrong.push(text);
                }
            }
        }
    };
    let found: Vec<(u64, u64, Vec<String>, usize)> = std::thread::scope(|scope| {
        let all: Vec<_> = (0..threads).map(|thread| scope.spawn(move || search(thread))).collect();
        all.into_iter().map(|one| one.join().expect("a thread of the search")).collect()
    });
    let (kept, met) = found.iter().fold((0, 0), |(kept, met), one| (kept + one.0, met + one.1));
    let wrong: Vec<Vec<&str>> =
        found.iter().flat_map(|(_, _, wrong, _)| wrong).map(|one| one.lines().collect()).collect();
    let own: usize = found.iter().map(|(.., own)| own).sum();
    println!("{many} pairs from {from}: {kept} of {} units kept; {met} of {} saw the other one", 2 * many, many / 4);
    println!("the client answered for {own} places");
    assert!(!answers || many < 100 || own as u64 > many / 10, "it answered for too little: {own}");
    assert!(wrong.is_empty(), "{} kept wrongly: {wrong:#?}", wrong.len());
    assert!(many < 100 || (kept > many / 10 && met > many / 40), "the search sees too little: {kept} kept, {met} met");
}

#[test]
fn the_files_of_a_case_are_put_back_as_they_were() {
    let scratch = Scratch::new("pairs-files");
    put_back(&scratch.at, &before());
    let first = files(&scratch.at);
    assert_eq!(first.len(), before().len());
    std::fs::write(scratch.at.join("r/d1/y"), "by its other name").expect("a file");
    assert_eq!(std::fs::read(scratch.at.join("r/l/x")).expect("a file"), b"by its other name");
    put_back(&scratch.at, &first);
    assert_eq!(std::fs::read(scratch.at.join("r/ll/x")).expect("a file"), b"0");
}
