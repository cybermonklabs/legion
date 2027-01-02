//! A random search for a result that is kept wrongly where outputs are put back and paths lead to them by links (INFRA-9656).
//!
//! Each unit makes its output from what it reads: sources, and outputs of the units before it, by their own path, by a link,
//! by a directory that is a link, by `..` after one, by a link that is pointed elsewhere now and then, or by a second name
//! of the file; and what is in a directory of outputs. The engine answers what is there, or a layer of the plug-in does, or
//! the plug-in anew each time, or the load of the host read it before the run. A unit names what it needs, or only turns out
//! to read it. Between two runs a few random edits come, most of them such that the engine has the older outputs in its
//! store.
//!
//! After each run that ends well, each unit has to have what it makes of what is there now. Then what the last unit has is
//! what a build from nothing gives, since that holds of each unit before it too, and since each unit has its output at one path
//! for ever: none leaves a file that no unit makes any more. So this search can not see what is kept because of such a file
//! (`keep_search.rs` has one). A run that ends with an error, because the load of the host read what the run made anew, is
//! begun again, and one of the next has to end well.
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::drive::{End, drive};
use incremental::message::{Asked, Given, Question, Unit};
use serde_json::json;
use std::collections::{BTreeMap, BTreeSet};
use std::fs;
use std::hash::{DefaultHasher, Hash, Hasher};
use std::os::unix::fs::symlink;
use std::path::Path;
use std::str::FromStr;
use std::sync::Mutex;
use std::sync::atomic::{AtomicBool, AtomicU64, Ordering};
use std::thread::sleep;
use std::time::{Duration, Instant, SystemTime};

struct Random(u64);

impl Random {
    fn below(&mut self, limit: usize) -> usize {
        self.0 = self.0.wrapping_mul(6_364_136_223_846_793_005).wrapping_add(1_442_695_040_888_963_407);
        (self.0 >> 33) as usize % limit
    }

    /// True once in so many times.
    fn once_in(&mut self, times: usize) -> bool {
        self.below(times) == 0
    }
}

/// Who says what is there.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
enum Who {
    Engine,
    /// An answer of the plug-in that says what it rests on.
    Layer,
    /// One that does not say it, and is asked for in each run.
    Plain,
    /// The load of the host, before the run.
    Load,
}

#[derive(Clone, Debug)]
struct Read {
    question: Question,
    who: Who,
}

#[derive(Clone, Debug)]
struct Spec {
    reads: Vec<Read>,
    needs: BTreeSet<usize>,
    /// Whether it writes into the file that is there. Otherwise it puts a new one in its place.
    in_place: bool,
    /// Whether it may never be kept.
    always: bool,
    has_asker: bool,
}

const SOURCES: usize = 3;

/// Where the output of a unit is: the first half of the units in the one directory, and the others in the other.
fn output(count: usize, no: usize) -> String {
    format!("out/d{}/u{no}", usize::from(no >= count.div_ceil(2)))
}

/// A file, what is in a directory by names alone, or with the contents.
fn see(scratch: &Scratch, question: &Question) -> String {
    let inside = |path: &str, has_content: bool| {
        let Ok(entries) = fs::read_dir(scratch.path(path)) else { return "nothing".to_owned() };
        let text = |path: &Path| match fs::read_link(path) {
            Ok(to) => format!("a link to {}", to.display()),
            Err(_) => fs::read_to_string(path).unwrap_or_default(),
        };
        let entries = entries.map(|entry| entry.unwrap().path());
        let mut entries: Vec<String> = entries
            .map(|path| {
                let name = path.file_name().unwrap().to_string_lossy().into_owned();
                if has_content { format!("{name} {}", text(&path)) } else { name }
            })
            .collect();
        entries.sort_unstable();
        entries.join(", ")
    };
    match question {
        Question::File(path) => fs::read_to_string(scratch.path(path)).unwrap_or_else(|_| "nothing".to_owned()),
        Question::Dir(path) => inside(path, false),
        Question::Tree(path) => inside(path, true),
        _ => unreachable!("the units ask nothing else"),
    }
}

fn key(question: &Question) -> String {
    format!("{question:?}")
}

fn made_of(no: usize, texts: &[String]) -> String {
    let mut hasher = DefaultHasher::new();
    texts.hash(&mut hasher);
    format!("u{no} {:08x}", hasher.finish() as u32)
}

struct Project {
    units: Vec<Spec>,
}

/// How often each thing happened, so that a search that finds nothing shows what it tried.
#[derive(Default)]
struct Counts([AtomicU64; 10]);

const COUNTED: [&str; 10] = [
    "runs that end well",
    "runs begun again after the load",
    "units that ran",
    "outputs put back",
    "units kept",
    "units kept in a run that put back what they read by another path",
    "units that turned out to read what was made or put back in their run",
    "runs in which all was kept",
    "sequences",
    "runs that said of a unit that the next one starts it",
];

impl Counts {
    fn add(&self, what: usize, count: usize) {
        self.0[what].fetch_add(count as u64, Ordering::Relaxed);
    }

    fn get(&self, what: usize) -> u64 {
        self.0[what].load(Ordering::Relaxed)
    }

    fn text(&self) -> String {
        COUNTED.iter().enumerate().map(|(at, what)| format!("{what}: {}\n", self.get(at))).collect()
    }
}

impl Project {
    fn new(random: &mut Random) -> Self {
        let count = 3 + random.below(5);
        // Where one of them only turns out to read an output, none runs each time: it would hide what the next run does.
        let all_named = random.once_in(3);
        let units = (0..count).map(|no| Self::unit(random, count, no, all_named)).collect();
        Self { units }
    }

    fn unit(random: &mut Random, count: usize, no: usize, all_named: bool) -> Spec {
        let half = count.div_ceil(2);
        let (mut reads, mut needs) = (Vec::new(), BTreeSet::new());
        for _ in 0..1 + random.below(3) {
            let who = [Who::Engine, Who::Engine, Who::Engine, Who::Layer, Who::Plain, Who::Load][random.below(6)];
            if no == 0 || random.once_in(4) {
                reads.push(Read { question: file(&format!("src/s{}", random.below(SOURCES))), who });
                continue;
            }
            let of = random.below(no);
            let (own, dir) = (output(count, of), usize::from(of >= half));
            let is_late = no >= half;
            let first_dir = if random.once_in(2) { "out/d0" } else { "links/d0" }.to_owned();
            let (question, from, has_to) = match random.below(12) {
                0 | 1 => (file(&own), vec![of], false),
                2 | 3 => (file(&format!("links/u{of}")), vec![of], false),
                4 | 5 => (file(&format!("links/d{dir}/u{of}")), vec![of], false),
                // Up out of its own directory, or with `PUT_SEARCH_UP=1` out of the other one, which can be gone and which a
                // unit of the run, even this one, makes again. Its answer then rests on all that is made in that directory.
                6 => {
                    let by = if std::env::var_os("PUT_SEARCH_UP").is_some() { 1 - dir } else { dir };
                    let in_by = (0..count).filter(|one| by != dir && usize::from(*one >= half) == by);
                    (file(&format!("links/d{by}/../d{dir}/u{of}")), in_by.chain([of]).collect(), false)
                }
                7 if dir == 0 => (file(&format!("links/two/u{of}")), vec![of], false),
                // Nobody finds an output by another name of its file.
                8 => (file(&format!("names/u{of}")), vec![of], true),
                9 if is_late => (file("links/any"), (0..half).collect(), false),
                10 if is_late => (Question::Dir(first_dir), (0..half).collect(), false),
                11 if is_late => (Question::Tree(first_dir), (0..half).collect(), false),
                _ => (file(&own), vec![of], false),
            };
            // The contract: a unit names those on whose outputs an answer of the plug-in rests. It can't name itself or a
            // later unit, so the engine answers such a question.
            if all_named || has_to || matches!(who, Who::Layer | Who::Plain) || random.once_in(3) {
                needs.extend(from.iter().filter(|one| **one < no));
            }
            let is_unnamed = from.iter().any(|one| *one >= no) && matches!(who, Who::Layer | Who::Plain);
            let who = if is_unnamed || (has_to && who == Who::Load) { Who::Engine } else { who };
            reads.push(Read { question, who });
        }
        Spec {
            reads,
            needs,
            in_place: random.once_in(2),
            always: all_named && random.once_in(5),
            has_asker: random.once_in(4),
        }
    }

    fn output(&self, no: usize) -> String {
        output(self.units.len(), no)
    }

    fn lay_out(&self, scratch: &Scratch) {
        for dir in ["out/d0", "out/d1", "links", "names", "kept", "new"] {
            fs::create_dir_all(scratch.path(dir)).unwrap();
        }
        for (name, to) in [("d0", "../out/d0"), ("d1", "../out/d1"), ("any", "../out/d0/u0")] {
            symlink(to, scratch.path("links").join(name)).unwrap();
        }
        symlink("one", scratch.path("links/two")).unwrap();
        // `two` leads to `one`, that to `d0`, and that to the first directory.
        symlink("d0", scratch.path("links/one")).unwrap();
        for no in 0..self.units.len() {
            symlink(format!("../{}", self.output(no)), scratch.path(&format!("links/u{no}"))).unwrap();
        }
        for no in 0..SOURCES {
            scratch.write(&format!("src/s{no}"), "0");
        }
    }

    /// One edit, with what it is.
    fn edit(&self, scratch: &Scratch, random: &mut Random) -> String {
        let no = random.below(self.units.len());
        let (own, name) = (self.output(no), scratch.path(&format!("names/u{no}")));
        let path = scratch.path(&own);
        match random.below(12) {
            0..=3 => {
                let (source, text) = (random.below(SOURCES), random.below(3));
                scratch.write(&format!("src/s{source}"), &text.to_string());
                format!("s{source} is {text}")
            }
            4 | 5 => {
                let _ = fs::remove_file(path);
                format!("{own} is gone")
            }
            6 => {
                scratch.write(&own, "edited");
                format!("{own} is edited")
            }
            7 => {
                if let Ok(text) = fs::read(&path) {
                    let kept = format!("kept/u{no}");
                    let _ = fs::remove_file(scratch.path(&kept));
                    fs::write(scratch.path(&kept), text).unwrap();
                    fs::remove_file(&path).unwrap();
                    symlink(format!("../../{kept}"), &path).unwrap();
                }
                format!("{own} is a link to its text")
            }
            8 => {
                let dir = format!("out/d{}", random.below(2));
                let _ = fs::remove_dir_all(scratch.path(&dir));
                format!("{dir} is gone")
            }
            9 => {
                let _ = fs::remove_file(&name);
                let is_there = fs::hard_link(&path, &name).is_ok();
                format!("names/u{no} is {}", if is_there { own.as_str() } else { "gone" })
            }
            10 => {
                let to = self.output(random.below(self.units.len().div_ceil(2)));
                fs::remove_file(scratch.path("links/any")).unwrap();
                symlink(format!("../{to}"), scratch.path("links/any")).unwrap();
                format!("links/any leads to {to}")
            }
            _ => {
                let objects = scratch.store_dir().join("objects");
                let all = if objects.is_dir() { names(&objects) } else { Vec::new() };
                let files: Vec<&String> = all.iter().filter(|name| objects.join(name).is_file()).collect();
                if files.is_empty() {
                    return "nothing".to_owned();
                }
                let lost = files[random.below(files.len())];
                fs::remove_file(objects.join(lost)).unwrap();
                format!("the store lost {lost}")
            }
        }
    }

    /// Runs the engine until it ends well. Gives how each unit ended, and which the run says that the next one starts.
    fn run(
        &self,
        scratch: &Scratch,
        jobs: usize,
        waits: bool,
        counts: &Counts,
    ) -> Result<(BTreeMap<String, End>, BTreeSet<String>), String> {
        let mut last = String::new();
        for turn in 0..self.units.len() + 3 {
            // A load that comes within the tick of the clock in which something was written can have read it before that. The
            // run then ends with the error, and a host is slower than that before it has loaded again.
            if waits || turn > 0 {
                sleep(Duration::from_millis(60));
            }
            let since = (Instant::now(), SystemTime::now());
            let by_load = self.units.iter().flat_map(|unit| &unit.reads).filter(|read| read.who == Who::Load);
            let loaded: BTreeMap<String, String> =
                by_load.clone().map(|read| (key(&read.question), see(scratch, &read.question))).collect();
            let asked_by_load: Vec<Question> = by_load.map(|read| read.question.clone()).collect();
            let number = |name: &str| name[1..].parse::<usize>().unwrap();
            let questions: BTreeMap<String, Question> = self
                .units
                .iter()
                .flat_map(|unit| &unit.reads)
                .map(|read| (key(&read.question), read.question.clone()))
                .collect();
            let answer = |_: Option<&str>, asked: &Question| -> Given {
                match asked {
                    Question::Own(kind, of) if kind == "loaded" => found(&loaded[of]),
                    Question::Own(kind, of) => {
                        let text = see(scratch, &questions[of]);
                        if kind == "layer" { layer(&text, &[questions[of].clone()]) } else { found(&text) }
                    }
                    Question::Asks(name) => {
                        let reads = &self.units[number(name)].reads;
                        let by_load = reads.iter().filter(|read| read.who == Who::Load);
                        let asks: Vec<_> =
                            by_load.map(|read| json!({"own": ["loaded", key(&read.question)]})).collect();
                        value(json!({ "asks": asks }))
                    }
                    Question::MayKeep(name) if self.units[number(name)].always => found("no"),
                    _ => yes(asked),
                }
            };
            let run = |name: &str| {
                let no = number(name);
                let unit = &self.units[no];
                let (mut texts, mut asked) = (Vec::new(), Vec::new());
                for Read { question, who } in &unit.reads {
                    let of = key(question);
                    let text = if *who == Who::Load { loaded[&of].clone() } else { see(scratch, question) };
                    asked.push(match who {
                        Who::Engine => Asked::Alone(question.clone()),
                        Who::Layer => got(own("layer", &of), &text),
                        Who::Plain => got(own("plain", &of), &text),
                        Who::Load => got(own("loaded", &of), &text),
                    });
                    texts.push(text);
                }
                let (to, text) = (self.output(no), made_of(no, &texts));
                if unit.in_place {
                    scratch.write(&to, &text);
                } else {
                    scratch.write(&format!("new/u{no}"), &text);
                    fs::create_dir_all(scratch.path(&to).parent().unwrap()).unwrap();
                    fs::rename(scratch.path(&format!("new/u{no}")), scratch.path(&to)).unwrap();
                }
                with_path(done(name, asked), "out", &to)
            };
            let units = self.units.iter().enumerate().map(|(no, unit)| {
                let name = format!("u{no}");
                let needs = unit.needs.iter().map(|need| format!("u{need}")).collect();
                let one = if unit.has_asker { asker(&name, &name) } else { common::unit(&name) };
                Unit { needs, ..one }
            });
            let mut plugin = Closures::new(units.collect(), answer, run);
            plugin.loaded = Some((since.0, since.1, asked_by_load));
            let mut engine = scratch.engine(&mut plugin);
            match drive(&mut engine, &[], jobs) {
                Ok(ends) => return Ok((ends, engine.later().keys().cloned().collect())),
                Err(error) if error.early().is_some() => {
                    counts.add(1, 1);
                    last = error.to_string();
                }
                Err(error) => return Err(format!("the run was refused: {error}")),
            }
        }
        Err(format!("no run ends well: {last}"))
    }

    /// The units that do not have what they make of what is there, each with what it has.
    fn wrong(&self, scratch: &Scratch, ends: &BTreeMap<String, End>) -> Vec<(String, String)> {
        let is_wrong = |(no, unit): (usize, &Spec)| {
            let has = see(scratch, &file(&self.output(no)));
            let texts: Vec<String> = unit.reads.iter().map(|read| see(scratch, &read.question)).collect();
            let makes = made_of(no, &texts);
            let unit = format!("u{no}");
            let how = || format!("{unit} has {has:?} and makes {makes:?}, {:?}", ends[&unit]);
            (has != makes).then(|| (unit.clone(), how()))
        };
        self.units.iter().enumerate().filter_map(is_wrong).collect()
    }

    fn count(&self, ends: &BTreeMap<String, End>, counts: &Counts) {
        let is = |no: usize| &ends[&format!("u{no}")];
        let is_restored = |no: usize| matches!(is(no), End::Restored(_));
        let is_kept = |no: usize| matches!(is(no), End::Kept(_));
        let all = 0..self.units.len();
        counts.add(0, 1);
        counts.add(2, all.clone().filter(|no| matches!(is(*no), End::Ran(..))).count());
        counts.add(3, all.clone().filter(|no| is_restored(*no)).count());
        counts.add(4, all.clone().filter(|no| is_kept(*no)).count());
        // Of which unit a read by a link is.
        let of = |read: &Read| {
            let Question::File(path) = &read.question else { return None };
            path.starts_with("links/").then(|| path.rsplit_once("/u")?.1.parse::<usize>().ok()).flatten()
        };
        let reads = |no: usize, is: &dyn Fn(usize) -> bool| self.units[no].reads.iter().filter_map(of).any(is);
        counts.add(5, all.clone().filter(|no| is_kept(*no) && reads(*no, &is_restored)).count());
        let turned_out = |no: usize| {
            let needs = &self.units[no].needs;
            reads(no, &|of| !needs.contains(&of) && !is_kept(of))
        };
        counts.add(6, all.clone().filter(|no| turned_out(*no)).count());
        counts.add(7, usize::from(all.clone().all(is_kept)));
    }

    /// Edits and runs until a fault or the last step, and gives the fault with what led to it.
    fn check(&self, scratch: &Scratch, random: &mut Random, steps: usize, counts: &Counts) -> Option<String> {
        let mut log: Vec<String> = self
            .units
            .iter()
            .enumerate()
            .map(|(no, unit)| format!("{} is made by {unit:?}", self.output(no)))
            .collect();
        self.lay_out(scratch);
        for step in 0..steps {
            let edits: Vec<String> =
                (0..if step == 0 { 0 } else { random.below(4) }).map(|_| self.edit(scratch, random)).collect();
            let (jobs, waits) = (if random.once_in(2) { 1 } else { 4 }, random.once_in(2));
            log.push(format!(
                "{step}: {}; {jobs} jobs{}",
                edits.join(", "),
                if waits { ", after a while" } else { "" }
            ));
            // A unit starts once in a run, but for an output that it read. What it read otherwise and is another one by the end,
            // the next run finds. So a run says of each unit that has not what it makes of what is there that the next one
            // starts it, and once nothing is edited, a run comes that says it of none, and then each has it.
            let mut later = 0;
            let fault = loop {
                let (ends, next) = match self.run(scratch, jobs, waits, counts) {
                    Err(why) => break why,
                    Ok(ended) => ended,
                };
                self.count(&ends, counts);
                let wrong = self.wrong(scratch, &ends);
                let silent: Vec<&str> =
                    wrong.iter().filter(|(unit, _)| !next.contains(unit)).map(|(_, how)| how.as_str()).collect();
                if !silent.is_empty() {
                    break format!("the run ended well and in silence: {}; {ends:?}", silent.join("; "));
                }
                log.push(format!("   {ends:?}, and the next run starts {next:?}"));
                if next.is_empty() {
                    break String::new();
                }
                later += 1;
                counts.add(9, 1);
                if later > self.units.len() {
                    break format!("{later} runs with no edit, and the next one still starts {next:?}");
                }
            };
            if fault.is_empty() {
                continue;
            }
            log.push(format!("   FAULT: {fault}"));
            return Some(log.join("\n"));
        }
        None
    }
}

/// Runs these sequences, each of its own seed, and gives the faults.
fn search(first: u64, sequences: u64, until: Instant, threads: usize, steps: usize, counts: &Counts) -> Vec<String> {
    let (next, faults, is_over) = (AtomicU64::new(first), Mutex::new(Vec::new()), AtomicBool::new(false));
    std::thread::scope(|scope| {
        for _ in 0..threads {
            scope.spawn(|| {
                while !is_over.load(Ordering::Relaxed) && Instant::now() < until {
                    let seed = next.fetch_add(1, Ordering::Relaxed);
                    if seed >= first.saturating_add(sequences) {
                        return;
                    }
                    let mut random = Random(seed.wrapping_mul(0x9e37_79b9_7f4a_7c15));
                    let (project, scratch) = (Project::new(&mut random), Scratch::new());
                    counts.add(8, 1);
                    if let Some(fault) = project.check(&scratch, &mut random, steps, counts) {
                        let mut faults = faults.lock().unwrap();
                        faults.push(format!("PUT_SEARCH_SEED={seed} PUT_SEARCH_SEQUENCES=1\n{fault}"));
                        is_over.fetch_or(faults.len() >= 20, Ordering::Relaxed);
                    }
                }
            });
        }
    });
    faults.into_inner().unwrap()
}

const STEPS: usize = 8;

/// A few sequences, always the same ones, so that each run of the tests tries what the search does.
#[test]
fn a_few_random_projects_have_what_a_build_from_nothing_gives() {
    let counts = Counts::default();
    let faults = search(0, 60, Instant::now() + Duration::from_secs(600), 8, STEPS, &counts);
    assert!(faults.is_empty(), "{}", faults.join("\n\n"));
    assert!((0..COUNTED.len()).all(|what| counts.get(what) > 0), "it did not try all:\n{}", counts.text());
}

/// The search. `PUT_SEARCH_UP` (see [`Project::unit`]), `PUT_SEARCH_SECONDS` (600), `_THREADS` (32), `_STEPS`, `_SEED`, the first one, and `_SEQUENCES`.
#[test]
#[ignore = "a search that takes as long as it is given"]
fn random_projects_have_what_a_build_from_nothing_gives() {
    let given = |name: &str, other: u64| {
        std::env::var(format!("PUT_SEARCH_{name}")).map_or(other, |text| u64::from_str(&text).unwrap())
    };
    let (counts, seconds) = (Counts::default(), Duration::from_secs(given("SECONDS", 600)));
    let (first, sequences) = (given("SEED", 1000), given("SEQUENCES", u64::MAX));
    let (threads, steps) = (given("THREADS", 32) as usize, given("STEPS", STEPS as u64) as usize);
    let faults = search(first, sequences, Instant::now() + seconds, threads, steps, &counts);
    println!("{}{} faults", counts.text(), faults.len());
    assert!(faults.is_empty(), "{}", faults.join("\n\n"));
}
