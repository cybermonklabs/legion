//! A random search for a keep that a run from nothing would give otherwise (INFRA-9656): whatever the engine keeps is what
//! running it now would give.
//!
//! The plug-in is `loadgen-plugin` (`tests/programs/loadgen.rs`). The param of each unit comes from kinds of things that a
//! load can read. Each answer of the plug-in rests on the load, except those of a `free` unit, which rest on what they
//! read. A sequence of random steps edits the project, undoes edits, makes and removes files, changes the options of the
//! client, and runs the engine: some units or all, `status`, `--force`, a run that fails, a run that is killed, a run
//! during which somebody edits, and a run whose plug-in says nothing when it starts anew. After each run that ended:
//! - The same project is built from nothing in a new directory with an empty store, until it settles, and each unit that
//!   the run kept, or that `status` says holds, has to have the same outputs there, the param of the unit among them.
//!   One thing is allowed, and counted: the unit reads, itself or through others, the output of a unit that nobody who
//!   reads it needs, and the run did not bring that one up to date, as nobody asked for it. That output is an old one,
//!   which the build from nothing makes anew: there the unit has to have what running it now gives instead. In a run of
//!   all units nothing is allowed.
//! - A unit that wrote to `gen` once and does not any more has left its file there. In some sequences each unit that
//!   needs it reads that file ([`words`]), and may not be kept with it: a run from nothing would not find it. It runs in each
//!   run while the file is there.
//! - A unit that the run kept without the plug-in being asked its param in that run was kept on a layer. Where its param
//!   rests on the load, that is a wrong keep: no layer that rests on the load is kept for another run. A unit that another
//!   makes, whose maker was free in an earlier state, is left to the comparison: its param is its line of `map.txt` whether
//!   its maker is free or not.
//! - Where the load did not hold (`load: nothing that rests on it is kept`), each unit whose param rests on the load ran.
//! - A unit that ran has to have what running it now gives (`loadgen-plugin expect`), where what it read cannot have
//!   changed after it read it: the output of a unit that it needs, read when it ran, or an output that is the same since
//!   before the run (since the first pass, where the load did not hold).
//! - A unit that ran on an early read, and differs from the build from nothing, has to run in the next run that settles
//!   it, or be kept there with another output. So does a free unit kept on an answer that read the output of a unit that
//!   it does not need, where that unit wrote it anew in the run after the answer: nothing orders the two.
//! - Standard output names each unit once, and a unit that the plug-in ran is reported as run. A plug-in that starts
//!   anew finds nothing of its old process in its temporary directory.
//! - The run right after a `status` does what it said: a unit that holds is kept, one that restores is restored, one that
//!   runs runs, and one that fails fails. A unit that waits, or that is unknown, may end in any way; they are counted.
//!   With `LOAD_SEARCH_PLANT` set, an input of a unit that holds is edited between the two, and that has to be found.
//! - Right after a run in which nothing failed and nobody else changed anything, a `status` calls no unit stale, and a
//!   second run runs nothing: it keeps each unit. A unit may only by name: one whose param is another text in each load,
//!   or that reads, at any depth, what such a unit makes ([`State::always_runs`]), or one that reads a file that was left
//!   ([`Search::reads_what_was_left`]). Where a second run runs units and a
//!   third runs none of them, they ran once more; that is allowed only for two units that each read what the other
//!   makes, which are named and counted. With `LOAD_SEARCH_PLANT_SETTLED` set to `status`, the output of one unit is
//!   edited before that status, and with `run` the plug-in gives the param of one unit otherwise once in that second
//!   run: each has to be found.
//!
//! A unit whose param is another text in each load is never kept. The search prints how often it did each thing.
#![cfg(all(target_os = "linux", target_arch = "x86_64"))]
#![allow(missing_docs)]

mod common;

use std::cell::Cell;
use std::collections::{BTreeMap, BTreeSet};
use std::fs::{self, File};
use std::io::Read;
use std::path::{Path, PathBuf};
use std::process::{Child, Command, Stdio};
use std::str::FromStr;
use std::sync::Mutex;
use std::sync::atomic::{AtomicBool, AtomicU64, AtomicUsize, Ordering};
use std::sync::mpsc;
use std::time::{Duration, Instant};

/// The names of files of a kind, as `opt/<name>.txt`.
const NAMES: [&str; 2] = ["a", "b"];
const DIRS: [&str; 2] = ["d0", "d1"];
const ENTRIES: [&str; 3] = ["x", "y", "z"];
/// The items of the unit that makes others.
const ITEMS: [&str; 3] = ["i", "j", "k"];
/// The values of the variable `V`, and the files that `varfile` reads for them, `vars/v-.txt` where it has none.
const VALUES: [&str; 3] = ["a", "b", ""];
/// What the client hands in `state/hidden.txt`, which the load leaves out, and the files that `hidfile` reads for them.
const HIDDEN: [&str; 3] = ["h0", "h1", "h2"];
/// The most units in a project.
const MOST: usize = 5;
/// What the engine says where a run can't bring a result up to date that rests on what the load read ([`State`]).
const TOO_EARLY: &str = "anew after the load of the project had read it. Run again: this run may have used the old one";
/// How long a run of the engine may take.
const DEADLINE: Duration = Duration::from_secs(180);
/// How many runs of the engine did not end within [`DEADLINE`] in this test process. Each is a fault of its sequence too.
static NO_END: AtomicUsize = AtomicUsize::new(0);

/// The kinds of step, and how often each comes.
const KINDS: [(&str, usize); 12] = [
    ("run all", 3),
    ("run some", 5),
    ("edit", 6),
    ("undo", 1),
    ("made or removed", 2),
    ("option", 4),
    ("status", 2),
    ("force", 1),
    ("fails", 1),
    ("killed", 1),
    ("edited during a run", 1),
    ("mute at a second start", 1),
];

struct Random(u64);

impl Random {
    fn below(&mut self, limit: usize) -> usize {
        self.0 = self.0.wrapping_mul(6_364_136_223_846_793_005).wrapping_add(1_442_695_040_888_963_407);
        (self.0 >> 33) as usize % limit
    }

    fn pick<'a>(&mut self, all: &[&'a str]) -> &'a str {
        all[self.below(all.len())]
    }

    fn kind(&mut self) -> usize {
        let mut at = self.below(KINDS.iter().map(|(_, weight)| weight).sum());
        for (kind, (_, weight)) in KINDS.iter().enumerate() {
            if at < *weight {
                return kind;
            }
            at -= weight;
        }
        unreachable!("the weights add up")
    }
}

/// A unit of `pipeline.txt`: its param and its words ([`loadgen.rs`]).
#[derive(Clone, PartialEq)]
struct Spec {
    param: String,
    words: Vec<String>,
}

thread_local! {
    /// Whether no unit of the sequence of this thread says where it writes ([`replay`]).
    static NONE_SAYS: Cell<bool> = const { Cell::new(false) };
    /// Whether units of the sequence of this thread stop writing to `gen` now and then, and each that needs others reads what is
    /// there of them ([`Seed`]).
    static LEAVES: Cell<bool> = const { Cell::new(false) };
}

/// The words of a unit: the sources of its param, what it needs, and whether it fails, writes to `gen`, makes others, or
/// answers without the load. Each unit with an odd number says where it writes, so that a unit that reads there waits for
/// it while it has no result (`says`); the others say nothing, as a plug-in may.
fn words(random: &mut Random, number: usize, maker: bool) -> Vec<String> {
    let (mut words, mut needs) = (Vec::new(), BTreeSet::new());
    if number > 0 && random.below(2) == 0 {
        needs.insert(random.below(number));
    }
    for _ in 0..1 + random.below(3) {
        let name = random.pick(&NAMES);
        let source = match random.below(18) {
            2 => format!("opt:{name}"),
            3 => format!("dir:{}", random.pick(&DIRS)),
            4 => "var".to_owned(),
            5 => "varfile".to_owned(),
            6 => "hid".to_owned(),
            15 => "hidfile".to_owned(),
            7 => format!("stdin:{}:{name}", random.pick(&["file", "pipe"])),
            8 => format!("child:{name}"),
            9 => format!("cache:{name}"),
            // An answer that differs in each load: the check of the load never holds, which tests the bound of passes.
            10 if random.below(2) == 0 => "rand".to_owned(),
            // The output of another unit, which that unit may write anew in the run: needed or decided beside it.
            11 | 12 | 16 | 17 if number > 0 => {
                let of = random.below(number);
                if random.below(2) == 0 {
                    needs.insert(of);
                }
                words.push(format!("{}:out:u{of}", random.pick(&["e", "q"])));
                continue;
            }
            13 | 14 if number > 0 => {
                needs.insert(random.below(number));
                words.push("q:gen".to_owned());
                continue;
            }
            _ => "lazy".to_owned(),
        };
        words.push(format!("{}:{source}", random.pick(&["e", "q"])));
    }
    words.extend(needs.iter().map(|need| format!("needs:u{need}")));
    if random.below(4) == 0 {
        words.push("fails".to_owned());
    }
    // An answer that rests on the load only through another answer.
    if random.below(3) == 0 {
        words.push("via".to_owned());
    }
    // Answers that do not rest on the load: `status` can say that the unit holds, and their layers are kept.
    if random.below(4) == 0 {
        words.push("free".to_owned());
    }
    if random.below(3) == 0 {
        words.push("writes".to_owned());
    }
    if maker {
        words.push("makes".to_owned());
    }
    // Not drawn, so that each seed makes the same steps as before.
    if number % 2 == 1 && !NONE_SAYS.with(Cell::get) {
        words.push("says".to_owned());
    }
    // Nor is this. An answer that rests on the load names no file, so only that of a `free` unit says that it read there.
    if LEAVES.with(Cell::get) && !needs.is_empty() {
        if !words.iter().any(|word| word == "free") {
            words.push("free".to_owned());
        }
        words.extend(needs.iter().map(|need| format!("q:left:u{need}")));
    }
    words
}

/// The items of the unit that makes others, as `map.txt` has them.
fn map(random: &mut Random) -> String {
    let mut items = String::new();
    for item in ITEMS {
        if random.below(3) > 0 {
            items += &format!("{item}=m{}\n", random.below(3));
        }
    }
    items
}

/// What the load reads at its start and uses for nothing, as `looks.txt` has it.
fn looks(random: &mut Random) -> String {
    let all = ["gen", "cache", "out", "out/u0.txt"];
    all.iter().filter(|_| random.below(3) == 0).map(|path| format!("{path}\n")).collect()
}

/// A project, and the options of the client.
#[derive(Clone, PartialEq)]
struct State {
    units: Vec<Spec>,
    /// Each file that the test writes, beside `pipeline.txt` and `state/hidden.txt`.
    files: BTreeMap<String, String>,
    /// The directories of `dirs` that are there.
    dirs: BTreeSet<&'static str>,
    /// The variable `V`.
    variable: Option<&'static str>,
    /// What the client hands at `state/hidden.txt`, which the load leaves out.
    hidden: String,
    /// Which variables the plug-in gets beside `PATH`: all, `V`, or `W`.
    give: usize,
    /// Whether the client accepts `host: uname`.
    accept: bool,
    /// Whether loadgen names its load program (`--load`).
    load: bool,
}

/// Each file that a [`State`] may have.
fn paths() -> Vec<String> {
    let mut all: Vec<String> = ["map.txt", "leaves.txt", "looks.txt", "hold.txt"].map(str::to_owned).into();
    for unit in 0..MOST {
        all.extend([format!("in/u{unit}.txt"), format!("params/u{unit}.txt"), format!("fail/u{unit}")]);
        all.extend(ITEMS.map(|item| format!("in/u{unit}.{item}.txt")));
    }
    all.extend(ITEMS.map(|item| format!("fail/{item}")));
    for name in NAMES {
        all.extend(["opt", "stdin", "child", "code"].map(|kind| format!("{kind}/{name}.txt")));
    }
    all.extend(VALUES.map(|value| format!("vars/v-{value}.txt")));
    all.extend(HIDDEN.map(|hidden| format!("vars/{hidden}.txt")));
    for dir in DIRS {
        all.extend(ENTRIES.map(|entry| format!("dirs/{dir}/{entry}")));
    }
    all
}

impl State {
    fn new(random: &mut Random) -> Self {
        let count = 2 + random.below(MOST - 1);
        let maker = (random.below(2) == 0).then(|| random.below(count));
        let spec = |number| Spec {
            param: format!("p{}", random.below(3)),
            words: words(random, number, maker == Some(number)),
        };
        let units: Vec<Spec> = (0..count).map(spec).collect();
        let mut files = BTreeMap::new();
        for unit in 0..count {
            files.insert(format!("in/u{unit}.txt"), "in".to_owned());
            // A unit whose input is not there has a record that is not used: nobody can tell if it changed while it ran.
            if maker == Some(unit) {
                files.extend(ITEMS.map(|item| (format!("in/u{unit}.{item}.txt"), "in".to_owned())));
            }
            if random.below(2) == 0 {
                files.insert(format!("params/u{unit}.txt"), format!("l{}", random.below(3)));
            }
        }
        for name in NAMES {
            for kind in ["opt", "stdin", "child", "code"] {
                if kind != "opt" || random.below(2) == 0 {
                    files.insert(format!("{kind}/{name}.txt"), format!("{kind}{}", random.below(3)));
                }
            }
        }
        for value in VALUES {
            files.insert(format!("vars/v-{value}.txt"), format!("v{value}{}", random.below(3)));
        }
        for hidden in HIDDEN {
            files.insert(format!("vars/{hidden}.txt"), format!("{hidden}-{}", random.below(3)));
        }
        let mut dirs = BTreeSet::new();
        for dir in DIRS {
            if random.below(3) > 0 {
                dirs.insert(dir);
                for entry in ENTRIES.iter().filter(|_| random.below(2) == 0) {
                    files.insert(format!("dirs/{dir}/{entry}"), String::new());
                }
            }
        }
        if maker.is_some() {
            files.insert("map.txt".to_owned(), map(random));
        }
        files.insert("leaves.txt".to_owned(), random.pick(&["", "cache\n"]).to_owned());
        files.insert("looks.txt".to_owned(), looks(random));
        let variable = [None, Some("a"), Some("b")][random.below(3)];
        // A plug-in that keeps a worker, a lock and a temporary directory from its start.
        if random.below(4) == 0 {
            files.insert("hold.txt".to_owned(), String::new());
        }
        State { units, files, dirs, variable, hidden: "h0".to_owned(), give: 0, accept: false, load: true }
    }

    /// Puts the circle into the project that the search met by chance at seed 175, where no run from nothing ended from the
    /// commit that brought `Today::unlayered` on: u2 and u3 list `gen`, and u4 needs u2, reads its output and writes in `gen`
    /// without saying so. u3 and u4 run side by side, and each changes what the other looks at. u0 and u1 stay as they are.
    fn shape(&mut self) {
        let says = |number: usize, words: &[&str]| {
            let mut words: Vec<String> = words.iter().map(|word| (*word).to_owned()).collect();
            if number % 2 == 1 && !NONE_SAYS.with(Cell::get) {
                words.push("says".to_owned());
            }
            words
        };
        self.units.truncate(2);
        self.units.extend([
            Spec { param: "p1".to_owned(), words: says(2, &["q:gen", "needs:u1", "free"]) },
            Spec { param: "p0".to_owned(), words: says(3, &["e:lazy", "e:var", "q:gen", "needs:u1", "needs:u2"]) },
            Spec { param: "p0".to_owned(), words: says(4, &["q:out:u2", "e:hidfile", "needs:u2", "writes"]) },
        ]);
        for unit in 2..5 {
            self.files.insert(format!("in/u{unit}.txt"), "in".to_owned());
        }
    }

    fn pipeline(&self) -> String {
        let line = |(number, unit): (usize, &Spec)| format!("u{number}={};{}\n", unit.param, unit.words.join(";"));
        self.units.iter().enumerate().map(line).collect()
    }

    fn spec(&self, unit: &str) -> Option<&Spec> {
        self.units.get(unit.strip_prefix('u')?.parse::<usize>().ok()?)
    }

    fn has(&self, unit: &str, word: &str) -> bool {
        self.spec(unit).is_some_and(|spec| spec.words.iter().any(|one| one == word))
    }

    /// Whether the param of the unit is another text in each load.
    fn is_random(&self, unit: &str) -> bool {
        self.spec(unit).is_some_and(|spec| spec.words.iter().any(|word| word.ends_with(":rand")))
    }

    /// Whether a unit runs in each run by its use: its param is another text in each load, or it needs or reads, at any
    /// depth, a unit whose param is. A unit that another makes goes with its maker.
    fn always_runs(&self, unit: &str) -> bool {
        let (mut todo, mut seen) = (vec![unit.split('.').next().unwrap_or(unit).to_owned()], BTreeSet::new());
        while let Some(name) = todo.pop() {
            let Some(spec) = self.spec(&name).filter(|_| seen.insert(name.clone())) else { continue };
            if spec.words.iter().any(|word| word.ends_with(":rand")) {
                return true;
            }
            let read = |word: &String| word.split_once(":out:").map(|(_, of)| of.to_owned());
            let needs = spec.words.iter().filter_map(|word| word.strip_prefix("needs:").map(str::to_owned));
            todo.extend(needs.chain(spec.words.iter().filter_map(read)));
        }
        false
    }

    /// Whether this unit reads the second output of a unit that does not write it any more, while the file is there, or lists its
    /// directory: it runs in each run until somebody deletes that.
    fn reads_what_was_left(&self, root: &Path, unit: &str) -> bool {
        let is_left = |of: &str| !self.has(of, "writes") && root.join(format!("gen/{of}.txt")).exists();
        let is_one = |word: &String| match word.split_once(":left:") {
            Some((_, of)) => is_left(of),
            None => word.ends_with(":gen") && (0..self.units.len()).any(|of| is_left(&format!("u{of}"))),
        };
        self.is_free(unit) && self.spec(unit).is_some_and(|spec| spec.words.iter().any(is_one))
    }

    /// Whether a unit reads the output of another, at the load or when the question comes.
    fn reads_output(&self, unit: &str, of: &str) -> bool {
        self.spec(unit).is_some_and(|spec| spec.words.iter().any(|word| word.ends_with(&format!(":out:{of}"))))
    }

    /// Whether each of these units reads the output of another of them, and is read by one: none settles before the
    /// others, and one more run is allowed.
    fn read_each_other(&self, units: &[String]) -> bool {
        let reads = |one: &str, other: &str| {
            self.spec(one).is_some_and(|spec| spec.words.iter().any(|word| word.ends_with(&format!(":out:{other}"))))
        };
        units.len() > 1
            && units
                .iter()
                .all(|one| units.iter().any(|other| reads(one, other)) && units.iter().any(|other| reads(other, one)))
    }

    /// Whether a unit gives another output each time that it runs, or can, as it reads one that does.
    fn makes_another_thing_each_time(&self) -> bool {
        (0..self.units.len()).any(|unit| self.is_random(&format!("u{unit}")))
    }

    /// Whether no answer about the unit rests on the load: it says `free`, or the unit that makes it does.
    fn is_free(&self, unit: &str) -> bool {
        self.has(unit.split('.').next().unwrap_or(unit), "free")
    }

    /// The units whose output this one reads, itself or through what it needs or reads, and that the one who reads there does
    /// not need. A run that is not asked for them does not bring them up to date: running the reader now reads their outputs
    /// as they are, and a build from nothing makes them anew first.
    fn reads_unneeded(&self, unit: &str) -> BTreeSet<String> {
        let (mut todo, mut seen) = (vec![unit.split('.').next().unwrap_or(unit).to_owned()], BTreeSet::new());
        let mut unneeded = BTreeSet::new();
        while let Some(name) = todo.pop() {
            let Some(spec) = self.spec(&name).filter(|_| seen.insert(name.clone())) else { continue };
            let needs: Vec<&str> = spec.words.iter().filter_map(|word| word.strip_prefix("needs:")).collect();
            let reads: Vec<&str> = spec.words.iter().filter_map(|word| Some(word.split_once(":out:")?.1)).collect();
            unneeded.extend(reads.iter().filter(|of| !needs.contains(of)).map(|of| (*of).to_owned()));
            todo.extend(needs.into_iter().chain(reads).map(str::to_owned));
        }
        unneeded
    }

    /// What each unit of the project at this root writes if it runs now (`loadgen-plugin expect`), with the variables
    /// that the plug-in gets, as [`Search::outputs`] gives it.
    fn expect(&self, root: &Path) -> Result<BTreeMap<String, String>, String> {
        let mut expect = common::program(env!("CARGO_BIN_EXE_loadgen-plugin"));
        expect.arg("expect").current_dir(root);
        expect.envs(self.variable.filter(|_| self.give != 2).map(|value| ("V", value)));
        let done = expect.output().map_err(|error| format!("loadgen-plugin expect: {error}"))?;
        let all: BTreeMap<String, (String, Option<String>)> = serde_json::from_slice(&done.stdout)
            .map_err(|error| format!("loadgen-plugin expect: {error}: {}", String::from_utf8_lossy(&done.stderr)))?;
        let with_gen = |(unit, (out, generated)): (String, (String, Option<String>))| {
            let generated = generated.map_or(String::new(), |generated| format!("\n(gen) {generated}"));
            (unit, masked(&(out + &generated)))
        };
        Ok(all.into_iter().map(with_gen).collect())
    }

    /// The unit that makes others.
    fn maker(&self) -> Option<usize> {
        self.units.iter().position(|unit| unit.words.iter().any(|word| word == "makes"))
    }

    /// Makes the files of the project what they should be, and touches no other.
    fn put(&self, root: &Path) {
        for path in paths().iter().filter(|path| !self.files.contains_key(*path)) {
            let _ = fs::remove_file(root.join(path));
        }
        for dir in DIRS.iter().filter(|dir| !self.dirs.contains(*dir)) {
            let _ = fs::remove_dir_all(root.join("dirs").join(dir));
        }
        let fixed =
            [("pipeline.txt".to_owned(), self.pipeline()), ("state/hidden.txt".to_owned(), self.hidden.clone())];
        for (path, text) in self.files.clone().into_iter().chain(fixed) {
            let path = root.join(path);
            if fs::read_to_string(&path).ok().as_ref() != Some(&text) {
                fs::create_dir_all(path.parent().unwrap()).unwrap();
                fs::write(&path, text).unwrap();
            }
        }
        for dir in &self.dirs {
            fs::create_dir_all(root.join("dirs").join(dir)).unwrap();
        }
    }

    /// The engine for this project and these options.
    fn command(&self, root: &Path, store: &Path, verb: &str, words: &[String], jobs: usize) -> Command {
        let mut engine = common::engine_program();
        engine.arg(verb).arg("--store").arg(store).arg("--root").arg(root);
        engine.args(["--maker", "loadgen=1", "--jobs", &jobs.to_string()]);
        for name in [&[][..], &["V"], &["W"]][self.give] {
            engine.args(["--give", name]);
        }
        if self.accept {
            engine.args(["--accept", "host: uname"]);
        }
        engine.args(words).arg("--").arg(env!("CARGO_BIN_EXE_loadgen-plugin"));
        if self.load {
            engine.arg("--load");
        }
        engine.env("INCREMENTAL_PROFILE", "1").env("W", "w");
        // A plug-in that keeps a temporary directory keeps it here, or under `state/tmp` where it gets no `TMPDIR`.
        let temporary = root.with_file_name("tmp");
        let _ = fs::create_dir_all(&temporary);
        engine.env("TMPDIR", temporary);
        engine.envs(self.variable.map(|value| ("V", value)));
        engine
    }
}

/// The text of a file, or `-` where none is.
fn text(path: &Path) -> String {
    fs::read_to_string(path).unwrap_or_else(|_| "-".to_owned())
}

/// The text with each answer that is another one in each load made the same.
fn masked(text: &str) -> String {
    let mut out = String::new();
    let mut rest = text;
    while let Some(at) = rest.find("<rand ") {
        out.push_str(&rest[..at]);
        out.push_str("<rand>");
        rest = rest[at..].find('>').map_or("", |end| &rest[at + end + 1..]);
    }
    out + rest
}

/// The unit that a line of standard output is about, where it is about one.
fn unit_of(line: &str) -> Option<String> {
    ends(line).into_keys().next()
}

/// How each unit ended, or what `status` says of it, by the first word of its line.
fn ends(printed: &str) -> BTreeMap<String, String> {
    let line = |line: &str| {
        let (word, rest) = (line.get(..10)?.trim(), line.get(10..)?);
        let unit = rest.split([':', ' ']).next().filter(|unit| !unit.is_empty())?;
        (!word.is_empty() && word != "units").then(|| (unit.to_owned(), word.to_owned()))
    };
    printed.lines().filter_map(line).collect()
}

fn spawn(mut command: Command) -> Child {
    command.stdin(Stdio::null()).stdout(Stdio::piped()).stderr(Stdio::piped()).spawn().unwrap()
}

/// Waits for the engine, for [`DEADLINE`] at most, and gives its exit code, standard output and standard error.
fn finish(mut child: Child) -> (Option<i32>, String, String) {
    let read = |mut from: Box<dyn Read + Send>| {
        let (send, receive) = mpsc::channel();
        std::thread::spawn(move || {
            let mut all = String::new();
            let _ = from.read_to_string(&mut all);
            let _ = send.send(all);
        });
        receive
    };
    let (out, errors) = (read(Box::new(child.stdout.take().unwrap())), read(Box::new(child.stderr.take().unwrap())));
    let began = Instant::now();
    let code = loop {
        if let Some(status) = child.try_wait().unwrap() {
            break status.code();
        }
        if began.elapsed() > DEADLINE {
            NO_END.fetch_add(1, Ordering::Relaxed);
            let dump = dump(child.id());
            let _ = child.kill();
            let _ = child.wait();
            let got =
                |receive: mpsc::Receiver<String>| receive.recv_timeout(Duration::from_secs(60)).unwrap_or_default();
            let errors = got(errors) + "\nTHE ENGINE DID NOT END IN TIME\n" + &dump;
            return (None, got(out), errors);
        }
        std::thread::sleep(Duration::from_millis(5));
    };
    let got = |receive: mpsc::Receiver<String>| receive.recv_timeout(Duration::from_secs(60)).unwrap_or_default();
    let errors = got(errors) + if began.elapsed() > DEADLINE { "\nTHE ENGINE DID NOT END IN TIME" } else { "" };
    (code, got(out), errors)
}

/// What each process of a run that did not end does: the engine, what it started, and each process whose directory is in
/// the root of the run. Twice, two seconds apart, so that processor time that grows shows a loop. Then the stacks of the
/// threads of the engine, where a debugger is there.
fn dump(engine: u32) -> String {
    use std::fmt::Write;
    let stat = |at: &str| {
        let text = fs::read_to_string(format!("{at}/stat")).unwrap_or_default();
        let (head, rest) = text.rsplit_once(')').unwrap_or(("", ""));
        let comm = head.split_once('(').map_or("", |(_, comm)| comm).to_owned();
        (comm, rest.split_whitespace().map(str::to_owned).collect::<Vec<_>>())
    };
    let command = |no: u32| {
        let words = fs::read(format!("/proc/{no}/cmdline")).unwrap_or_default();
        String::from_utf8_lossy(&words).replace('\0', " ")
    };
    let line = command(engine);
    let root = line.split_once("--root ").and_then(|(_, rest)| rest.split(' ').next()).unwrap_or("").to_owned();
    let mut text = format!(
        "THE PROCESSES (ptrace_scope {}):\n",
        fs::read_to_string("/proc/sys/kernel/yama/ptrace_scope").unwrap_or_default().trim()
    );
    for round in 0..2 {
        if round == 1 {
            std::thread::sleep(Duration::from_secs(2));
        }
        let all: Vec<(u32, u32)> = fs::read_dir("/proc")
            .into_iter()
            .flatten()
            .filter_map(|entry| {
                let no: u32 = entry.ok()?.file_name().to_str()?.parse().ok()?;
                Some((no, stat(&format!("/proc/{no}")).1.get(1)?.parse().ok()?))
            })
            .collect();
        let mut family = vec![engine];
        let mut next = 0;
        while next < family.len() {
            let parent = family[next];
            family.extend(all.iter().filter(|(_, of)| *of == parent).map(|(no, _)| *no));
            next += 1;
        }
        for (no, _) in &all {
            let cwd = fs::read_link(format!("/proc/{no}/cwd")).unwrap_or_default();
            if !root.is_empty() && cwd.starts_with(&root) && !family.contains(no) {
                family.push(*no);
            }
        }
        for no in family {
            let _ =
                writeln!(text, "round {round}, process {no}: {}", command(no).chars().take(240).collect::<String>());
            let mut tasks: Vec<String> = fs::read_dir(format!("/proc/{no}/task"))
                .into_iter()
                .flatten()
                .filter_map(|entry| Some(entry.ok()?.file_name().to_str()?.to_owned()))
                .collect();
            tasks.sort();
            for task in tasks {
                let at = format!("/proc/{no}/task/{task}");
                let (comm, fields) = stat(&at);
                let field = |index: usize| fields.get(index).map_or("-", String::as_str);
                let wchan = fs::read_to_string(format!("{at}/wchan")).unwrap_or_default();
                let call = fs::read_to_string(format!("{at}/syscall")).unwrap_or_default();
                let call: Vec<&str> = call.split_whitespace().take(2).collect();
                let _ = writeln!(
                    text,
                    "  thread {task} {comm}: state {} utime {} stime {} wchan {} syscall {}",
                    field(0),
                    field(11),
                    field(12),
                    wchan.trim(),
                    call.join(" ")
                );
            }
        }
    }
    for tool in [&["gdb", "-batch", "-ex", "thread apply all bt", "-p"][..], &["eu-stack", "-p"]] {
        match Command::new(tool[0]).args(&tool[1..]).arg(engine.to_string()).output() {
            Ok(out) => {
                let said = String::from_utf8_lossy(&out.stdout) + String::from_utf8_lossy(&out.stderr);
                let _ = writeln!(text, "{}:\n{said}", tool[0]);
            }
            Err(error) => {
                let _ = writeln!(text, "{}: {error}", tool[0]);
            }
        }
    }
    text
}

/// Waits until the plug-in and the load program of a run ended: each holds a shared lock on `state/alive.lock`.
fn wait_for_programs(root: &Path) -> Result<(), String> {
    let Ok(lock) = File::options().append(true).open(root.join("state/alive.lock")) else { return Ok(()) };
    let began = Instant::now();
    loop {
        match lock.try_lock() {
            Ok(()) => return lock.unlock().map_err(|error| error.to_string()),
            Err(_) if began.elapsed() < Duration::from_secs(60) => std::thread::sleep(Duration::from_millis(10)),
            Err(error) => return Err(format!("the plug-in or the load program did not end: {error}")),
        }
    }
}

/// What a run of the engine said and did.
struct Said {
    code: Option<i32>,
    /// How each unit ended, or what `status` says of it.
    units: BTreeMap<String, String>,
    /// The line that standard output has of each unit.
    lines: BTreeMap<String, String>,
    errors: String,
    /// The units whose param the plug-in itself was asked in this run.
    asked: BTreeSet<String>,
    /// The units that the plug-in ran in this run, in any pass.
    ran: BTreeSet<String>,
    /// What each run of a unit in this run wrote to its output, in hexadecimal (`-` where it failed), in the order of the
    /// runs.
    wrote: BTreeMap<String, Vec<String>>,
    /// What each start of the plug-in in this run found in its temporary directory: `-` where it keeps none.
    starts: Vec<String>,
    /// What the output of each unit held before the run, in hexadecimal.
    before: BTreeMap<String, String>,
    /// Whether the load did not hold after the first pass, so that the units were decided again.
    second: bool,
    /// The units that standard output names more than once.
    twice: Vec<String>,
    /// For each unit that a status says waits, the unit that it waits for.
    needs: BTreeMap<String, String>,
    /// The units of which the run said that the next run starts them, or puts back what an earlier run made: each ran in
    /// this run, and something that it read is another one now ([`later_of`]).
    later: BTreeSet<String>,
}

/// What the engine does with the outputs that a check compares.
#[derive(Clone, Copy, PartialEq)]
enum Check {
    /// A run with the plug-in: each unit that ended well.
    Run,
    /// `status`: each unit that holds, with what lies there now.
    Status,
}

/// A unit that ran on an early read: its output differed from the build from nothing after the run of a step.
struct Early {
    step: usize,
    /// Its output then.
    old: String,
    /// Its output from nothing then.
    right: Option<String>,
    /// The project then.
    state: State,
}

/// How often the search did each thing.
#[derive(Default)]
struct Counts {
    sequences: usize,
    steps: [usize; KINDS.len()],
    /// Runs of the engine with the plug-in, killed ones among them.
    runs: usize,
    statuses: usize,
    /// Builds from nothing in another directory, and the runs that they took until they settled.
    checks: usize,
    fresh_runs: usize,
    /// Units kept where the plug-in was asked their param anew in the run and gave the same, and whose param rests on the
    /// load: on the load's answer.
    kept_on_the_answer: usize,
    /// Units kept where the plug-in was not asked their param in the run, and whose param does not rest on the load: on a
    /// layer that rests on what the plug-in read.
    kept_on_a_layer: usize,
    /// Units kept whose param does not rest on the load, and which the plug-in was asked anew.
    kept_free_asked: usize,
    /// Units that `status` says hold, and whose outputs were compared.
    held: usize,
    ran: usize,
    /// Units that ran and were compared with what running them now gives, and those that read an output that changed in
    /// the run.
    ran_now: usize,
    ran_read_a_change: usize,
    loads: usize,
    /// Runs that say that nothing that rests on the load is kept.
    not_kept: usize,
    /// Passes after the first: each time the load did not hold after a pass, and the units were decided again.
    second_passes: usize,
    /// Units kept whose param rests on the load only through another answer (`via`).
    kept_via: usize,
    /// Units that ran in a run and are otherwise from nothing: they ran on an early read. Free units kept on an answer that
    /// read an output before its unit wrote it anew in the run. Of all of them, those that the next run that settled them
    /// ran again, and those that it kept with another output.
    ran_otherwise: usize,
    kept_early: usize,
    early_ran_again: usize,
    early_kept_otherwise: usize,
    /// Units kept, or that `status` says hold, that are otherwise from nothing and as running them now gives: they read an
    /// old output of a unit that they do not need and that the run did not bring up to date ([`Search::as_now`]).
    as_now: usize,
    /// Builds from nothing that never end well, so that running each unit now was the judge.
    judged_now: usize,
    /// Units that ran in a pass and that a later pass restored, on an older record.
    restored_after_run: usize,
    /// Starts of the plug-in; of them, those after the first in a run, and those that kept a worker.
    starts: usize,
    restarts: usize,
    held_a_worker: usize,
    /// Runs whose plug-in says nothing at its second start: they ended with the engine's error, or without a second start.
    mute_ended: usize,
    /// Runs that ended with the error that a unit made something anew after the load had read it.
    too_early: usize,
    mute_quiet: usize,
    /// Units whose word in `status` was held against the run right after it; of them those that it said restore, and
    /// those that it said wait or that it did not know, which may end in any way.
    said_then: usize,
    said_restores: usize,
    said_waits: usize,
    /// Units that it said hold and that the run ran, behind a unit with no result that does not say where it writes.
    said_unplaced: usize,
    /// Runs that ended well, after which a status and a second run were held against Main's rule; of them those after
    /// which two units that read each other's outputs ran once more.
    settled: usize,
    each_other: usize,
    /// Units of which a run said that the next run starts them, or puts back what an earlier run made, though they ran in
    /// it: the next run did so each time, or the search says so.
    later: usize,
}

impl Counts {
    fn add(&mut self, other: &Self) {
        self.sequences += other.sequences;
        self.steps.iter_mut().zip(other.steps).for_each(|(one, other)| *one += other);
        self.runs += other.runs;
        self.statuses += other.statuses;
        self.checks += other.checks;
        self.fresh_runs += other.fresh_runs;
        self.judged_now += other.judged_now;
        self.kept_on_the_answer += other.kept_on_the_answer;
        self.kept_on_a_layer += other.kept_on_a_layer;
        self.kept_free_asked += other.kept_free_asked;
        self.held += other.held;
        self.ran += other.ran;
        self.ran_now += other.ran_now;
        self.ran_read_a_change += other.ran_read_a_change;
        self.loads += other.loads;
        self.not_kept += other.not_kept;
        self.second_passes += other.second_passes;
        self.kept_via += other.kept_via;
        self.ran_otherwise += other.ran_otherwise;
        self.kept_early += other.kept_early;
        self.early_ran_again += other.early_ran_again;
        self.early_kept_otherwise += other.early_kept_otherwise;
        self.as_now += other.as_now;
        self.restored_after_run += other.restored_after_run;
        self.starts += other.starts;
        self.restarts += other.restarts;
        self.held_a_worker += other.held_a_worker;
        self.mute_ended += other.mute_ended;
        self.too_early += other.too_early;
        self.mute_quiet += other.mute_quiet;
        self.said_then += other.said_then;
        self.said_restores += other.said_restores;
        self.said_waits += other.said_waits;
        self.said_unplaced += other.said_unplaced;
        self.settled += other.settled;
        self.each_other += other.each_other;
        self.later += other.later;
    }

    fn text(&self) -> String {
        let steps: usize = self.steps.iter().sum();
        let share = |count: usize| {
            let tenths = count * 1000 / steps.max(1);
            format!("{}.{}%", tenths / 10, tenths % 10)
        };
        let kinds = KINDS.iter().zip(self.steps).map(|((kind, _), count)| format!("{kind} {count} ({})", share(count)));
        format!(
            "{} sequences, {steps} steps, {} runs, {} statuses, {} builds from nothing in {} runs, {} of them without an end; units kept on the \
             load's answer {}, of them through another answer {}; kept on a layer that does not rest on the load {}, kept \
             free and asked {}; held in status {}; ran {}, of them compared with a run now {}, read an output that changed \
             in the run {}, ran on an early read {}, kept free on an early read {} (the next run ran {} again, kept {} with \
             another output); kept or held as running them now gives, and otherwise from nothing, on an old output of a \
             unit that they do not need {}; ran in a pass and restored in a later one {}; loads started {}, runs in which \
             nothing on the load was kept {}, second passes {}; starts of the plug-in {}, of them anew in \
             a run {}, with a worker {}; plug-in mute at its second start: the run ended with the error {}, no second \
             start {}; runs that ended with the error that a unit made anew what the load had read {}; units of a status \
             held against the next run {}, of them it said restore {}, wait or unknown {}, hold behind a unit with no result \
             and no place said, and ran {}; runs that ended well, with a status \
             and a second run after them {}, two units that read each other ran once more {}; units that a run gave to the \
             next run {}; steps: {}",
            self.sequences,
            self.runs,
            self.statuses,
            self.checks,
            self.fresh_runs,
            self.judged_now,
            self.kept_on_the_answer,
            self.kept_via,
            self.kept_on_a_layer,
            self.kept_free_asked,
            self.held,
            self.ran,
            self.ran_now,
            self.ran_read_a_change,
            self.ran_otherwise,
            self.kept_early,
            self.early_ran_again,
            self.early_kept_otherwise,
            self.as_now,
            self.restored_after_run,
            self.loads,
            self.not_kept,
            self.second_passes,
            self.starts,
            self.restarts,
            self.held_a_worker,
            self.mute_ended,
            self.mute_quiet,
            self.too_early,
            self.said_then,
            self.said_restores,
            self.said_waits,
            self.said_unplaced,
            self.settled,
            self.each_other,
            self.later,
            kinds.collect::<Vec<_>>().join(", "),
        )
    }
}

/// What a file holds, in hexadecimal, or `-` where it is not there.
fn hex(path: &Path) -> String {
    fs::read(path).map_or("-".to_owned(), |bytes| bytes.iter().map(|byte| format!("{byte:02x}")).collect())
}

/// The units of which a run says on standard error that the next run starts them, or puts back what an earlier run made
/// (`<unit>: …: the next run starts it`).
fn later_of(errors: &str) -> BTreeSet<String> {
    let gives = [": the next run starts it", ": the next run puts back what an earlier run made"];
    let lines = errors.lines().filter(|line| gives.iter().any(|one| line.contains(one)));
    let units = lines.filter_map(|line| line.split_once(": ").map(|(unit, _)| unit));
    units.filter(|unit| !unit.contains(' ') && *unit != "load").map(str::to_owned).collect()
}

/// The lines that the engine writes for a unit that it gives to the next run, as a run of the search printed them, name
/// that unit; the lines of the load, and those that give nothing to the next run, name none.
#[test]
fn the_units_that_a_run_gives_to_the_next_one_are_read_from_its_words() {
    let errors = "load: the units are decided again: u3 made out/u3.txt anew after the load of the project had read it\n\
        u4: it started 2 times in this run and gets no further start, so its result is out of date: the next run starts it, because {\"own\":[\"param\",\"u4\"]} changed\n\
        u0: {\"own\":[\"param\",\"u0\"]} changed after it had run, and nothing starts twice in one run for that: the next run starts it\n\
        u0.i: out/u1.txt changed after it had run, and nothing starts twice in one run for that: the next run puts back what an \
        earlier run made\n\
        u2: it fails, and the next run starts it again\n";
    assert_eq!(later_of(errors).into_iter().collect::<Vec<_>>(), ["u0", "u0.i", "u4"]);
    assert!(later_of("load: nothing that rests on it is kept: the next run starts it\n").is_empty());
}

/// Ends each worker that a plug-in at this root started and that still sleeps: one that the engine did not end with its
/// plug-in, so that it would hold the lock of `hold.txt`. By its own process ID.
fn end_workers(root: &Path) {
    for pid in text(&root.join("state/workers.log")).lines().filter(|line| line.parse::<u32>().is_ok()) {
        if fs::read(format!("/proc/{pid}/cmdline")).is_ok_and(|line| line == b"sleep\x00600\x00") {
            let _ = Command::new("kill").args(["-KILL", pid]).status();
        }
    }
}

/// One sequence of steps on one project.
struct Search {
    dir: PathBuf,
    random: Random,
    state: State,
    /// Each state, with the step after which it was so, for an edit that is undone.
    before: Vec<(Option<usize>, State)>,
    steps: Vec<String>,
    counts: Counts,
    /// The units that ran on an early read, until a run settles them again.
    early: BTreeMap<String, Early>,
    /// The units that a run ran, kept or restored: the store has a result of each, and so where it writes.
    placed: BTreeSet<String>,
}

impl Search {
    fn root(&self) -> PathBuf {
        self.dir.join("old/project")
    }

    fn store(&self) -> PathBuf {
        self.dir.join("old/store")
    }

    /// The lines of a log, none where it is not there.
    fn lines(&self, log: &str) -> Vec<String> {
        fs::read_to_string(self.root().join(log)).unwrap_or_default().lines().map(str::to_owned).collect()
    }

    /// How many lines the logs of the loads, of the questions and of the plug-in's starts and runs of units have.
    fn logs(&self) -> (usize, usize, usize) {
        let count = |log: &str| self.lines(log).len();
        (count("state/loads.log"), count("state/asked.log"), count("state/events.log"))
    }

    /// What the output of each unit holds now, in hexadecimal.
    fn outs(&self) -> BTreeMap<String, String> {
        (0..MOST).map(|unit| (format!("u{unit}"), hex(&self.root().join(format!("out/u{unit}.txt"))))).collect()
    }

    fn start(&self, verb: &str, words: &[String], jobs: usize) -> Child {
        spawn(self.state.command(&self.root(), &self.store(), verb, words, jobs))
    }

    /// What the run said, once the plug-in and the load program ended.
    fn said(
        &mut self,
        (code, printed, errors): (Option<i32>, String, String),
        logs: (usize, usize, usize),
        before: BTreeMap<String, String>,
    ) -> Said {
        let ended = wait_for_programs(&self.root());
        let asked = self.lines("state/asked.log").into_iter().skip(logs.1).collect();
        let (mut ran, mut wrote, mut starts) = (BTreeSet::new(), BTreeMap::<String, Vec<String>>::new(), Vec::new());
        for line in self.lines("state/events.log").into_iter().skip(logs.2) {
            match line.split(' ').collect::<Vec<_>>()[..] {
                ["start", _, found] => starts.push(found.to_owned()),
                ["ran", unit, _, content] => {
                    ran.insert(unit.to_owned());
                    wrote.entry(unit.to_owned()).or_default().push(content.to_owned());
                }
                _ => {}
            }
        }
        self.counts.starts += starts.len();
        self.counts.restarts += starts.len().saturating_sub(1);
        self.counts.held_a_worker += starts.iter().filter(|found| *found != "-").count();
        let loads = self.lines("state/loads.log").len().saturating_sub(logs.0);
        self.counts.loads += loads;
        self.counts.not_kept += usize::from(errors.contains("load: nothing that rests on it is kept"));
        let failed = "load: nothing that rests on it is kept: ";
        let second = errors.matches(failed).count() - errors.matches("kept: it did not start").count();
        self.counts.second_passes += second;
        let mut named: BTreeMap<String, usize> = BTreeMap::new();
        for unit in printed.lines().filter_map(unit_of) {
            *named.entry(unit).or_default() += 1;
        }
        let twice = named.into_iter().filter(|(_, count)| *count > 1).map(|(unit, _)| unit).collect();
        let errors = ended.err().map_or(errors.clone(), |why| format!("{errors}\n{why}"));
        let needs = printed.lines().filter_map(|line| {
            let (unit, need) = line.strip_prefix("waits")?.trim_start().split_once(": it needs ")?;
            Some((unit.to_owned(), need.trim().to_owned()))
        });
        let needs = needs.collect();
        let units = ends(&printed);
        let lines = printed.lines().filter_map(|line| Some((unit_of(line)?, line.to_owned()))).collect();
        let has_result = units.iter().filter(|(_, word)| ["ran", "kept", "restored"].contains(&word.as_str()));
        self.placed.extend(has_result.map(|(unit, _)| unit.clone()));
        let later = later_of(&errors);
        Said { code, units, lines, errors, asked, ran, wrote, starts, before, second: second > 0, twice, needs, later }
    }

    fn engine(&mut self, verb: &str, words: &[String], jobs: usize) -> Said {
        let (logs, before) = (self.logs(), self.outs());
        let child = self.start(verb, words, jobs);
        let done = finish(child);
        self.said(done, logs, before)
    }

    /// The outputs of a unit in this project, with each answer that is another one in each load made the same.
    fn outputs(&self, root: &Path, unit: &str) -> String {
        let mut all = text(&root.join(format!("out/{unit}.txt")));
        if self.state.has(unit, "writes") {
            all += &format!("\n(gen) {}", text(&root.join(format!("gen/{unit}.txt"))));
        }
        masked(&all)
    }

    /// Checks a run that ended, or what `status` said (the module's doc): each unit that the run kept, ran, or that
    /// `status` says holds, is compared with a build from nothing.
    fn check(&mut self, said: &Said, check: Check) -> Result<(), String> {
        let words: &[&str] = if check == Check::Status { &["holds"] } else { &["kept", "restored", "ran"] };
        let compared: Vec<(&String, &String)> =
            said.units.iter().filter(|(_, word)| words.contains(&word.as_str())).collect();
        for (unit, word) in &compared {
            if word.as_str() != "ran" && self.state.is_random(unit) {
                return Err(format!("{unit}: \"{word}\", and its param is another text in each load\n{}", said.errors));
            }
        }
        match check {
            Check::Run => self.check_run(said, &compared)?,
            Check::Status => self.counts.held += compared.len(),
        }
        if compared.is_empty() {
            return Ok(());
        }
        self.compare_with_nothing(said, check, &compared)
    }

    /// What a run that ended has to say and do, beside what a build from nothing gives.
    fn check_run(&mut self, said: &Said, compared: &[(&String, &String)]) -> Result<(), String> {
        let fault = |why: String| Err(format!("{why}\nthe run said on standard error:\n{}", said.errors));
        if !said.twice.is_empty() {
            return fault(format!("standard output names {:?} more than once", said.twice));
        }
        // A unit that ran in a pass, the second one among them, and that a later pass keeps on the record of that run, is
        // reported as run. One that a later pass restores is on an older record, which holds again after a unit that it
        // needs ran anew (a record of that run has its outputs in place): it is compared as any other that is restored.
        if let Some((unit, word)) = said.units.iter().find(|(unit, word)| said.ran.contains(*unit) && *word == "kept") {
            return fault(format!("{unit}: the plug-in ran it in this run, and the run says \"{word}\""));
        }
        self.counts.restored_after_run +=
            said.units.iter().filter(|(unit, word)| said.ran.contains(*unit) && *word == "restored").count();
        if let Some(found) = said.starts.iter().find(|found| !["-", "0"].contains(&found.as_str())) {
            return fault(format!(
                "a start of the plug-in found {found} entries of an old process in its temporary directory"
            ));
        }
        // Where the load does not hold, nothing that rests on it is kept (README): each unit whose answers rest on the load,
        // each one that is not free, runs in that run, after the plug-in started anew.
        let refused = said.errors.contains("load: nothing that rests on it is kept");
        let on_load = |(unit, word): &(&String, &String)| word.as_str() != "ran" && !self.state.is_free(unit);
        if let Some((unit, word)) = compared.iter().find(|one| refused && on_load(one)) {
            return fault(format!(
                "{unit}: A WRONG KEEP: \"{word}\" in a run in which the load did not hold, and its param rests on the load"
            ));
        }
        for (unit, word) in compared {
            match (word.as_str(), self.state.is_free(unit), said.asked.contains(*unit)) {
                ("ran", ..) => self.counts.ran += 1,
                // A unit that another makes has its line of `map.txt` as its param, whether its maker says `free` or not,
                // and its free answer rests on `map.txt` alone: a layer of it from a time when its maker was free holds while
                // `map.txt` is the same, also after its maker lost `free`. Where its maker was free in an earlier state, the
                // comparison judges it, as any keep on a layer.
                (_, false, false) if unit.contains('.') && self.before.iter().any(|(_, state)| state.is_free(unit)) => {
                    self.counts.kept_on_a_layer += 1;
                }
                (_, false, false) => {
                    return fault(format!(
                        "{unit}: A WRONG KEEP: \"{word}\" on a layer that rests on the load: the plug-in was not asked its \
                         param in this run, and no layer that rests on the load is kept for another run"
                    ));
                }
                (_, false, true) => self.counts.kept_on_the_answer += 1,
                (_, true, false) => self.counts.kept_on_a_layer += 1,
                (_, true, true) => self.counts.kept_free_asked += 1,
            }
            if word.as_str() != "ran" && self.state.has(unit, "via") {
                self.counts.kept_via += 1;
            }
        }
        self.early_reads(said)?;
        self.ran_now(said)
    }

    /// A unit that ran or was kept on an early read runs in the next run that settles it, or is kept there with another
    /// output: one that is kept with the output of that early read, while nothing changed since, is a wrong keep, unless it
    /// is as running it now gives, on an old output of a unit that it does not need ([`Search::as_now`]).
    fn early_reads(&mut self, said: &Said) -> Result<(), String> {
        for (unit, word) in &said.units {
            let Some(early) = self.early.remove(unit) else { continue };
            if word == "ran" {
                self.counts.early_ran_again += 1;
                continue;
            }
            if !["kept", "restored"].contains(&word.as_str()) {
                continue;
            }
            // Kept again on an answer that read an output before its unit wrote it anew in this run: the check of this run
            // makes it an early read again, for the next run.
            if self.read_late(said, unit, false) {
                continue;
            }
            let now = self.outputs(&self.root(), unit);
            if now == early.old && self.state == early.state && !self.as_now(said, unit, &now)? {
                return Err(format!(
                    "{unit}: A WRONG KEEP: it ran or was kept on an early read in step {}, and this run, with nothing changed since, \
                     keeps that output: \"{word}\"; from nothing it was otherwise.\n  here: {now:?}\n  from nothing then: \
                     {:?}\nthe run said on standard error:\n{}",
                    early.step, early.right, said.errors
                ));
            }
            self.counts.early_kept_otherwise += usize::from(now != early.old);
        }
        Ok(())
    }

    /// Whether the unit is as running it now gives (`loadgen-plugin expect`), where a build from nothing gives otherwise as
    /// it reads an old output: that of a unit that it does not need ([`State::reads_unneeded`]), and that this run or status
    /// says nothing good of, as nobody asked for it. Where all units are settled no output is an old one. Counts each such
    /// unit.
    fn as_now(&mut self, said: &Said, unit: &str, now: &String) -> Result<bool, String> {
        let is_settled = |of: &String| {
            said.units.get(of).is_some_and(|word| ["ran", "kept", "restored", "holds"].contains(&word.as_str()))
        };
        if self.state.reads_unneeded(unit).iter().all(is_settled) {
            return Ok(false);
        }
        let same = self.state.expect(&self.root())?.get(unit) == Some(now);
        self.counts.as_now += usize::from(same);
        Ok(same)
    }

    /// Whether the unit read the output of another unit in this run, which may have changed after it read it: the output
    /// is not as before the run, nor as the plug-in read it after the first pass, or a run of its unit wrote it otherwise.
    /// A unit that ran read outputs as it ran (`e:`), and as its param was asked (`q:`, or each source for a free unit),
    /// which is after each unit that it needs ended. A unit that is kept read nothing in this run but its param, and only
    /// a free param is read as the unit is decided: an output that the unit does not need may be written anew after that,
    /// as nothing orders the two. What the load read (`e:`) is not among them: a run in which a unit wrote that anew after
    /// the load loads the project again, or does not end well.
    fn read_late(&self, said: &Said, unit: &str, ran: bool) -> bool {
        let root = self.root();
        let stable = |of: &str| {
            let now = hex(&root.join(format!("out/{of}.txt")));
            let wrote = said.wrote.get(of).map_or(&[][..], Vec::as_slice);
            wrote.iter().all(|one| *one == now) && (said.before.get(of) == Some(&now) || said.second && wrote.len() > 1)
        };
        let free = self.state.is_free(unit);
        let words = self.state.spec(unit).map_or(&[][..], |spec| &spec.words[..]);
        let needs = |of: &str| words.iter().any(|word| word.strip_prefix("needs:") == Some(of));
        words.iter().filter_map(|word| word.split_once(":out:")).any(|(when, of)| {
            let ordered = (when == "q" || free) && needs(of) || when == "e" && !free;
            (ran || free) && !ordered && !stable(of)
        })
    }

    /// Each unit that ran in this run has what running it now gives (`loadgen-plugin expect`), where nothing that it read
    /// can have changed after it read it ([`Search::read_late`]). Where the load did not hold after the first pass, the
    /// plug-in started anew after that pass, and each unit that rests on the load ran again after it. A unit of which the
    /// run said that the next run starts it may be otherwise: the next run may not keep it so ([`Search::early_reads`]).
    fn ran_now(&mut self, said: &Said) -> Result<(), String> {
        let root = self.root();
        let mut expected: Option<BTreeMap<String, String>> = None;
        for (unit, _) in said.units.iter().filter(|(unit, word)| *word == "ran" && said.ran.contains(*unit)) {
            if self.read_late(said, unit, true) {
                self.counts.ran_read_a_change += 1;
                continue;
            }
            self.counts.ran_now += 1;
            if expected.is_none() {
                expected = Some(self.state.expect(&root)?);
            }
            let now = self.outputs(&root, unit);
            let wanted = expected.as_ref().and_then(|all| all.get(unit.as_str()));
            if wanted != Some(&now) && said.later.contains(unit) {
                self.counts.later += 1;
                let (step, state) = (self.steps.len().saturating_sub(1), self.state.clone());
                self.early.insert(unit.clone(), Early { step, old: now, right: wanted.cloned(), state });
            } else if wanted != Some(&now) {
                return Err(format!(
                    "{unit}: it ran in this run, and running it now gives otherwise, although nothing that it read can \
                     have changed after it read it.\n  here: {now:?}\n  now: {wanted:?}\nthe run said on standard error:\n{}",
                    said.errors
                ));
            }
        }
        Ok(())
    }

    /// Builds the project from nothing in a new directory with an empty store, until it settles, and compares the outputs
    /// of each unit that the engine kept, ran, or says that holds.
    fn compare_with_nothing(
        &mut self,
        said: &Said,
        check: Check,
        compared: &[(&String, &String)],
    ) -> Result<(), String> {
        self.counts.checks += 1;
        let dir = self.dir.join(format!("fresh-{}", self.counts.checks));
        let (root, store) = (dir.join("project"), dir.join("store"));
        assert!(!dir.exists(), "a new directory for each check");
        fs::create_dir_all(&root).unwrap();
        self.state.put(&root);
        // The first run there starts the plug-in before any output is there, and a unit may run on what it read then (its
        // early read of an output that a unit of the run writes), and a unit beside it on that output: the runs go on
        // until each output is as after the run before, from the second run on, as in `Case`.
        let (mut printed, mut last, mut has_no_end) = (String::new(), None, false);
        for number in 1..=6 {
            self.counts.fresh_runs += 1;
            let (code, out, errors) = finish(spawn(self.state.command(&root, &store, "run", &[], 2)));
            let ended = wait_for_programs(&root);
            end_workers(&root);
            ended?;
            let is_early = code == Some(2) && errors.contains(TOO_EARLY) && self.state.makes_another_thing_each_time();
            if !matches!(code, Some(0 | 1)) && !is_early {
                return Err(format!("from nothing the engine did not end well ({code:?}):\n{errors}"));
            }
            printed = out;
            has_no_end = is_early;
            let outputs: BTreeMap<String, String> = ends(&printed)
                .into_keys()
                .map(|unit| {
                    let out = self.outputs(&root, &unit);
                    (unit, out)
                })
                .collect();
            if number > 1 && last.as_ref() == Some(&outputs) {
                break;
            }
            last = Some(outputs);
        }
        let fresh = ends(&printed);
        // Where the load reads what a unit writes otherwise each time, no build from nothing ends well, and it names no unit.
        // Then what running a unit now gives is the judge.
        let runs_now = if has_no_end { Some(self.state.expect(&self.root())?) } else { None };
        self.counts.judged_now += usize::from(has_no_end);
        let mut differ = Vec::new();
        for (unit, word) in compared {
            let now = self.outputs(&self.root(), unit);
            let new = fresh.get(*unit).filter(|word| ["ran", "kept", "restored"].contains(&word.as_str()));
            let judge = match &runs_now {
                Some(all) => all.get(*unit).cloned(),
                None => new.map(|_| self.outputs(&root, unit)),
            };
            // A unit that ran may have run on what the plug-in read at its start, before a unit of the run wrote it, and a
            // free unit may be kept on an answer that read an output before its unit wrote it anew: the next run runs it
            // again, or keeps it with another output ([`Search::early_reads`]).
            let kept_early = word.as_str() != "ran" && self.read_late(said, unit, false);
            if judge.as_ref() != Some(&now) && check == Check::Run && (word.as_str() == "ran" || kept_early) {
                if kept_early {
                    self.counts.kept_early += 1;
                } else {
                    self.counts.ran_otherwise += 1;
                }
                let (step, state) = (self.steps.len().saturating_sub(1), self.state.clone());
                self.early.insert((*unit).clone(), Early { step, old: now, right: judge, state });
            } else if judge.as_ref() != Some(&now) && !self.as_now(said, unit, &now)? {
                let how = match (check, said.asked.contains(*unit), self.state.is_free(unit)) {
                    (Check::Status, ..) => "status says that it holds",
                    (_, false, _) => "A WRONG KEEP: it was kept on a layer, and the plug-in was not asked its param",
                    (_, true, false) => "A WRONG KEEP: it was kept on the load's answer, which the plug-in gave anew",
                    (_, true, true) => "A WRONG KEEP: it was kept on its free answer, which the plug-in gave anew",
                };
                let from = fresh.get(*unit).map_or("nothing", String::as_str);
                let also = if self.reads_what_was_left(unit) { ", as it read a file that a unit left" } else { "" };
                differ.push(format!(
                    "{unit}: {how}, and from nothing it is otherwise{also}.\n  here: {now:?}\n  from nothing ({from}): \
                     {judge:?}"
                ));
            }
        }
        fs::remove_dir_all(&dir).unwrap();
        if differ.is_empty() {
            return Ok(());
        }
        Err(format!("{}\nthe run said on standard error:\n{}", differ.join("\n"), said.errors))
    }

    /// A run that has to end with each unit settled, and its check.
    fn run(&mut self, words: &[String], jobs: usize) -> Result<(), String> {
        self.run_said(words, jobs).map(drop)
    }

    /// The same, with what the run said where it was checked.
    fn run_said(&mut self, words: &[String], jobs: usize) -> Result<Option<Said>, String> {
        self.counts.runs += 1;
        let said = self.engine("run", words, jobs);
        match said.code {
            Some(0 | 1) => {
                self.check(&said, Check::Run)?;
                self.settled_after(words, jobs, &said)?;
                Ok(Some(said))
            }
            // It says itself that a result can come from an old output, so there is nothing to compare. Only a unit that
            // makes another thing each time brings that about.
            Some(2) if said.errors.contains(TOO_EARLY) && self.state.makes_another_thing_each_time() => {
                self.counts.too_early += 1;
                Ok(None)
            }
            code => Err(format!("the engine did not end well ({code:?}):\n{}", said.errors)),
        }
    }

    /// Right after a run in which nothing failed and nobody else changed anything (`ran`): a status that calls no unit
    /// stale, and a second run that keeps each unit (the module's doc). Where the run gave units to the next run, that run
    /// starts or puts back each of them, gives none to the run after it, and is held to all this itself.
    fn settled_after(&mut self, words: &[String], jobs: usize, ran: &Said) -> Result<(), String> {
        if ran.code != Some(0) || ran.units.values().any(|end| end == "failed") {
            return Ok(());
        }
        self.counts.settled += 1;
        let words: Vec<String> = words.iter().filter(|word| *word != "--force").cloned().collect();
        // A unit whose param is another text in each process (`rand`), or that reads such a unit, runs in each run anyway.
        // So does one that reads a file that was left.
        let (state, root) = (self.state.clone(), self.root());
        let owed = |said: &Said| -> BTreeSet<String> {
            let runs_anyway = |unit: &str| state.always_runs(unit) || state.reads_what_was_left(&root, unit);
            said.later.iter().filter(|unit| !runs_anyway(unit)).cloned().collect()
        };
        let first = owed(ran);
        if !first.is_empty() {
            let next = self.engine("run", &words, jobs);
            if !matches!(next.code, Some(0 | 1)) {
                return Err(format!("the engine did not end well ({:?}):\n{}", next.code, next.errors));
            }
            let said = |unit: &String| next.units.get(unit).map_or("nothing", String::as_str);
            let missed = first.iter().filter(|unit| !["ran", "restored"].contains(&said(unit)));
            let missed: Vec<String> = missed.map(|unit| format!("{unit} {}", said(unit))).collect();
            if !missed.is_empty() {
                return Err(format!(
                    "LATER: a run that ended well said that the next run starts {first:?}, and that run says {}\n{}",
                    missed.join(", "),
                    next.errors
                ));
            }
            let second = owed(&next);
            if !second.is_empty() {
                return Err(format!(
                    "SETTLED never: two runs in a row, with nothing changed, give units to the next run: {first:?}, then \
                     {second:?}\n{}",
                    next.errors
                ));
            }
            return self.settled_after(&words, jobs, &next);
        }
        let plant = std::env::var("LOAD_SEARCH_PLANT_SETTLED").unwrap_or_default();
        let planted = self.root().join("state/plant-once");
        if plant == "status" {
            self.plant_edit(ran);
        }
        let said = self.engine("status", &words, jobs);
        let _ = fs::remove_file(&planted);
        if said.code != Some(0) {
            return Err(format!("status did not end well ({:?}):\n{}", said.code, said.errors));
        }
        let stale = self.stale(&said);
        if !stale.is_empty() {
            return Err(format!(
                "SETTLED status: right after a run that ended well, the status says {}\nthe run said on standard \
                 error:\n{}\nthe status said on standard error:\n{}",
                stale.join(", "),
                ran.errors,
                said.errors
            ));
        }
        if plant == "run" {
            self.plant_once(ran, "second run", |_, _| true);
        }
        let again = self.engine("run", &words, jobs);
        let _ = fs::remove_file(&planted);
        let second = self.others(&again, &["kept"]);
        if second.is_empty() {
            return Ok(());
        }
        let third = self.engine("run", &words, jobs);
        let names: Vec<String> =
            second.iter().map(|one| one.split(' ').next().unwrap_or_default().to_owned()).collect();
        let still = self.others(&third, &["kept"]);
        match (still.is_empty(), self.state.read_each_other(&names)) {
            (true, true) => {
                self.counts.each_other += 1;
                self.steps.push(format!("    each reads what another makes, and they ran once more: {names:?}"));
                Ok(())
            }
            (true, false) => Err(format!(
                "SETTLED once more: right after a run that ended well, a second run says {}, and a third keeps them",
                second.join(", ")
            )),
            (false, each_other) => {
                let lines = still.iter().filter_map(|one| Some(third.lines.get(one.split(' ').next()?)?.as_str()));
                Err(format!(
                    "SETTLED never{}: right after a run that ended well, a second run says {}, and a third {}\n{}",
                    if each_other { " (each reads what another makes)" } else { "" },
                    second.join(", "),
                    still.join(", "),
                    lines.collect::<Vec<_>>().join("\n")
                ))
            }
        }
    }

    /// Each unit, as `unit word`, that a status right after a run that ended well calls stale: it says that the unit
    /// runs, is put back, or waits for one that settles. A unit may wait for one that rests on the load, which only a
    /// run starts (`unknown`), or for one that may run by name, and so on behind those.
    fn stale(&self, said: &Said) -> Vec<String> {
        let may = |unit: &str| {
            let mut at = unit.to_owned();
            for _ in 0..=said.units.len() {
                match said.units.get(&at).map(String::as_str) {
                    _ if self.state.always_runs(&at) || self.reads_what_was_left(&at) => return true,
                    Some("holds" | "unknown") => return true,
                    Some("waits") => match said.needs.get(&at) {
                        Some(need) if !need.is_empty() => at = need.clone(),
                        _ => return false,
                    },
                    _ => return false,
                }
            }
            false
        };
        let units = said.units.iter().filter(|(unit, _)| !may(unit));
        units.map(|(unit, word)| format!("{unit} {word}")).collect()
    }

    /// Each unit, as `unit word`, of which this status or run says another word than these, and that may not by name.
    fn others(&self, said: &Said, words: &[&str]) -> Vec<String> {
        let may = |unit: &str| self.state.always_runs(unit) || self.reads_what_was_left(unit);
        let units = said.units.iter().filter(|(unit, word)| !words.contains(&word.as_str()) && !may(unit));
        units.map(|(unit, word)| format!("{unit} {word}")).collect()
    }

    /// Whether this unit reads a file that a unit left ([`State::reads_what_was_left`]).
    fn reads_what_was_left(&self, unit: &str) -> bool {
        self.state.reads_what_was_left(&self.root(), unit)
    }

    /// The output of one unit of the run is edited, which nobody says: a fault that the status after it has to find.
    fn plant_edit(&mut self, ran: &Said) {
        let root = self.root();
        let units = ran.units.keys().filter(|unit| !unit.contains('.') && !self.state.always_runs(unit));
        let units: Vec<&String> = units.filter(|unit| root.join(format!("out/{unit}.txt")).is_file()).collect();
        if units.is_empty() {
            return;
        }
        let unit = units[self.random.below(units.len())].clone();
        let out = root.join(format!("out/{unit}.txt"));
        fs::write(&out, format!("{} planted", fs::read_to_string(&out).unwrap_or_default())).unwrap();
        self.steps.push(format!("    planted for the status: the output of {unit} edited"));
    }

    /// The plug-in gives the param of one unit of the run otherwise once: a fault that the check after it has to find.
    fn plant_once(&mut self, ran: &Said, at: &str, may: impl Fn(&State, &str) -> bool) {
        let units = ran.units.keys().filter(|unit| !unit.contains('.') && !self.state.always_runs(unit));
        let units: Vec<&String> = units.filter(|unit| may(&self.state, unit)).collect();
        if units.is_empty() {
            return;
        }
        let unit = units[self.random.below(units.len())].clone();
        fs::write(self.root().join("state/plant-once"), &unit).unwrap();
        self.steps.push(format!("    planted for the {at}: the param of {unit} otherwise once"));
    }

    /// Holds what a `status` said of each unit against what the run right after it did (the module's doc).
    /// The units that a status may say hold and that the next run runs (the engine's `Unit::writes`): nobody waits for a
    /// unit that has no result and does not say where it writes, so each unit that reads its output holds, and in turn
    /// each that reads the output of such a reader.
    fn behind_unplaced(&self, status: &Said) -> BTreeSet<String> {
        let units = (0..self.state.units.len()).map(|unit| format!("u{unit}"));
        let unplaced: Vec<String> =
            units.filter(|unit| !self.state.has(unit, "says") && !self.placed.contains(unit)).collect();
        let mut behind = BTreeSet::new();
        loop {
            let reads = |unit: &String| {
                unplaced.iter().chain(&behind).any(|writer| writer != unit && self.state.reads_output(unit, writer))
            };
            let more: Vec<String> =
                status.units.keys().filter(|unit| !behind.contains(*unit) && reads(unit)).cloned().collect();
            if more.is_empty() {
                return behind;
            }
            behind.extend(more);
        }
    }

    fn as_said(&mut self, status: &Said, ran: &Said, unplaced: &BTreeSet<String>) -> Result<(), String> {
        for (unit, now) in &status.units {
            let did = ran.units.get(unit).map_or("-", String::as_str);
            let is_as_said = match now.as_str() {
                "holds" => did == "kept",
                "restores" => did == "restored",
                "runs" => ["ran", "failed"].contains(&did),
                "fails" => did == "failed",
                _ => {
                    self.counts.said_waits += 1;
                    true
                }
            };
            self.counts.said_then += 1;
            self.counts.said_restores += usize::from(now == "restores");
            if !is_as_said && unplaced.contains(unit) {
                self.counts.said_unplaced += 1;
                continue;
            }
            if !is_as_said {
                return Err(format!("{unit}: status says \"{now}\", and the run right after it says \"{did}\""));
            }
        }
        Ok(())
    }

    /// An input of a unit that `status` says holds, edited: the run after it has to run that unit.
    fn plant(&mut self, status: &Said) -> Option<String> {
        let (unit, _) = status.units.iter().find(|(unit, now)| *now == "holds" && !unit.contains('.'))?;
        let path = format!("in/{unit}.txt");
        let text = format!("planted {}", self.random.below(1_000_000));
        self.state.files.insert(path.clone(), text.clone());
        self.state.put(&self.root());
        Some(format!("{path} = {text:?}"))
    }

    /// Some units, by name, or all where it picks none.
    fn some(&mut self) -> Vec<String> {
        let count = self.state.units.len();
        (0..count).filter(|_| self.random.below(2) == 0).map(|unit| format!("u{unit}")).collect()
    }

    /// The state changed in this step: the project becomes it, and an undo can go back to it.
    fn changed(&mut self, number: usize) {
        self.state.put(&self.root());
        self.before.push((Some(number), self.state.clone()));
    }

    fn toggle(&mut self, path: String, text: String) -> String {
        if self.state.files.remove(&path).is_some() {
            return format!("{path} removed");
        }
        let said = format!("{path} made: {text:?}");
        self.state.files.insert(path, text);
        said
    }

    fn edit(&mut self) -> String {
        let count = self.state.units.len();
        let (unit, name, value) = (self.random.below(count), self.random.pick(&NAMES), self.random.below(3));
        let maker = self.state.maker();
        let (is_maker, has_maker) = (maker == Some(unit), maker.is_some());
        let mut put = |path: String, text: String| {
            let said = format!("{path} = {text:?}");
            self.state.files.insert(path, text);
            said
        };
        match self.random.below(15) {
            0 | 1 => {
                let words = words(&mut self.random, unit, is_maker);
                self.state.units[unit].words.clone_from(&words);
                format!("u{unit} gets the words {}", words.join(";"))
            }
            2 => {
                let spec = &mut self.state.units[unit];
                spec.param = format!("p{value}");
                let mut said = format!("u{unit} gets the param p{value}");
                // Not drawn, as in [`words`].
                if LEAVES.with(Cell::get) {
                    let had = spec.words.len();
                    spec.words.retain(|word| word != "writes");
                    let writes = spec.words.len() == had;
                    spec.words.extend(writes.then(|| "writes".to_owned()));
                    said += if writes { ", and writes to gen" } else { ", and writes to gen no more" };
                }
                said
            }
            // An input of a unit, which no load reads: the most usual edit. A third of them for an item, where there are.
            3..=5 => {
                let item = self.random.pick(&ITEMS);
                let path = match maker {
                    Some(maker) if self.random.below(3) == 0 => format!("in/u{maker}.{item}.txt"),
                    _ => format!("in/u{unit}.txt"),
                };
                put(path, format!("in{value}"))
            }
            6 => put(format!("params/u{unit}.txt"), format!("l{value}")),
            7 => put(format!("opt/{name}.txt"), format!("opt{value}")),
            8 if self.random.below(2) == 0 => {
                let hidden = self.random.pick(&HIDDEN);
                put(format!("vars/{hidden}.txt"), format!("{hidden}-{value}"))
            }
            8 => {
                let of = self.random.pick(&VALUES);
                put(format!("vars/v-{of}.txt"), format!("v{of}{value}"))
            }
            9 => {
                let kind = self.random.pick(&["stdin", "child", "code"]);
                put(format!("{kind}/{name}.txt"), format!("{kind}{value}"))
            }
            10 if has_maker => {
                let items = map(&mut self.random);
                put("map.txt".to_owned(), items)
            }
            11 => {
                let leaves = self.random.pick(&["", "cache\n"]).to_owned();
                put("leaves.txt".to_owned(), leaves)
            }
            12 => {
                let looks = looks(&mut self.random);
                put("looks.txt".to_owned(), looks)
            }
            _ => {
                let path = self.root().join(format!("out/u{unit}.txt"));
                let _ = fs::write(path, format!("by hand {value}"));
                format!("out/u{unit}.txt written by hand")
            }
        }
    }

    fn made_or_removed(&mut self) -> String {
        let count = self.state.units.len();
        let (unit, name, value) = (self.random.below(count), self.random.pick(&NAMES), self.random.below(3));
        match self.random.below(12) {
            0 => self.toggle(format!("params/u{unit}.txt"), format!("l{value}")),
            1 => self.toggle(format!("opt/{name}.txt"), format!("opt{value}")),
            // The plug-in keeps a worker, a lock and a temporary directory from its start, or stops doing so.
            11 => self.toggle("hold.txt".to_owned(), String::new()),
            2 | 3 => {
                let (dir, entry) = (self.random.pick(&DIRS), self.random.pick(&ENTRIES));
                self.state.dirs.insert(dir);
                self.toggle(format!("dirs/{dir}/{entry}"), String::new())
            }
            4 => {
                let dir = self.random.pick(&DIRS);
                if self.state.dirs.remove(dir) {
                    self.state.files.retain(|path, _| !path.starts_with(&format!("dirs/{dir}/")));
                    format!("dirs/{dir} removed")
                } else {
                    self.state.dirs.insert(dir);
                    format!("dirs/{dir} made")
                }
            }
            5 => {
                let item = self.random.pick(&ITEMS);
                let path = if self.state.maker().is_some() && self.random.below(2) == 0 {
                    item.to_owned()
                } else {
                    format!("u{unit}")
                };
                self.toggle(format!("fail/{path}"), String::new())
            }
            6 => {
                let kind = self.random.pick(&["stdin", "child", "code"]);
                self.toggle(format!("{kind}/{name}.txt"), format!("{kind}{value}"))
            }
            7 => {
                let path = self.root().join(format!("cache/{name}"));
                if value == 0 {
                    let _ = fs::write(path, "junk");
                    format!("cache/{name} written by somebody else")
                } else {
                    let _ = fs::remove_file(path);
                    format!("cache/{name} removed by somebody else")
                }
            }
            8 => {
                let _ = fs::remove_file(self.root().join(format!("out/u{unit}.txt")));
                format!("out/u{unit}.txt removed by somebody else")
            }
            9 => {
                let _ = fs::remove_file(self.root().join(format!("gen/u{unit}.txt")));
                format!("gen/u{unit}.txt removed by somebody else")
            }
            // What only saves time, and can be deleted at any moment (README).
            _ => {
                let part = self.random.pick(&["layers", "stamps"]);
                let _ = fs::remove_dir_all(self.store().join(part));
                format!("the store's {part} removed by somebody else")
            }
        }
    }

    fn option(&mut self) -> String {
        let value = self.random.below(3);
        match self.random.below(4) {
            0 => {
                self.state.variable = [None, Some("a"), Some("b")][value];
                format!("V = {:?}", self.state.variable)
            }
            1 => {
                self.state.hidden = HIDDEN[value].to_owned();
                format!("state/hidden.txt = {}", self.state.hidden)
            }
            2 => {
                self.state.give = value;
                ["no --give", "--give V", "--give W"][value].to_owned()
            }
            _ => {
                self.state.accept = !self.state.accept;
                format!("--accept host: uname {}", if self.state.accept { "on" } else { "off" })
            }
        }
    }

    /// An edit of what one source of the param of one unit reads: its file, its directory, the variable, what the client
    /// hands, or the input of the unit whose output it reads, so that unit runs again. Where the unit has no such source, an
    /// edit of its own input.
    fn edit_read(&mut self) -> String {
        let unit = self.random.below(self.state.units.len());
        let value = self.random.below(3);
        let sources: Vec<String> = self.state.units[unit]
            .words
            .iter()
            .filter_map(|word| word.strip_prefix("e:").or_else(|| word.strip_prefix("q:")))
            .map(str::to_owned)
            .collect();
        let source =
            if sources.is_empty() { "rand".to_owned() } else { sources[self.random.below(sources.len())].clone() };
        let (kind, of) = source.split_once(':').unwrap_or((&source, ""));
        let mut put = |path: String, text: String| {
            let said = format!("{path} = {text:?}, which {source} of u{unit} reads");
            self.state.files.insert(path, text);
            said
        };
        match kind {
            "lazy" => put(format!("params/u{unit}.txt"), format!("l{value}")),
            "varfile" => {
                // What the plug-in sees of `V`: with `--give W` it gets none.
                let seen = if self.state.give == 2 { "" } else { self.state.variable.unwrap_or("") };
                put(format!("vars/v-{seen}.txt"), format!("v{seen}{value}"))
            }
            "hidfile" => {
                let hidden = self.state.hidden.clone();
                put(format!("vars/{hidden}.txt"), format!("{hidden}-{value}"))
            }
            "stdin" => {
                let name = of.split_once(':').map_or(of, |(_, name)| name);
                put(format!("stdin/{name}.txt"), format!("stdin{value}"))
            }
            "child" => put(format!("child/{of}.txt"), format!("child{value}")),
            "cache" => put(format!("code/{of}.txt"), format!("code{value}")),
            "out" => put(format!("in/{of}.txt"), format!("in{value}")),
            "opt" => self.toggle(format!("opt/{of}.txt"), format!("opt{value}")),
            "dir" => {
                let dir = DIRS.into_iter().find(|dir| *dir == of).unwrap_or(DIRS[0]);
                let entry = self.random.pick(&ENTRIES);
                self.state.dirs.insert(dir);
                self.toggle(format!("dirs/{dir}/{entry}"), String::new())
            }
            "var" => {
                self.state.variable = [None, Some("a"), Some("b")][value];
                format!("V = {:?}, which {source} of u{unit} reads", self.state.variable)
            }
            "hid" => {
                self.state.hidden = HIDDEN[value].to_owned();
                format!("state/hidden.txt = {}, which {source} of u{unit} reads", self.state.hidden)
            }
            // The names in `gen` of the units that this one needs and that write there: one of those runs again.
            "gen" => {
                let needs: Vec<String> = self.state.units[unit]
                    .words
                    .iter()
                    .filter_map(|word| word.strip_prefix("needs:"))
                    .map(str::to_owned)
                    .collect();
                let need = needs.get(self.random.below(needs.len().max(1))).cloned().unwrap_or(format!("u{unit}"));
                self.state.files.insert(format!("in/{need}.txt"), format!("in{value}"));
                format!("in/{need}.txt = \"in{value}\", for {source} of u{unit}")
            }
            _ => {
                self.state.files.insert(format!("in/u{unit}.txt"), format!("in{value}"));
                format!("in/u{unit}.txt = \"in{value}\"")
            }
        }
    }

    /// An edit while the engine works: of what somebody else may change then.
    fn edit_now(&mut self) -> String {
        match self.random.below(4) {
            0 => self.edit(),
            1 => self.made_or_removed(),
            // What a load reads, edited from outside during the run: it may count in the next run.
            2 => self.edit_read(),
            _ => {
                let (dir, entry) = (self.random.pick(&DIRS), self.random.pick(&ENTRIES));
                self.state.dirs.insert(dir);
                self.toggle(format!("dirs/{dir}/{entry}"), String::new())
            }
        }
    }

    fn step(&mut self) -> Result<(), String> {
        let kind = self.random.kind();
        self.counts.steps[kind] += 1;
        let jobs = 1 + self.random.below(3);
        let number = self.steps.len();
        let mut note = |what: String| self.steps.push(format!("{number:>3} {}: {what}", KINDS[kind].0));
        match kind {
            0 => {
                note(format!("--jobs {jobs}"));
                self.run(&[], jobs)
            }
            1 => {
                let some = self.some();
                self.steps.push(format!("{number:>3} run some: {some:?} --jobs {jobs}"));
                self.run(&some, jobs)
            }
            2 => {
                // Half of the edits change what a unit's load reads.
                let what = if self.random.below(2) == 0 { self.edit_read() } else { self.edit() };
                self.steps.push(format!("{number:>3} edit: {what}"));
                self.changed(number);
                Ok(())
            }
            3 => {
                let (after, state) = self.before[self.random.below(self.before.len())].clone();
                self.state = state;
                let when = after.map_or("at the start".to_owned(), |after| format!("after step {after}"));
                self.steps.push(format!("{number:>3} undo: as {when}"));
                self.changed(number);
                Ok(())
            }
            4 => {
                let what = self.made_or_removed();
                self.steps.push(format!("{number:>3} made or removed: {what}"));
                self.changed(number);
                Ok(())
            }
            5 => {
                let what = self.option();
                self.steps.push(format!("{number:>3} option: {what}"));
                self.changed(number);
                Ok(())
            }
            6 => {
                let some = self.some();
                self.steps.push(format!("{number:>3} status: {some:?}"));
                self.counts.statuses += 1;
                let said = self.engine("status", &some, jobs);
                if said.code != Some(0) {
                    return Err(format!("status did not end well ({:?}):\n{}", said.code, said.errors));
                }
                self.check(&said, Check::Status)?;
                if std::env::var_os("LOAD_SEARCH_PLANT").is_some()
                    && let Some(what) = self.plant(&said)
                {
                    self.steps.push(format!("{number:>3} planted after the status: {what}"));
                }
                self.steps.push(format!("{number:>3} run after the status: {some:?} --jobs {jobs}"));
                let unplaced = self.behind_unplaced(&said);
                match self.run_said(&some, jobs)? {
                    Some(ran) => self.as_said(&said, &ran, &unplaced),
                    None => Ok(()),
                }
            }
            7 => {
                let mut words = self.some();
                self.steps.push(format!("{number:>3} force: {words:?} --jobs {jobs}"));
                words.push("--force".to_owned());
                self.run(&words, jobs)
            }
            8 => self.fails(number, jobs),
            9 => {
                let (some, after) = (self.some(), self.random.below(1500));
                self.steps.push(format!("{number:>3} killed: {some:?} --jobs {jobs}, after {after} ms"));
                self.counts.runs += 1;
                let (logs, outs) = (self.logs(), self.outs());
                let mut child = self.start("run", &some, jobs);
                std::thread::sleep(Duration::from_millis(after as u64));
                // By its own process ID, and by no name.
                let _ = child.kill();
                let done = finish(child);
                let said = self.said(done, logs, outs);
                if said.errors.contains("the plug-in or the load program did not end") {
                    Err(said.errors)
                } else {
                    Ok(())
                }
            }
            10 => {
                let (some, after) = (self.some(), self.random.below(400));
                self.counts.runs += 1;
                let (logs, outs) = (self.logs(), self.outs());
                let child = self.start("run", &some, jobs);
                std::thread::sleep(Duration::from_millis(after as u64));
                let what = self.edit_now();
                self.changed(number);
                self.steps
                    .push(format!("{number:>3} edited during a run: {some:?} --jobs {jobs}, after {after} ms {what}"));
                let done = finish(child);
                let said = self.said(done, logs, outs);
                // The run may have seen the project before the edit and after it: the next run is checked.
                match said.code {
                    Some(0 | 1) => Ok(()),
                    Some(2) if said.errors.contains(TOO_EARLY) => {
                        self.counts.too_early += 1;
                        Ok(())
                    }
                    code => Err(format!("the engine did not end well ({code:?}):\n{}", said.errors)),
                }
            }
            _ => self.mute(number, jobs),
        }
    }

    /// A run whose plug-in says nothing when the engine starts it anew in that run, as the load did not hold: the run ends
    /// with the engine's error once the time for the greeting is over, and never waits for good. Where the load holds, the
    /// plug-in starts once, and the run ends well. Nothing is compared.
    fn mute(&mut self, number: usize, jobs: usize) -> Result<(), String> {
        let some = self.some();
        self.steps.push(format!("{number:>3} mute at a second start: {some:?} --jobs {jobs}"));
        self.counts.runs += 1;
        let root = self.root();
        fs::write(root.join("mute.txt"), "").unwrap();
        let _ = fs::remove_file(root.join("state/greeted"));
        let (logs, outs) = (self.logs(), self.outs());
        let mut command = self.state.command(&root, &self.store(), "run", &some, jobs);
        command.env("INCREMENTAL_GREETING_S", "5");
        let done = finish(spawn(command));
        let said = self.said(done, logs, outs);
        let _ = fs::remove_file(root.join("mute.txt"));
        let _ = fs::remove_file(root.join("state/greeted"));
        match said.code {
            Some(0 | 1) if !said.second => {
                self.counts.mute_quiet += 1;
                Ok(())
            }
            Some(2) if said.errors.contains("did not say which plug-in it is within 5 s of its") => {
                self.counts.mute_ended += 1;
                Ok(())
            }
            code => Err(format!(
                "the plug-in says nothing at its second start, and the run did not end with the engine's error about \
                 it ({code:?}):\n{}",
                said.errors
            )),
        }
    }

    /// A run in which a unit fails: one that may fail gets its file, or the plug-in ends as it runs a unit.
    fn fails(&mut self, number: usize, jobs: usize) -> Result<(), String> {
        let some = self.some();
        let can_fail: Vec<String> = (0..self.state.units.len())
            .map(|unit| format!("u{unit}"))
            .filter(|unit| self.state.has(unit, "fails"))
            .map(|unit| format!("fail/{unit}"))
            .chain(self.state.maker().iter().flat_map(|_| ITEMS.map(|item| format!("fail/{item}"))))
            .collect();
        if !can_fail.is_empty() && self.random.below(3) > 0 {
            let path = can_fail[self.random.below(can_fail.len())].clone();
            self.state.files.insert(path.clone(), String::new());
            self.changed(number);
            self.steps.push(format!("{number:>3} fails: {path} made, run {some:?} --jobs {jobs}"));
            return self.run(&some, jobs);
        }
        let unit = self.random.below(self.state.units.len());
        let crash = self.root().join(format!("crash/u{unit}"));
        fs::create_dir_all(crash.parent().unwrap()).unwrap();
        fs::write(&crash, "").unwrap();
        self.steps.push(format!("{number:>3} fails: the plug-in ends as it runs u{unit}, run {some:?} --jobs {jobs}"));
        self.counts.runs += 1;
        let said = self.engine("run", &some, jobs);
        let _ = fs::remove_file(&crash);
        match said.code {
            // The plug-in did not run u{unit}, so the run is an ordinary one.
            Some(0 | 1) => self.check(&said, Check::Run),
            Some(2) => Ok(()),
            code => Err(format!("the engine did not end well ({code:?}):\n{}", said.errors)),
        }
    }
}

/// A seed of the search, with three things that the search makes of it: `+` (`shaped`) puts a circle of three units into the
/// project ([`State::shape`]), `-` (`none_says`) has no unit say where it writes, as a plug-in may, and `*` (`leaves`) has
/// units leave files behind that others read.
#[derive(Clone, Copy, PartialEq, Eq, PartialOrd, Ord)]
struct Seed {
    number: u64,
    shaped: bool,
    none_says: bool,
    leaves: bool,
}

impl Seed {
    /// As the search takes it. Of each four seeds one has the circle and another one has units that leave files, and of each
    /// three one has no unit that says where it writes, so that the first eight seeds have each, apart and together.
    fn of_search(number: u64) -> Self {
        Self { number, shaped: number % 4 == 1, none_says: number % 3 == 2, leaves: number % 4 == 3 }
    }

    /// The project at its start, and the source of what the steps draw after it.
    fn state(self) -> (State, Random) {
        NONE_SAYS.with(|cell| cell.set(self.none_says));
        LEAVES.with(|cell| cell.set(self.leaves));
        let mut random = Random(self.number);
        let mut state = State::new(&mut random);
        if self.shaped {
            state.shape();
        }
        (state, random)
    }
}

impl std::fmt::Display for Seed {
    fn fmt(&self, out: &mut std::fmt::Formatter) -> std::fmt::Result {
        let marks = [(self.shaped, "+"), (self.none_says, "-"), (self.leaves, "*")];
        let marks: String = marks.iter().filter(|(is_so, _)| *is_so).map(|(_, mark)| *mark).collect();
        write!(out, "{}{marks}", self.number)
    }
}

impl FromStr for Seed {
    type Err = String;

    /// `175`, `175-`, `5+`, `5+-`, `3*`: the number, and after it the marks that the search prints.
    fn from_str(text: &str) -> Result<Self, String> {
        let marks = text.trim_start_matches(|letter: char| letter.is_ascii_digit());
        let number = text[..text.len() - marks.len()].parse().map_err(|_| format!("no seed: {text}"))?;
        if marks.chars().any(|mark| !"+-*".contains(mark)) {
            return Err(format!("no seed: {text}"));
        }
        let [shaped, none_says, leaves] = ['+', '-', '*'].map(|mark| marks.contains(mark));
        Ok(Self { number, shaped, none_says, leaves })
    }
}

/// Runs a sequence of steps on a new project. Gives what it did, and the first fault that it found.
fn sequence(seed: Seed, steps: usize) -> (Counts, Result<(), String>) {
    // A replay can run one seed at once with and without units that say where they write ([`replay`]).
    let dir = std::env::temp_dir().join(format!("load-search-{}-{seed}", std::process::id()));
    let _ = fs::remove_dir_all(&dir);
    let (state, random) = seed.state();
    let mut search = Search {
        dir: dir.clone(),
        random,
        state: state.clone(),
        before: vec![(None, state)],
        steps: Vec::new(),
        counts: Counts::default(),
        early: BTreeMap::new(),
        placed: BTreeSet::new(),
    };
    fs::create_dir_all(search.root()).unwrap();
    search.state.put(&search.root());
    let pipeline = search.state.pipeline();
    let mut result = Ok(());
    for _ in 0..steps {
        if let Err(why) = search.step() {
            let steps = search.steps.join("\n");
            result = Err(format!(
                "seed {seed}: {why}\nthe project at its start:\n{pipeline}the steps:\n{steps}\nleft in {}",
                dir.display()
            ));
            break;
        }
    }
    search.counts.sequences = 1;
    let _ = wait_for_programs(&search.root());
    for project in fs::read_dir(&dir).into_iter().flatten().flatten().map(|entry| entry.path().join("project")) {
        end_workers(&project);
    }
    if result.is_ok() {
        let _ = fs::remove_dir_all(&dir);
    }
    (search.counts, result)
}

/// Runs sequences from the seed `first` on, in so many threads, until the time is over, so many sequences ran, or one found
/// a fault where `go_on` is not set. Gives the counts, and each seed that found a fault with what it found.
fn search(
    first: u64,
    threads: usize,
    steps: usize,
    until: Instant,
    most: u64,
    go_on: bool,
) -> (Counts, Vec<(u64, String)>) {
    let (next, stop) = (AtomicU64::new(first), AtomicBool::new(false));
    let all = Mutex::new((Counts::default(), Vec::new()));
    std::thread::scope(|scope| {
        for _ in 0..threads {
            scope.spawn(|| {
                while !stop.load(Ordering::Relaxed) && Instant::now() < until {
                    let seed = next.fetch_add(1, Ordering::Relaxed);
                    if seed >= first.saturating_add(most) {
                        break;
                    }
                    let seed = Seed::of_search(seed);
                    let (counts, found) = sequence(seed, steps);
                    let (runs, kept, loads) = (counts.runs, counts.kept_on_a_layer, counts.loads);
                    let how = if found.is_ok() { "nothing found" } else { "FOUND A FAULT" };
                    println!("seed {seed}: {runs} runs, {kept} units kept on a layer, {loads} loads; {how}");
                    let mut all = all.lock().unwrap();
                    all.0.add(&counts);
                    if let Err(why) = found {
                        all.1.push((seed.number, why));
                        stop.store(!go_on, Ordering::Relaxed);
                    }
                }
            });
        }
    });
    let (counts, mut found) = all.into_inner().unwrap();
    found.sort();
    (counts, found)
}

/// Each seed of the list `175,131-,5+-` ([`Seed`]), each in a thread of its own.
fn replay(seeds: &str, steps: usize) -> (Counts, Vec<(u64, String)>) {
    let all = Mutex::new((Counts::default(), Vec::new()));
    std::thread::scope(|scope| {
        for seed in seeds.split(',').map(str::trim).filter(|seed| !seed.is_empty()) {
            let all = &all;
            scope.spawn(move || {
                let seed: Seed = seed.parse().expect("a seed");
                let (counts, found) = sequence(seed, steps);
                let how = if found.is_ok() { "nothing found" } else { "FOUND A FAULT" };
                println!("seed {seed}: {} runs, {} units kept on a layer; {how}", counts.runs, counts.kept_on_a_layer);
                let mut all = all.lock().unwrap();
                all.0.add(&counts);
                if let Err(why) = found {
                    // At once: a thread that panics later would keep it from the end of the test.
                    println!("FOUND as {seed}:\n{why}\n");
                    all.1.push((seed.number, format!("(as {seed}) {why}")));
                }
            });
        }
    });
    let (counts, mut found) = all.into_inner().unwrap();
    found.sort();
    (counts, found)
}

fn number<T: FromStr>(name: &str, default: T) -> T {
    let Ok(text) = std::env::var(name) else { return default };
    text.parse().unwrap_or_else(|_| panic!("{name} is no number: {text}"))
}

/// Seeds 1 to 8: seeds 1 and 5 have the circle of seed 175 ([`State::shape`]), and seeds 2, 5 and 8 have no unit that says
/// where it writes. A run that does not end within [`DEADLINE`] is a fault of its seed.
#[test]
fn what_the_engine_keeps_is_what_a_run_from_nothing_gives() {
    let (counts, found) = search(1, 4, 8, Instant::now() + DEADLINE, 8, false);
    println!("{}; runs without an end: {}", counts.text(), NO_END.load(Ordering::Relaxed));
    // A search that compared nothing found nothing.
    assert!(counts.checks > 0 && counts.sequences == 8, "{}", counts.text());
    assert!(found.is_empty(), "{}", found[0].1);
}

/// A seed of the search that found a fault once, as a test of its own. The project that the seed makes has to be `project`
/// still: a change of the search would take the case away without a word.
fn seed_case(seed: &str, project: &str) {
    let seed: Seed = seed.parse().expect("a seed");
    assert_eq!(seed.state().0.pipeline(), project, "the search makes another project of seed {seed} now");
    let (_, found) = sequence(seed, 20);
    if let Err(why) = found {
        panic!("{why}");
    }
}

/// u2 and u3 list `gen`, and u4 needs u2 and writes in `gen`; no unit says where it writes. From the commit that brought
/// `Today::unlayered` on, until a unit that ran in a run started again in it only once, no build of it from nothing ended:
/// u2 was held back as one that may see another listing, decided again and kept, u3 and u4 after it ran again, and u4's
/// write made u2 late again.
#[test]
fn a_unit_that_lists_where_a_unit_after_it_writes_ends_the_run_seed_175() {
    seed_case(
        "175-",
        "u0=p2;q:rand;q:lazy;q:varfile;free;makes\nu1=p2;q:rand;needs:u0\nu2=p1;q:gen;needs:u1;free\n\
         u3=p0;e:lazy;e:var;q:gen;needs:u1;needs:u2\nu4=p0;q:out:u2;e:hidfile;needs:u2;writes\n",
    );
}

/// u1 lists `gen` and writes there itself, and u2 lists it too. A run of the steps of the seed did not end.
#[test]
fn a_unit_that_lists_where_it_writes_itself_ends_the_run_seed_131() {
    seed_case(
        "131-",
        "u0=p1;e:cache:b;q:hidfile;q:lazy;makes\nu1=p1;q:gen;q:gen;needs:u0;free;writes\nu2=p0;q:gen;q:cache:b;needs:u0;free\n\
         u3=p0;q:opt:a;e:out:u2;needs:u2;fails\n",
    );
}

/// u2 and u3 list `gen`, u3 and u4 write there, and u4 needs u2. No build from nothing ended.
#[test]
fn two_units_that_list_where_others_write_end_the_run_seed_545() {
    seed_case(
        "545-",
        "u0=p1;e:lazy;e:lazy;e:opt:a;via;writes\nu1=p2;q:out:u0;via\n\
         u2=p0;q:out:u0;q:gen;e:out:u0;needs:u0;needs:u1;fails;free\nu3=p0;q:gen;needs:u1;writes\n\
         u4=p0;q:cache:b;q:varfile;q:varfile;needs:u2;writes\n",
    );
}

/// The circle of seed 175 from nothing, and then runs in which nobody changes anything. Each run ends, a unit that ran in a
/// run starts once more in it at most, and a run comes in which nothing starts, and the run after it starts nothing either.
/// The seed's u0 and u1 read `rand`, which is another text in each process: without that, nothing changes between runs.
#[test]
fn the_circle_of_seed_175_gets_quiet_in_the_runs_after_the_first() {
    let (mut state, _) = "175-".parse::<Seed>().expect("a seed").state();
    state.units.iter_mut().for_each(|unit| unit.words.retain(|word| !word.ends_with(":rand")));
    assert_eq!(
        state.pipeline(),
        "u0=p2;q:lazy;q:varfile;free;makes\nu1=p2;needs:u0\nu2=p1;q:gen;needs:u1;free\n\
         u3=p0;e:lazy;e:var;q:gen;needs:u1;needs:u2\nu4=p0;q:out:u2;e:hidfile;needs:u2;writes\n",
    );
    let dir = std::env::temp_dir().join(format!("load-quiet-{}", std::process::id()));
    let _ = fs::remove_dir_all(&dir);
    let (root, store) = (dir.join("project"), dir.join("store"));
    fs::create_dir_all(&root).unwrap();
    state.put(&root);
    let mut ran: Vec<Vec<String>> = Vec::new();
    for number in 1..=6 {
        let (code, printed, errors) = finish(spawn(state.command(&root, &store, "run", &[], 2)));
        wait_for_programs(&root).unwrap();
        end_workers(&root);
        println!("run {number} ({code:?}):\n{printed}{errors}");
        assert!(matches!(code, Some(0 | 1)), "run {number} did not end well ({code:?}):\n{errors}");
        ran.push(ends(&printed).into_iter().filter(|(_, word)| word == "ran").map(|(unit, _)| unit).collect());
        let (status, said, _) = finish(spawn(state.command(&root, &store, "status", &[], 1)));
        println!("status after run {number} ({status:?}):\n{said}");
        if ran.len() >= 2 && ran.iter().rev().take(2).all(Vec::is_empty) {
            break;
        }
    }
    println!("units that ran in each run: {ran:?}");
    assert!(ran.len() >= 2 && ran.iter().rev().take(2).all(Vec::is_empty), "never quiet: {ran:?}");
    fs::remove_dir_all(&dir).unwrap();
}

/// The load reads the output of a unit, and that unit runs again in the run: an answer that rests on the load has to be the
/// one of the new output. The search found this as a wrong keep of the held load, which is no more.
#[test]
fn an_answer_on_the_load_that_read_an_output_which_a_unit_of_the_run_writes_anew_is_not_kept() {
    let dir = std::env::temp_dir().join(format!("load-search-output-{}", std::process::id()));
    let _ = fs::remove_dir_all(&dir);
    let (root, store) = (dir.join("project"), dir.join("store"));
    let words = ["q:out:u0", "needs:u0"].map(str::to_owned).to_vec();
    let units = vec![Spec { param: "p0".to_owned(), words: Vec::new() }, Spec { param: "p1".to_owned(), words }];
    let files = BTreeMap::from([("in/u0.txt".to_owned(), "one".to_owned())]);
    let (dirs, hidden) = (BTreeSet::new(), "h0".to_owned());
    let state = State { units, files, dirs, variable: None, hidden, give: 0, accept: false, load: true };
    state.put(&root);
    let run = || {
        let (code, printed, errors) = finish(spawn(state.command(&root, &store, "run", &[], 1)));
        assert_eq!(code, Some(0), "{errors}");
        ends(&printed)
    };
    run();
    assert_eq!(run()["u1"], "kept", "nothing changed");
    fs::write(root.join("in/u0.txt"), "two").unwrap();
    let said = run();
    assert_eq!(said["u0"], "ran");
    let out = text(&root.join("out/u1.txt"));
    assert!(out.contains("two"), "u1 {}, with the output of u0 from before: {out:?}", said["u1"]);
    fs::remove_dir_all(dir).unwrap();
}

/// A project of `loadgen-plugin` for one case of a load that does not hold in a run, in a directory of its own.
struct Case {
    dir: PathBuf,
    state: State,
}

impl Case {
    /// Units `u0`, `u1`, … with these params and words, each with `in/<unit>.txt` that holds `in`.
    fn new(name: &str, units: &[(&str, &[&str])]) -> Self {
        let dir = std::env::temp_dir().join(format!("load-case-{name}-{}", std::process::id()));
        let _ = fs::remove_dir_all(&dir);
        let spec = |(param, words): &(&str, &[&str])| Spec {
            param: (*param).to_owned(),
            words: words.iter().map(|word| (*word).to_owned()).collect(),
        };
        let files = (0..units.len()).map(|unit| (format!("in/u{unit}.txt"), "in".to_owned())).collect();
        let units = units.iter().map(spec).collect();
        let state = State {
            units,
            files,
            dirs: BTreeSet::new(),
            variable: None,
            hidden: "h0".to_owned(),
            give: 0,
            accept: false,
            load: true,
        };
        let case = Self { dir, state };
        fs::create_dir_all(case.root()).unwrap();
        case.state.put(&case.root());
        case
    }

    fn root(&self) -> PathBuf {
        self.dir.join("project")
    }

    fn start(&self) -> Child {
        spawn(self.state.command(&self.root(), &self.dir.join("store"), "run", &[], 1))
    }

    /// Sets the input of a unit.
    fn input(&mut self, unit: usize, text: &str) {
        self.state.files.insert(format!("in/u{unit}.txt"), text.to_owned());
        self.state.put(&self.root());
    }

    /// Waits for a run of all units, which has to end well, and its programs: how each unit ended, and standard error.
    fn end(&self, child: Child) -> (BTreeMap<String, String>, String) {
        let (code, printed, errors) = finish(child);
        wait_for_programs(&self.root()).unwrap();
        assert_eq!(code, Some(0), "{errors}");
        (ends(&printed), errors)
    }

    fn run(&self) -> (BTreeMap<String, String>, String) {
        self.end(self.start())
    }

    /// A run in which loadgen waits at each of these hooks (`state/hook-<name>`) until all wait, while `edit` is made.
    fn run_at(&mut self, hooks: &[&str], edit: impl FnOnce(&mut Self)) -> (BTreeMap<String, String>, String) {
        for hook in hooks {
            fs::write(self.root().join(format!("state/hook-{hook}")), "").unwrap();
        }
        let (child, began) = (self.start(), Instant::now());
        for hook in hooks {
            let at = self.root().join(format!("state/at-{hook}"));
            while !at.exists() {
                assert!(began.elapsed() < DEADLINE, "loadgen did not wait at {hook}");
                std::thread::sleep(Duration::from_millis(1));
            }
        }
        edit(self);
        for hook in hooks {
            fs::write(self.root().join(format!("state/go-{hook}")), "").unwrap();
        }
        self.end(child)
    }

    /// Gives a unit another param and other words.
    fn words(&mut self, unit: usize, param: &str, words: &[&str]) {
        let words = words.iter().map(|word| (*word).to_owned()).collect();
        self.state.units[unit] = Spec { param: param.to_owned(), words };
        self.state.put(&self.root());
    }

    /// What `out/<unit>.txt` holds.
    fn out(&self, unit: usize) -> String {
        text(&self.root().join(format!("out/u{unit}.txt")))
    }

    /// How many times the plug-in itself answered the param of a unit (`state/asked.log`).
    fn asked(&self, unit: usize) -> usize {
        let log = fs::read_to_string(self.root().join("state/asked.log")).unwrap_or_default();
        log.lines().filter(|line| *line == format!("u{unit}")).count()
    }

    /// Two runs, and then one where nothing changed, in which u1 is kept on its layer: the plug-in is not asked its param. A
    /// repair that kept no layer would pass the rest of a test.
    ///
    /// What was written within a tick of the clock before a look can change again and keep its time, so nothing is known of it.
    /// In a release build a run is over sooner than that.
    fn kept_on_its_layer(&self) {
        self.run();
        std::thread::sleep(Duration::from_millis(70));
        self.run();
        std::thread::sleep(Duration::from_millis(70));
        let asked = self.asked(1);
        let (said, errors) = self.run();
        assert_eq!((said["u1"].as_str(), self.asked(1)), ("kept", asked), "nothing changed: {errors}");
    }

    /// What `out/<unit>.txt` has to hold, where the only source of its param is the output of the unit `of` as it is now.
    fn made_from(&self, unit: usize, of: usize) -> String {
        let spec = &self.state.units[unit];
        let input = text(&self.root().join(format!("in/u{unit}.txt")));
        format!("{}[{}]|{}\n{input}", spec.param, spec.words.join(";"), self.out(of))
    }

    /// What `out/<unit>.txt` holds after a build from nothing, in a new directory with an empty store. The first run there
    /// starts a plug-in before any output is there, and a unit may run on what it read then, so the second run counts.
    fn built_from_nothing(&self, unit: usize) -> String {
        let fresh = Self { dir: self.dir.join("fresh"), state: self.state.clone() };
        fs::create_dir_all(fresh.root()).unwrap();
        fresh.state.put(&fresh.root());
        fresh.run();
        fresh.run();
        fresh.out(unit)
    }
}

impl Drop for Case {
    fn drop(&mut self) {
        let _ = fs::remove_dir_all(&self.dir);
    }
}

/// u1 needs u0, and its param is the output of u0 as the load and the plug-in read it at their start. u0 writes it anew in
/// the run. Both give the same answer, and only the look at what the load read sees the change: u1 runs in this run, after
/// u0, and gives what a build from nothing gives (seed 11 of the search).
#[test]
fn a_keep_on_the_load_does_not_stand_where_a_unit_of_the_run_wrote_what_the_load_read() {
    let mut case = Case::new("needs", &[("p0", &[]), ("p1", &["e:out:u0", "needs:u0"])]);
    case.run();
    case.run();
    assert_eq!(case.run().0["u1"], "kept", "nothing changed");
    case.input(0, "two");
    let (said, errors) = case.run();
    assert_eq!((said["u0"].as_str(), said["u1"].as_str()), ("ran", "ran"), "{errors}");
    assert_eq!(case.out(1), case.made_from(1, 0), "{errors}");
    assert_eq!(case.out(1), case.built_from_nothing(1));
}

/// The same, where u1 does not need u0, so that it is decided before u0 writes: it still runs in this run.
#[test]
fn a_keep_on_the_load_does_not_stand_where_a_unit_decided_beside_it_wrote_what_the_load_read() {
    let mut case = Case::new("beside", &[("p0", &[]), ("p1", &["e:out:u0"])]);
    case.run();
    case.run();
    assert_eq!(case.run().0["u1"], "kept", "nothing changed");
    case.input(0, "two");
    let (said, errors) = case.run();
    assert_eq!(said["u1"], "ran", "{errors}");
    assert_eq!(case.out(1), case.made_from(1, 0), "{errors}");
}

/// The engine puts an older output of u0 back in the run, which the load read as it was before: u1 runs.
#[test]
fn a_keep_on_the_load_does_not_stand_where_the_engine_put_back_what_the_load_read() {
    let mut case = Case::new("restored", &[("p0", &[]), ("p1", &["e:out:u0", "needs:u0"])]);
    case.run();
    case.input(0, "two");
    // Each unit gets a record for each input of u0. The last of these runs starts a plug-in that reads the output anew.
    case.run();
    case.run();
    assert_eq!(case.out(1), case.made_from(1, 0));
    case.input(0, "in");
    let (said, errors) = case.run();
    assert_eq!(said["u1"], "ran", "{errors}");
    assert_eq!(case.out(1), case.made_from(1, 0), "{errors}");
}

/// Somebody edits the output of u0 while a run goes on, after the load read it. That may count only in the next run, as
/// for each other file. After the next run u0 has its own output again, and u1 what is made from it.
#[test]
fn an_edit_of_what_the_load_read_while_a_run_goes_on_counts_at_the_latest_in_the_next_run() {
    let units: [(&str, &[&str]); 3] =
        [("p0", &[]), ("p1", &["e:out:u0", "needs:u0"]), ("p2", &["e:rand", "pause", "needs:u1"])];
    let case = Case::new("edited", &units);
    case.run();
    let made = case.out(0);
    fs::write(case.root().join("pause.txt"), "").unwrap();
    let child = case.start();
    let (paused, began) = (case.root().join("state/paused"), Instant::now());
    while !paused.exists() {
        assert!(began.elapsed() < DEADLINE, "u2 did not run");
        std::thread::sleep(Duration::from_millis(1));
    }
    fs::write(case.root().join("out/u0.txt"), "edited").unwrap();
    fs::write(case.root().join("go"), "").unwrap();
    case.end(child);
    let (said, errors) = case.run();
    assert_eq!(case.out(0), made, "{said:?} {errors}");
    assert_eq!(case.out(1), case.made_from(1, 0), "{said:?} {errors}");
}

/// u2 needs u1, which needs u0. u0 writes anew what the load read, and u2's own input was edited in the same step: in the
/// first pass u1 is kept on the load and u2 runs on u1's output from before. Once the load does not hold, u1 runs, and u2
/// is decided again on u1's new output and runs once more: no output made from the old one is left.
#[test]
fn a_unit_that_ran_on_the_output_of_a_keep_on_the_load_runs_again_once_that_keep_falls() {
    let units: [(&str, &[&str]); 3] =
        [("p0", &[]), ("p1", &["e:out:u0", "needs:u0"]), ("p2", &["q:out:u1", "needs:u1"])];
    let mut case = Case::new("behind", &units);
    case.run();
    case.run();
    case.input(0, "two");
    case.input(2, "y");
    let (said, errors) = case.run();
    assert_eq!((said["u1"].as_str(), said["u2"].as_str()), ("ran", "ran"), "{errors}");
    assert_eq!(case.out(1), case.made_from(1, 0), "{errors}");
    assert_eq!(case.out(2), case.made_from(2, 1), "{errors}");
}

/// Several outputs that the load reads are made one after the other, so the units are decided again after each, and a pass
/// can end before it comes to u4, which an earlier one ran. An empty store has nothing to keep, so the run says "ran" of
/// each unit (seed 71 of the search).
#[test]
fn a_unit_that_an_earlier_pass_ran_is_told_so_where_a_pass_between_did_not_come_to_it() {
    let units: [(&str, &[&str]); 5] = [
        ("p2", &["e:hidfile", "e:lazy", "via"]),
        ("p2", &["q:out:u0", "e:out:u0", "q:lazy", "needs:u0", "writes"]),
        ("p0", &["e:var", "e:out:u1", "q:lazy", "needs:u1"]),
        ("p1", &["q:hid", "q:hid", "q:lazy", "needs:u0", "free"]),
        ("p1", &["e:lazy", "needs:u1", "via", "free", "writes"]),
    ];
    let case = Case::new("between", &units);
    let (said, errors) = case.run();
    assert!(errors.matches("load: the units are decided again").count() >= 1, "there was one pass: {errors}");
    assert!(said.len() == units.len() && said.values().all(|word| word == "ran"), "{said:?} {errors}");
}

/// The load reads an output that is another one each time that it is made, as one with a time in it. Who makes it starts once
/// in a run, so the run loads the project once more, and what u1 makes from the load is made from what is there at the end.
#[test]
fn a_load_that_reads_what_is_another_one_each_time_settles_in_each_run() {
    let mut case = Case::new("never", &[("p0", &["e:rand"]), ("p1", &["e:out:u0", "needs:u0"])]);
    let loads = |case: &Case| text(&case.root().join("state/loads.log")).lines().count();
    for number in 1..=3 {
        let before = loads(&case);
        case.input(0, &format!("in {number}"));
        let (said, errors) = case.run();
        let count = loads(&case) - before;
        assert!(count <= 3 && said["u0"] == "ran", "run {number}: {count} loads: {errors}");
        assert_eq!(case.out(1), case.made_from(1, 0), "run {number}: {errors}");
    }
}

/// The load reads the output of each of these units, and each is made from what the load read of the one before it. All are
/// kept until the load says something else, so each starts in another pass, and the project would be loaded once more for
/// each. The run does that three times and ends with an error: what it made last was not read. The next run goes on there.
#[test]
fn a_load_that_does_not_settle_soon_ends_the_run_with_an_error() {
    let units: [(&str, &[&str]); 6] = [
        ("p0", &[]),
        ("p1", &["e:out:u0"]),
        ("p2", &["e:out:u1"]),
        ("p3", &["e:out:u2"]),
        ("p4", &["e:out:u3"]),
        ("p5", &["e:out:u4"]),
    ];
    let mut case = Case::new("chain", &units);
    let fits = |case: &Case| (1..6).all(|unit| case.out(unit) == case.made_from(unit, unit - 1));
    for _ in 0..8 {
        let (code, _, _) = finish(case.start());
        wait_for_programs(&case.root()).unwrap();
        if code == Some(0) && fits(&case) {
            break;
        }
    }
    case.run();
    assert!(fits(&case), "it does not settle at all");
    case.input(0, "two");
    let before = text(&case.root().join("state/loads.log")).lines().count();
    let (code, _, errors) = finish(case.start());
    wait_for_programs(&case.root()).unwrap();
    let count = text(&case.root().join("state/loads.log")).lines().count() - before;
    assert!(code == Some(2) && (4..=5).contains(&count), "{code:?} after {count} loads: {errors}");
    assert!(errors.contains(TOO_EARLY) && errors.contains("the units are decided again: u"), "{errors}");
    let (_, errors) = case.run();
    assert!(fits(&case), "{errors}");
}

/// u1 says `free`: loadgen answers its param from the words that it read at its start, and that answer rests on
/// `pipeline.txt`, not on the load. The words of u1 change after loadgen read them and before the load program and the
/// engine look at them. The engine may keep u1 in that run, as for each edit while a run goes on, but no layer may pair the
/// old param with its look at the new words: the next run gives what a build from nothing gives (seed 110214 of the search).
#[test]
fn a_layer_does_not_pair_what_the_plugin_read_at_its_start_with_a_look_after_an_edit() {
    let mut case = Case::new("start", &[("p1", &["q:lazy"]), ("p0", &["q:lazy", "needs:u0", "free"])]);
    case.kept_on_its_layer();
    let (said, errors) =
        case.run_at(&["after-load", "load-program"], |case| case.words(1, "p0", &["q:hid", "needs:u0"]));
    assert!(!errors.contains("load: nothing that rests on it is kept"), "the load did not hold: {errors}");
    // The edit came while the run went on, after the plug-in read the words: it counts in the next run.
    assert_eq!(said["u1"], "kept", "{errors}");
    let (said, errors) = case.run();
    assert_eq!(case.out(1), case.built_from_nothing(1), "u1 {}: {errors}", said["u1"]);
    assert_eq!(said["u1"], "ran", "{errors}");
}

/// The same, where the load program reads the new words too: the load does not hold, and loadgen starts anew in the run.
/// No layer of the old process holds after that.
#[test]
fn a_layer_of_the_old_process_does_not_hold_after_the_plugin_starts_anew() {
    let mut case = Case::new("anew", &[("p1", &["q:lazy"]), ("p0", &["q:lazy", "needs:u0", "free"])]);
    case.kept_on_its_layer();
    let (said, errors) =
        case.run_at(&["after-load", "load-program-read"], |case| case.words(1, "p0", &["q:hid", "needs:u0"]));
    assert!(errors.contains("load: nothing that rests on it is kept"), "the load held: {errors}");
    assert_eq!(said["u1"], "ran", "u1 rests on the load now, and runs in the second pass: {errors}");
    let (said, errors) = case.run();
    assert_eq!(case.out(1), case.built_from_nothing(1), "u1 {}: {errors}", said["u1"]);
}

/// How long a planted edit comes before the engine goes on: more than the tick of the clock and the tick that a layer
/// goes back beside it, so that the edit is surely before each look of the run.
const PLANTED: Duration = Duration::from_millis(50);

/// Two units that say `free`: loadgen answers their params from the words that it read at its start, and those answers rest
/// on `pipeline.txt`. The words of u1 change after loadgen read them and before the engine looks at anything: loadgen reads
/// them before it says which plug-in it is, and the engine waits for that line. The engine may keep u1 in that run, as for
/// each edit while a run goes on, but no layer may pair the old param with its look at the new words: the next run gives
/// what a build from nothing gives. This holds for a program that names a load and for one that does not, since nobody
/// tells the engine whether a program answers from what it read at its start.
#[test]
fn a_layer_does_not_pair_what_a_program_read_before_the_engine_looked_with_a_look_after_an_edit() {
    for load in [true, false] {
        let mut case = Case::new(
            &format!("planted-{load}"),
            &[("p1", &["q:lazy", "free"]), ("p0", &["q:lazy", "needs:u0", "free"])],
        );
        case.state.load = load;
        case.kept_on_its_layer();
        let (said, errors) = case.run_at(&["before-hello"], |case| {
            case.words(1, "p2", &["q:lazy", "needs:u0", "free"]);
            std::thread::sleep(PLANTED);
        });
        assert_eq!(said["u1"], "kept", "with the load {load}, it answered from the old words: {errors}");
        let (said, errors) = case.run();
        assert_eq!(case.out(1), case.built_from_nothing(1), "with the load {load}: u1 {}: {errors}", said["u1"]);
        assert_eq!(said["u1"], "ran", "with the load {load}: {errors}");
    }
}

/// The same edit before loadgen starts costs one run and no more: the run after the one on the new words keeps u1 on its
/// layer without asking loadgen, whether it names a load or not.
#[test]
fn an_edit_before_a_program_starts_costs_one_run() {
    for load in [true, false] {
        let mut case = Case::new(
            &format!("before-{load}"),
            &[("p1", &["q:lazy", "free"]), ("p0", &["q:lazy", "needs:u0", "free"])],
        );
        case.state.load = load;
        case.kept_on_its_layer();
        case.words(1, "p2", &["q:lazy", "needs:u0", "free"]);
        std::thread::sleep(PLANTED);
        let (said, errors) = case.run();
        assert_eq!(said["u1"], "ran", "with the load {load}: {errors}");
        std::thread::sleep(Duration::from_millis(70));
        let asked = case.asked(1);
        let (said, errors) = case.run();
        assert_eq!((said["u1"].as_str(), case.asked(1)), ("kept", asked), "with the load {load}: {errors}");
    }
}

/// `u0` wrote a second output, which `u1` reads, and does not write it any more. The file stays, and from nothing it would not be
/// there. So `u1` is not kept with it: it runs in each run, which names the file, until somebody deletes it.
#[test]
fn a_unit_that_reads_what_another_one_left_is_not_kept() {
    let mut case = Case::new("left", &[("p0", &["writes"]), ("p1", &["free", "q:left:u0", "needs:u0"])]);
    case.kept_on_its_layer();
    let had = case.out(1);
    case.words(0, "p0", &[]);
    for turn in 0..3 {
        let (_, printed, _) = finish(case.start());
        wait_for_programs(&case.root()).unwrap();
        let said = ends(&printed);
        assert_eq!((said["u1"].as_str(), case.out(1) == had), ("ran", true), "run {turn}: {printed}");
        assert_eq!(said["u0"], if turn == 0 { "ran" } else { "kept" }, "run {turn}: {printed}");
        // In the first run it runs since `u0` did.
        let why = "it looked where gen/u0.txt is, which a result of u0 left";
        assert!(turn == 0 || printed.contains(why), "run {turn}: {printed}");
    }
    fs::remove_file(case.root().join("gen/u0.txt")).unwrap();
    case.kept_on_its_layer();
    assert_eq!(case.out(1), case.built_from_nothing(1));
}

/// Seeds from `LOAD_SEARCH_SEED` (1) on, until `LOAD_SEARCH_SECONDS` (3600) are over, or `LOAD_SEARCH_SEQUENCES` ran, in
/// `LOAD_SEARCH_THREADS` (4) threads, with `LOAD_SEARCH_STEPS` (20) steps each. It stops at the first fault, and with
/// `LOAD_SEARCH_GO_ON` set it goes on. One seed again: `LOAD_SEARCH_SEED=<seed> LOAD_SEARCH_SEQUENCES=1`. Some seeds again,
/// at once: `LOAD_SEARCH_SEEDS=175,131,545-` ([`replay`]).
#[test]
#[ignore = "it searches until LOAD_SEARCH_SECONDS are over: runs in a build Job"]
fn a_search_for_a_keep_that_a_run_from_nothing_gives_otherwise() {
    let (first, seconds) = (number("LOAD_SEARCH_SEED", 1), number("LOAD_SEARCH_SECONDS", 3600));
    let (threads, steps, most) =
        (number("LOAD_SEARCH_THREADS", 4), number("LOAD_SEARCH_STEPS", 20), number("LOAD_SEARCH_SEQUENCES", u64::MAX));
    let go_on = std::env::var_os("LOAD_SEARCH_GO_ON").is_some();
    let (counts, found) = match std::env::var("LOAD_SEARCH_SEEDS") {
        Ok(seeds) => replay(&seeds, steps),
        Err(_) => search(first, threads, steps, Instant::now() + Duration::from_secs(seconds), most, go_on),
    };
    println!("from seed {first}: {}; runs without an end: {}", counts.text(), NO_END.load(Ordering::Relaxed));
    for (seed, why) in &found {
        println!("FOUND at seed {seed}, the sequence number {} from seed {first}:\n{why}\n", seed - first + 1);
    }
    assert!(counts.checks > 0, "nothing was compared: {}", counts.text());
    assert!(found.is_empty(), "{} sequences found a fault, the first at seed {}", found.len(), found[0].0);
}
