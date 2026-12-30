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
use std::collections::BTreeMap;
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

    fn is_wrong(&self) -> bool {
        (0..2).any(|on| self.is_kept(on) && self.alone[on].as_ref().is_some_and(|alone| *alone != self.saw))
    }
}

fn pair() -> &'static str {
    env!("CARGO_BIN_EXE_pair")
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
        Ask::Variable(_) | Ask::Host(_) | Ask::Place(_) => None,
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

/// One recorder for many cases, each in a directory of its own.
struct Cases {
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
        Self { scratch, worker: None, free, lists: Lists::default(), many: 0 }
    }

    /// Does a case: each line is `a <order>`, `b <order>` or `both <order>|<order>`. Gives the end of both units.
    fn case(&mut self, orders: &[String], always: bool) -> [End; 2] {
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
        let first = before();
        put_back(root, &first);
        assert_eq!(worker.ask(&format!("in {}", root.to_str().expect("a text"))), "ok");
        let mut saw = [Saw::new(), Saw::new()];
        let mut ask = |line: &str| {
            let said = worker.ask(line);
            match line.split_once(' ').expect("whose order it is") {
                ("a", order) => saw[0].push((order.to_owned(), said)),
                ("b", order) => saw[1].push((order.to_owned(), said)),
                (_, orders) => {
                    let (orders, said) =
                        (orders.split_once('|').expect("two"), said.split_once('|').expect("two answers"));
                    saw[0].push((orders.0.to_owned(), said.0.to_owned()));
                    saw[1].push((orders.1.to_owned(), said.1.to_owned()));
                }
            }
        };
        let units = ["a", "b"].map(|unit| format!("{unit}{}", self.many));
        ask(&format!("a begin {}", units[0]));
        ask(&format!("b begin {}", units[1]));
        orders.iter().for_each(|line| ask(line));
        ask(&format!("a end {}", units[0]));
        ask(&format!("b end {}", units[1]));
        let seen = units.map(|unit| {
            let seen = worker.watched.seen(&unit, &[], &[]);
            (seen.gaps.clone(), self.lists.all(&seen))
        });
        let states = [first, files(root)];
        let mut both = seen.into_iter().zip(saw).map(|(seen, saw)| self.end_of(&name, &states, seen, saw, always));
        [both.next().expect("a"), both.next().expect("b")]
    }

    /// What became of a unit, by what it does alone.
    fn end_of(
        &mut self,
        case: &str,
        states: &[BTreeMap<PathBuf, What>; 2],
        (gaps, facts): (Vec<String>, Vec<Fact>),
        saw: Saw,
        always: bool,
    ) -> End {
        let root = &self.scratch.at.join("alone");
        let mut end = End { saw, gaps, facts, broken: [Vec::new(), Vec::new()], alone: [None, None] };
        for (on, state) in states.iter().enumerate() {
            put_back(root, state);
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
        "a remove r/l/f; b write r/d1/f f; a read r/d1/f",
        "a mkdir r/d2/m; a new r/d2/m/p; b rename r/d2/m r/d2/n; a stat r/d2/m/p; b rename r/d2/n r/d2/m; a remove r/d2/m/p; \
         a rmdir r/d2/m",
        "a symlink d2 r/o; b remove r/o; b symlink d1 r/o; a stat r/o/x; b remove r/o",
        "a mkdir r/d2/m; b new r/d2/m/p; a rename r/d2/m r/d2/n; a stat r/d2/n/p; a remove r/d2/n/p; a rmdir r/d2/n",
    ];
    let mut wrong = kept_wrongly(&mut cases, all.into_iter().map(str::to_owned));
    // Who may do what binds nobody who is root.
    if unsafe { libc::geteuid() } != 0 {
        let of_rights = "a chmod 400 r/d1/f; b chmod 644 r/l/f; a may r/d1/f";
        wrong.extend(kept_wrongly(&mut cases, std::iter::once(of_rights.to_owned())));
    }
    assert!(wrong.is_empty(), "{wrong:#?}");
}

/// Two units that share a place and do not disturb each other are both kept.
#[test]
fn units_that_find_what_they_left_are_kept() {
    let mut cases = Cases::new("pairs-kept");
    for orders in [
        "a stat r/d1/z; b stat r/l/z; a read r/ll/x; b read r/d1/x",
        "a new r/lock; a remove r/lock; b new r/lock; b remove r/lock; a new r/lock; a remove r/lock",
        "a write r/a mine; b write r/b mine; a read r/a; b read r/b; a remove r/a; b remove r/b",
        "a new r/l/a; b new r/d1/b; a stat r/d1/a; b stat r/ll/b; a remove r/d1/a; b remove r/d1/b",
        "a mkdir r/a; a new r/a/z; b mkdir r/b; b new r/b/z; a list r/a; a remove r/a/z; a rmdir r/a; b remove r/b/z; b rmdir r/b",
        "both stat r/d1/x|stat r/d1/x; both read r/l/x|read r/l/x; both list r/d1|list r/ll",
    ] {
        for (unit, end) in ["a", "b"].iter().zip(cases.case(&lines(orders), true)) {
            assert_eq!(end.alone[0].as_ref(), Some(&end.saw), "{unit} saw the other one: {orders:?}");
            assert!(end.is_kept(0), "{unit} is not kept: {orders:?}: {:?} {:?}", end.gaps, end.broken[0]);
        }
    }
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
            14..=15 => format!("list {up}/{}", chance.one(&["d1", "l", "d1/s", "l/s", "d1/t", "d2"])),
            16 => format!("may {to}"),
            17..=20 => format!("write {to} {}", chance.one(&["0", "1", "f", "n"])),
            21 => format!("append {to} 1"),
            22 => format!("new {to}"),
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
    orders
}

/// The search. It has to see both ends: units that are kept, and units that saw what the other one did.
#[test]
fn no_unit_of_a_pair_by_chance_is_kept_with_what_it_does_not_see_alone() {
    let number = |name: &str| std::env::var(name).ok().map(|text| text.parse::<u64>().expect("a number"));
    let (from, many) = (number("PAIRS_FROM").unwrap_or(1), number("PAIRS").unwrap_or(400));
    let next = std::sync::atomic::AtomicU64::new(from);
    let threads = std::thread::available_parallelism().map_or(2, usize::from).clamp(2, 16);
    let search = |thread: usize| {
        let mut cases = Cases::new(&format!("pairs-chance-{thread}"));
        let (mut kept, mut met, mut wrong) = (0, 0, Vec::new());
        loop {
            let number = next.fetch_add(1, std::sync::atomic::Ordering::Relaxed);
            if number >= from + many || wrong.len() >= 3 {
                return (kept, met, wrong);
            }
            let orders = by_chance(number);
            for (unit, end) in ["a", "b"].iter().zip(cases.case(&orders, number % 8 == 0)) {
                kept += u64::from(end.is_kept(0) || end.is_kept(1));
                met += u64::from(number % 8 == 0 && end.alone[0].as_ref().is_some_and(|alone| *alone != end.saw));
                if end.is_wrong() {
                    wrong.push(format!("PAIRS_FROM={number} PAIRS=1, unit {unit}: {orders:#?}\n{end:#?}"));
                }
            }
        }
    };
    let found: Vec<(u64, u64, Vec<String>)> = std::thread::scope(|scope| {
        let all: Vec<_> = (0..threads).map(|thread| scope.spawn(move || search(thread))).collect();
        all.into_iter().map(|one| one.join().expect("a thread of the search")).collect()
    });
    let (kept, met) = found.iter().fold((0, 0), |(kept, met), one| (kept + one.0, met + one.1));
    let wrong: Vec<&String> = found.iter().flat_map(|(_, _, wrong)| wrong).collect();
    println!("{many} pairs from {from}: {kept} of {} units kept; {met} of {} saw the other one", 2 * many, many / 4);
    assert!(wrong.is_empty(), "{} kept wrongly, the first: {}", wrong.len(), wrong[0]);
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
