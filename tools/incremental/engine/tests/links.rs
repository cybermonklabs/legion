//! A path that leads to the output of a unit and does not say so: through a link, through several, or through `..`. The rule
//! (contract): where a run ends well, each unit has what it makes of what its paths lead to now.
//!
//! `m` makes `out/m` from `in`. `u` reads it by one of [`WAYS`], in one of three relations ([`Who`]). Each case is run from
//! nothing until nothing runs, after an edit of `in`, after `in` is set back so that the engine has an older output of `m`,
//! and after that output is gone. All cases are run, and the test says of each whether it is right.
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::drive::{End, drive};
use incremental::message::{Answer, Asked, Question, Ran, Seen, Unit};
use serde_json::json;
use std::cell::Cell;
use std::collections::BTreeMap;
use std::fs;
use std::os::unix::fs::symlink;
use std::thread::sleep;
use std::time::{Duration, Instant, SystemTime};

/// Each path here leads to `out/m`, with the links of [`links`].
const WAYS: [(&str, &str); 6] = [
    ("out/m", "its own path"),
    ("link", "a link to it"),
    ("dir/m", "a link on the way"),
    ("one", "two links in a row"),
    ("into/../m", "`..` after a link"),
    ("sub/../out/m", "`..` without a link"),
];

fn links(scratch: &Scratch) {
    for dir in ["out/deep", "sub"] {
        fs::create_dir_all(scratch.path(dir)).unwrap();
    }
    for (name, to) in [("link", "out/m"), ("dir", "out"), ("one", "two"), ("two", "out/m"), ("into", "out/deep")] {
        symlink(to, scratch.path(name)).unwrap();
    }
}

/// Makes this path a link to the file of the cache with this text.
fn cached(scratch: &Scratch, path: &str, text: &str) {
    let object = scratch.path("cache").join(text);
    fs::create_dir_all(scratch.path("cache")).unwrap();
    fs::write(&object, text).unwrap();
    let _ = fs::remove_file(scratch.path(path));
    symlink(object, scratch.path(path)).unwrap();
}

/// How `u` comes to read what `m` makes.
#[derive(Clone, Copy, Debug, PartialEq)]
enum Who {
    /// It needs `m`, and says so.
    Needs,
    /// It reads it when it runs. Nobody said that before, and its record does.
    TurnedOut,
    /// The load of the host read it, and `u` is made from that.
    Load,
}

/// What is asked about the output: the content of a file, or what is in a directory.
#[derive(Clone, Copy, Debug, PartialEq)]
enum What {
    File,
    /// The content of a file, where the output is a link to a file of a cache that no unit has as its output.
    Cached,
    Dir,
    Tree,
}

impl What {
    fn question(self, path: &str) -> Question {
        match self {
            Self::File | Self::Cached => file(path),
            Self::Dir => Question::Dir(path.to_owned()),
            Self::Tree => Question::Tree(path.to_owned()),
        }
    }

    fn see(self, scratch: &Scratch, path: &str) -> String {
        let path = scratch.path(path);
        match self {
            Self::File | Self::Cached => fs::read_to_string(path).unwrap_or_default(),
            Self::Dir | Self::Tree => {
                if path.is_dir() {
                    names(&path).concat()
                } else {
                    String::new()
                }
            }
        }
    }

    /// Writes the output of `m`: a file with this text, or a directory with a file of this name.
    fn make(self, scratch: &Scratch, path: &str, text: &str) {
        if self == Self::File {
            return scratch.write(path, text);
        }
        if self == Self::Cached {
            return cached(scratch, path, text);
        }
        let _ = fs::remove_dir_all(scratch.path("out/m"));
        fs::create_dir(scratch.path("out/m")).unwrap();
        fs::write(scratch.path(path).join(text), "").unwrap();
    }
}

/// One run, as a host runs it. Where a run with a load ends as one that read the path too early, and the engine still counts
/// the path as it was when the load began, only the engine's own late look at its clocks in the run made it so
/// ([`before_a_load`]): the host runs again, once. Where the path changed after that, the error stands.
fn run_once(
    scratch: &Scratch,
    who: Who,
    what: What,
    reads: &str,
    makes: &str,
) -> Result<BTreeMap<String, End>, String> {
    let as_it_was = |(then, at): (Instant, SystemTime)| {
        let engine = scratch.engine_of_host();
        engine.share_looks();
        engine.as_read(then, at, vec![what.question(reads)]).unwrap()[0].1.is_some()
    };
    let load = || {
        before_a_load();
        (Instant::now(), SystemTime::now())
    };
    let since = load();
    match run_from(scratch, who, what, reads, makes, since) {
        Err(why) if who == Who::Load && why.ends_with(&format!(" made {reads} anew")) && as_it_was(since) => {
            run_from(scratch, who, what, reads, makes, load())
        }
        ends => ends,
    }
}

/// One run, with a load that begins at this moment. Gives what became of each unit, or what was read too early.
fn run_from(
    scratch: &Scratch,
    who: Who,
    what: What,
    reads: &str,
    makes: &str,
    since: (Instant, SystemTime),
) -> Result<BTreeMap<String, End>, String> {
    let loaded = what.see(scratch, reads);
    let answer = |_: Option<&str>, asked: &Question| match asked {
        Question::Asks(name) if name == "u" && who == Who::Load => value(json!({"asks": [{"own": ["loaded", ""]}]})),
        Question::Own(..) => found(&loaded),
        _ => yes(asked),
    };
    let run = |name: &str| -> Ran {
        if name == "m" {
            what.make(scratch, makes, &scratch.read("in"));
            return with_path(done("m", vec![Asked::Alone(file("in"))]), "out", makes);
        }
        let (text, asked) = match who {
            Who::Load => (loaded.clone(), got(own("loaded", ""), &loaded)),
            _ => (what.see(scratch, reads), Asked::Alone(what.question(reads))),
        };
        scratch.write("u.out", &text);
        with_path(done("u", vec![asked]), "out", "u.out")
    };
    let u = if who == Who::Needs { needs("u", &["m"]) } else { unit("u") };
    let mut plugin = Closures::new(vec![unit("m"), u], answer, run);
    if who == Who::Load {
        plugin.loaded = Some((since.0, since.1, vec![what.question(reads)]));
    }
    drive(&mut scratch.engine(&mut plugin), &[], 1).map_err(|error| match error.early() {
        Some(early) => format!("{} made {} anew", early.unit.as_deref().unwrap_or("another run"), early.read),
        None => format!("REFUSED: {error}"),
    })
}

/// Runs one case. Gives each fault that it found.
fn faults(who: Who, what: What, reads: &str, makes: &str) -> Vec<String> {
    let scratch = Scratch::new();
    links(&scratch);
    let mut faults = Vec::new();
    // Runs until one ends well, and compares what `u` has then.
    let mut settles = |when: &str| {
        for _ in 0..4 {
            match run_once(&scratch, who, what, reads, makes) {
                Err(why) if why.starts_with("REFUSED") => return faults.push(format!("{when}: {why}")),
                Err(_) => {}
                Ok(ends) => {
                    let (has, now) = (scratch.read("u.out"), what.see(&scratch, reads));
                    if has != now {
                        faults.push(format!("{when}: made from {has:?}, and there is {now:?}: {ends:?}"));
                    }
                    return;
                }
            }
        }
        faults.push(format!("{when}: no run ends well"));
    };
    scratch.write("in", "1");
    settles("from nothing");
    // What nobody knew in the first run is in the records now.
    settles("a second run");
    settles("a third run");
    scratch.write("in", "2");
    settles("after an edit");
    settles("the run after that");
    scratch.write("in", "1");
    settles("after the edit was undone");
    settles("the run after that");
    let _ = fs::remove_file(scratch.path("out/m"));
    let _ = fs::remove_dir_all(scratch.path("out/m"));
    settles("after the output was removed");
    faults
}

/// Runs these cases at the same time, prints of each whether it is right, and gives how many are not.
fn wrong(cases: Vec<(Who, What, &'static str, &'static str)>) -> usize {
    let found: Vec<Vec<String>> = std::thread::scope(|scope| {
        let running: Vec<_> = cases
            .iter()
            .map(|&(who, what, reads, makes)| scope.spawn(move || faults(who, what, reads, makes)))
            .collect();
        running.into_iter().map(|one| one.join().unwrap_or_else(|_| vec!["it panicked".to_owned()])).collect()
    });
    for ((who, what, reads, makes), faults) in cases.iter().zip(&found) {
        let is = if faults.is_empty() { "right" } else { "WRONG" };
        println!("{is} {who:?} {what:?}: `u` reads {reads}, `m` makes {makes} {}", faults.join("; "));
    }
    found.iter().filter(|faults| !faults.is_empty()).count()
}

const WHO: [Who; 3] = [Who::Needs, Who::TurnedOut, Who::Load];
const WHAT: [What; 4] = [What::File, What::Cached, What::Dir, What::Tree];

#[test]
fn a_unit_has_what_the_path_leads_to_by_which_it_reads_an_output() {
    let ways = |(who, what)| WAYS.map(|(reads, _)| (who, what, reads, "out/m"));
    let cases = WHO.into_iter().flat_map(|who| WHAT.map(|what| (who, what))).flat_map(ways).collect();
    assert_eq!(wrong(cases), 0);
}

/// An output that is itself named by a path with a link on its way, and read by its real path or by another way. One that is
/// named with `..` is refused.
#[test]
fn a_unit_has_what_is_there_where_the_output_is_named_by_a_path_through_a_link() {
    let ways = |(who, what)| WAYS.map(|(reads, _)| (who, what, reads, "dir/m"));
    let cases = WHO.into_iter().flat_map(|who| WHAT.map(|what| (who, what))).flat_map(ways).collect();
    assert_eq!(wrong(cases), 0);
}

/// Two outputs with the same content are links to one file. That file is an output of neither, so each unit is kept, and one
/// that reads the one output does not wait for the other.
#[test]
fn two_outputs_that_are_links_to_one_file_are_two_outputs() {
    let scratch = Scratch::new();
    fs::create_dir(scratch.path("out")).unwrap();
    let run = |name: &str| {
        if name == "u" {
            // Nothing says that `u` reads what `m` makes, and `n` waits for `u`, so in the first run `u` starts before `m`
            // and finds nothing there.
            scratch.write("u.out", &fs::read_to_string(scratch.path("out/m")).unwrap_or_default());
            return with_path(done("u", vec![Asked::Alone(file("out/m"))]), "out", "u.out");
        }
        cached(&scratch, &format!("out/{name}"), &scratch.read("in"));
        with_path(done(name, vec![Asked::Alone(file("in"))]), "out", &format!("out/{name}"))
    };
    // Were `u` to read from `n` as well, the two would wait for each other.
    let mut plugin = Closures::new(vec![unit("m"), needs("n", &["u"]), unit("u")], |_, asked| yes(asked), run);
    for text in ["1", "2", "1"] {
        scratch.write("in", text);
        for _ in 0..3 {
            sleep(Duration::from_millis(60));
            scratch.drive(&mut plugin);
        }
        sleep(Duration::from_millis(60));
        let ends = scratch.drive(&mut plugin);
        assert!(ends.values().all(|end| *end == KEPT), "{text}: {ends:?}");
        assert_eq!(scratch.read("u.out"), text);
    }
}

/// `s` points the link `now` at another output, which `n` makes anew later, as it waits for `p` and `q`. `u` reads by the
/// link, and nobody said that it needs `n`. Whether it ran before `n` or not, it has in the end what `n` made.
#[test]
fn a_unit_has_what_a_link_leads_to_that_a_unit_of_the_run_pointed_elsewhere() {
    let scratch = Scratch::new();
    fs::create_dir(scratch.path("out")).unwrap();
    symlink("out/m", scratch.path("now")).unwrap();
    let runs_of_u = Cell::new(0);
    let run = |name: &str| {
        let (from, to) = match name {
            "s" => ("which", "s.out"),
            "u" => ("now", "u.out"),
            "m" => ("in/m", "out/m"),
            "p" => ("in/n", "p.out"),
            "q" => ("p.out", "q.out"),
            _ => ("q.out", "out/n"),
        };
        runs_of_u.set(runs_of_u.get() + usize::from(name == "u"));
        let text = scratch.read(from);
        if name == "s" {
            fs::remove_file(scratch.path("now")).unwrap();
            symlink(format!("out/{text}"), scratch.path("now")).unwrap();
        }
        scratch.write(to, &text);
        with_path(done(name, vec![Asked::Alone(file(from))]), "out", to)
    };
    let units = vec![unit("m"), unit("s"), needs("u", &["s"]), unit("p"), needs("q", &["p"]), needs("n", &["q"])];
    let mut plugin = Closures::new(units, |_, asked| yes(asked), run);
    let mut drive_again = || {
        sleep(Duration::from_millis(60));
        scratch.drive(&mut plugin)
    };
    for (path, text) in [("which", "m"), ("in/m", "m1"), ("in/n", "n1")] {
        scratch.write(path, text);
    }
    (0..3).for_each(|_| drop(drive_again()));
    assert_eq!(scratch.read("u.out"), "m1");
    scratch.write("which", "n");
    scratch.write("in/n", "n2");
    runs_of_u.set(0);
    let ends = drive_again();
    assert_eq!(scratch.read("u.out"), "n2", "after {} runs of u: {ends:?}", runs_of_u.get());
    assert!(runs_of_u.get() <= 2, "{} runs of u: {ends:?}", runs_of_u.get());
}

/// Runs until one ends well and leaves nothing to do, and gives why it does not come to that.
fn comes_to_rest(scratch: &Scratch, who: Who, what: What, reads: &str) -> Option<String> {
    let mut last = Ok(BTreeMap::new());
    for _ in 0..5 {
        last = run_once(scratch, who, what, reads, "out/m");
        if last.as_ref().is_ok_and(|ends| ends.values().all(|end| *end == KEPT)) {
            return None;
        }
    }
    Some(format!("it does not come to rest: {last:?}"))
}

/// Every link leads where it led, so nothing runs. A link that is replaced by another one with the same end is asked nothing
/// itself: each question is about what the path leads to, and that has the same bytes. So nobody can have got anything else,
/// and nothing runs then either, whether the new link has the same text or reaches the end by another way.
#[test]
fn nothing_runs_where_every_path_leads_where_it_led_also_by_a_new_link() {
    let same = [("link", "out/m"), ("dir", "out"), ("one", "two"), ("two", "out/m"), ("into", "out/deep")];
    let other =
        [("link", "./out/m"), ("dir", "sub/../out"), ("one", "out/m"), ("two", "dir/m"), ("into", "dir/../out/deep")];
    let check = |who, what, reads: &str| {
        let scratch = Scratch::new();
        links(&scratch);
        scratch.write("in", "1");
        let mut faults: Vec<String> = comes_to_rest(&scratch, who, what, reads).into_iter().collect();
        for (when, links) in [("unchanged", None), ("the same text", Some(same)), ("another text", Some(other))] {
            for (name, to) in links.into_iter().flatten() {
                fs::remove_file(scratch.path(name)).unwrap();
                symlink(to, scratch.path(name)).unwrap();
            }
            let ends = run_once(&scratch, who, what, reads, "out/m");
            if !ends.as_ref().is_ok_and(|ends| ends.values().all(|end| *end == KEPT)) {
                faults.push(format!("{when}: {ends:?}"));
            }
        }
        faults
    };
    let cases = WHO.into_iter().flat_map(|who| WHAT.map(|what| (who, what)));
    let cases: Vec<_> = cases.flat_map(|(who, what)| WAYS.map(|(reads, _)| (who, what, reads))).collect();
    let found: Vec<Vec<String>> = std::thread::scope(|scope| {
        let check = &check;
        let running: Vec<_> =
            cases.iter().map(|&(who, what, reads)| scope.spawn(move || check(who, what, reads))).collect();
        running.into_iter().map(|one| one.join().unwrap()).collect()
    });
    let wrong: Vec<_> = cases.iter().zip(&found).filter(|(_, faults)| !faults.is_empty()).collect();
    assert!(wrong.is_empty(), "{} of {}: {wrong:#?}", wrong.len(), cases.len());
}

/// Only a unit that asks about the link itself, and so got its text, runs where the new link has another text.
#[test]
fn a_unit_that_asks_what_a_link_says_runs_where_a_new_link_says_something_else() {
    let scratch = Scratch::new();
    links(&scratch);
    scratch.write("out/m", "1");
    let run = |name: &str| {
        let question = if name == "says" { Question::Link("link".to_owned()) } else { file("link") };
        scratch.write(&format!("{name}.out"), "");
        with_path(done(name, vec![Asked::Alone(question)]), "out", &format!("{name}.out"))
    };
    let mut plugin = Closures::new(vec![unit("says"), unit("leads")], |_, asked| yes(asked), run);
    let mut ends_with = |to: &str| {
        fs::remove_file(scratch.path("link")).unwrap();
        symlink(to, scratch.path("link")).unwrap();
        sleep(Duration::from_millis(60));
        scratch.drive(&mut plugin)
    };
    ends_with("out/m");
    let ends = ends_with("out/m");
    assert!(ends["says"] == KEPT && ends["leads"] == KEPT, "{ends:?}");
    let ends = ends_with("./out/m");
    assert!(ran_for(&ends["says"], &Question::Link("link".to_owned())) && ends["leads"] == KEPT, "{ends:?}");
}

/// A link whose target is in a directory that is not there yet: `link`, and `one` by `two`, lead to `out/p/m`, which `m` makes
/// in a run from nothing. Wherever a run ends well, `u` has what the path leads to. Where the load of the host read it before
/// `m` made it, that run ends as one that read too early, and the next one is right.
#[test]
fn a_unit_has_what_a_link_leads_to_whose_directory_a_unit_of_the_run_made() {
    let check = |who: Who, reads: &str| -> Option<String> {
        let scratch = Scratch::new();
        fs::create_dir_all(scratch.path("")).unwrap();
        for (name, to) in [("link", "out/p/m"), ("one", "two"), ("two", "out/p/m")] {
            symlink(to, scratch.path(name)).unwrap();
        }
        scratch.write("in", "1");
        for _ in 0..3 {
            match run_once(&scratch, who, What::File, reads, "out/p/m") {
                Ok(ends) => {
                    let (has, leads_to) = (scratch.read("u.out"), What::File.see(&scratch, reads));
                    return (has != leads_to)
                        .then(|| format!("u has {has:?}, and {reads} leads to {leads_to:?}: {ends:?}"));
                }
                Err(why) if why.ends_with(" anew") => {}
                Err(why) => return Some(why),
            }
        }
        Some("no run ends well".to_owned())
    };
    let cases: Vec<(Who, &str)> = WHO.into_iter().flat_map(|who| ["link", "one"].map(|reads| (who, reads))).collect();
    let wrong: Vec<_> = cases.iter().filter_map(|&(who, reads)| Some((who, reads, check(who, reads)?))).collect();
    assert!(wrong.is_empty(), "{} of {}: {wrong:#?}", wrong.len(), cases.len());
}

/// `points` makes a directory with a link to what `a` made, or to what `b` makes. `reads` reads through the link and nobody
/// said so. In the run in which the link leads to `b` for the first time, `b` waits for `slow` and writes last, after `reads`
/// was kept on what `b` had made before. No output is at a new path, and `reads` has what the link leads to all the same.
#[test]
fn a_unit_is_decided_again_where_a_link_that_a_unit_made_leads_to_the_output_of_a_later_one() {
    let scratch = Scratch::new();
    for (file, text) in [("to", "a"), ("in", "same"), ("fixed", "")] {
        scratch.write(file, text);
    }
    let run = |name: &str| {
        let (asked, to) = match name {
            "points" => (file("to"), "dir"),
            "a" => (file("fixed"), "out/a"),
            "slow" => (file("in"), "out/slow"),
            "b" => (file("in"), "out/b"),
            _ => (file("dir/link"), "read"),
        };
        match name {
            "points" => {
                fs::create_dir_all(scratch.path("dir")).unwrap();
                let _ = fs::remove_file(scratch.path("dir/link"));
                symlink(format!("../out/{}", scratch.read("to")), scratch.path("dir/link")).unwrap();
            }
            "a" => scratch.write(to, "same"),
            "slow" | "b" => scratch.write(to, &scratch.read("in")),
            _ => scratch.write(to, &at(&scratch, "dir/link")),
        }
        with_path(done(name, vec![Asked::Alone(asked)]), if name == "points" { "tree" } else { "out" }, to)
    };
    let units = vec![unit("points"), unit("a"), unit("slow"), needs("b", &["slow"]), needs("reads", &["points", "a"])];
    let mut plugin = Closures::new(units, |_, asked| yes(asked), run);
    scratch.drive(&mut plugin);
    let kept = scratch.drive(&mut plugin);
    assert!(kept.values().all(|end| *end == KEPT), "{kept:?}");
    scratch.write("to", "b");
    scratch.write("in", "other");
    (plugin.takes, plugin.slowest) = (4, Some("slow".to_owned()));
    plugin.without_run.borrow_mut().clear();
    let ends = drive(&mut scratch.engine(&mut plugin), &[], 4).unwrap();
    let was_kept = plugin.without_run.borrow().iter().any(|(_, one)| one.unit == "reads" && one.end == KEPT);
    assert!(was_kept, "it was kept while `slow` ran, or this shows nothing: {ends:?}");
    assert_eq!(scratch.read("read"), "other", "{ends:?}");
}

/// `m` makes `out/d0/m`, and `r` reads it by this path. `links/d1` leads to `out/d1`, and `..` after it leads up out of that
/// directory: while `out/d1` is not there, the path leads nowhere, and a unit that puts its output into `out/d1` makes it
/// lead to `out/d0/m`.
const UP: &str = "links/d1/../d0/m";

/// What is at a path, or "nothing".
fn at(scratch: &Scratch, path: &str) -> String {
    fs::read_to_string(scratch.path(path)).unwrap_or_else(|_| "nothing".to_owned())
}

/// `m`, `r` after it, which reads [`UP`] and writes what it read to `r_out`, and with `w` a unit after `r` that writes
/// `out/d1/w`. Gives the drives, each with how often `r` ran in it.
struct Up<'s> {
    scratch: &'s Scratch,
    r_out: &'static str,
    /// Whether `r` says that it sees [`UP`] in part, in place of asking for it.
    in_part: bool,
    runs_of_r: Cell<usize>,
}

impl<'s> Up<'s> {
    fn new(scratch: &'s Scratch, r_out: &'static str) -> Self {
        fs::create_dir_all(scratch.path("links")).unwrap();
        symlink("../out/d1", scratch.path("links/d1")).unwrap();
        scratch.write("in", "m1");
        Self { scratch, r_out, in_part: false, runs_of_r: Cell::new(0) }
    }

    fn run(&self, name: &str) -> Ran {
        let scratch = self.scratch;
        let (asked, to, text) = match name {
            "m" => (file("in"), "out/d0/m", scratch.read("in")),
            "r" => {
                self.runs_of_r.set(self.runs_of_r.get() + 1);
                (file(UP), self.r_out, at(scratch, UP))
            }
            _ => (file("in"), "out/d1/w", "w".to_owned()),
        };
        scratch.write(to, &text);
        let asked = if self.in_part && name == "r" { Vec::new() } else { vec![Asked::Alone(asked)] };
        with_path(done(name, asked), "out", to)
    }

    /// Settles these units, and says how `r` ended and how often it ran. In the end `r` has to have what [`UP`] leads to.
    fn drive(&self, with_w: bool) -> (BTreeMap<String, End>, usize) {
        let (ends, runs, later) = self.drive_and_later(with_w);
        let (has, leads_to) = (self.scratch.read(self.r_out), at(self.scratch, UP));
        assert_eq!(has, leads_to, "after {runs} runs of r: {ends:?}");
        assert!(later.is_empty(), "{later:?}");
        (ends, runs)
    }

    /// Settles these units, and says also why the next run starts those of which this one says so.
    fn drive_and_later(
        &self,
        with_w: bool,
    ) -> (BTreeMap<String, End>, usize, BTreeMap<String, incremental::message::Why>) {
        let mut units: Vec<Unit> = vec![unit("m"), needs("r", &["m"])];
        units[1].sees = self.in_part.then(|| vec![Seen::Asked(file(UP))]);
        if with_w {
            units.push(needs("w", &["r"]));
        }
        self.runs_of_r.set(0);
        sleep(Duration::from_millis(60));
        let mut plugin = Closures::new(units, |_, asked| yes(asked), |name| self.run(name));
        let (ends, later) = drive_and_later(self.scratch, &mut plugin);
        let runs = self.runs_of_r.get();
        assert!(runs <= 2, "{runs} runs of r: {ends:?}");
        (ends, runs, later)
    }

    /// The next drive keeps all.
    fn keeps(&self, with_w: bool) {
        let (ends, _) = self.drive(with_w);
        assert!(ends.values().all(|end| *end == KEPT), "{ends:?}");
    }
}

/// In a run from nothing `r` reads [`UP`] while `out/d1` is not there, and `w` makes `out/d1` later in the run.
#[test]
fn a_unit_has_what_up_out_of_a_directory_leads_to_that_a_later_unit_made() {
    let scratch = Scratch::new();
    let up = Up::new(&scratch, "r.out");
    up.drive(true);
    up.keeps(true);
}

/// `r` puts its own output into `out/d1`, so it makes the directory that its path goes up out of. Nobody can tell what it saw
/// there, so its record is not used. It ran, so it stays in that run, which says so, and the next run starts it. Once the
/// store has the result of a run that saw the directory, the next run puts that back and starts nothing.
#[test]
fn a_unit_has_what_up_out_of_a_directory_leads_to_that_it_made_itself() {
    let scratch = Scratch::new();
    let up = Up::new(&scratch, "out/d1/r");
    for turn in 0..2 {
        // The second time the directory is gone: the record says what was there.
        let (ends, runs, later) = up.drive_and_later(false);
        assert_eq!((runs, scratch.read("out/d1/r")), (1, "nothing".to_owned()), "turn {turn}: {ends:?}");
        assert_eq!(later.keys().collect::<Vec<_>>(), if turn == 0 { vec!["r"] } else { vec![] }, "{later:?}: {ends:?}");
        let (ends, runs) = up.drive(false);
        let is_so = match later.get("r") {
            Some(said) => runs == 1 && matches!(&ends["r"], End::Ran(why, _) if why == said),
            None => runs == 0 && ends["r"] == RESTORED,
        };
        assert!(is_so, "turn {turn}, {runs} runs, {later:?}: {ends:?}");
        up.keeps(false);
        fs::remove_dir_all(scratch.path("out/d1")).unwrap();
    }
}

/// `r` is kept on "nothing", which was right, and then `w` comes and makes `out/d1`.
#[test]
fn a_unit_that_is_kept_on_nothing_has_what_up_out_of_a_directory_leads_to_once_a_unit_made_it() {
    let scratch = Scratch::new();
    let up = Up::new(&scratch, "r.out");
    let (_, runs) = up.drive(false);
    assert_eq!((runs, scratch.read("r.out")), (1, "nothing".to_owned()));
    up.keeps(false);
    up.drive(true);
    up.keeps(true);
}

/// `out/d1` is gone, so `r` runs and reads nothing. `w` is not run: its output is put back, which makes `out/d1`.
#[test]
fn a_unit_has_what_up_out_of_a_directory_leads_to_where_an_output_put_back_made_it() {
    let scratch = Scratch::new();
    let up = Up::new(&scratch, "r.out");
    up.drive(true);
    up.keeps(true);
    fs::remove_dir_all(scratch.path("out/d1")).unwrap();
    let (ends, _) = up.drive(true);
    assert_eq!(ends["w"], RESTORED, "{ends:?}");
    up.keeps(true);
}

/// The control: where `out/d1` is there from the start, `r` runs once, and nothing runs after it.
#[test]
fn a_unit_runs_once_where_the_directory_that_it_goes_up_out_of_is_there() {
    let scratch = Scratch::new();
    fs::create_dir_all(scratch.path("out/d1")).unwrap();
    let up = Up::new(&scratch, "r.out");
    let (_, runs) = up.drive(true);
    assert_eq!(runs, 1);
    up.keeps(true);
}

/// The same where `r` sees the path in part: what it sees is in no question of its record.
#[test]
fn a_unit_has_what_up_out_of_a_directory_leads_to_where_it_sees_the_path_in_part() {
    // A later unit makes the directory, in a run from nothing.
    let scratch = Scratch::new();
    let up = Up { in_part: true, ..Up::new(&scratch, "r.out") };
    up.drive(true);
    up.keeps(true);
    // The directory is gone, and an output that is put back makes it.
    fs::remove_dir_all(scratch.path("out/d1")).unwrap();
    let (ends, _) = up.drive(true);
    assert_eq!(ends["w"], RESTORED, "{ends:?}");
    up.keeps(true);
    // `r` is kept on "nothing", which was right, and then a unit comes that makes the directory.
    let scratch = Scratch::new();
    let up = Up { in_part: true, ..Up::new(&scratch, "r.out") };
    let (_, runs) = up.drive(false);
    assert_eq!((runs, scratch.read("r.out")), (1, "nothing".to_owned()));
    up.keeps(false);
    up.drive(true);
    up.keeps(true);
    // `r` makes the directory itself.
    let scratch = Scratch::new();
    let up = Up { in_part: true, ..Up::new(&scratch, "out/d1/r") };
    up.drive(false);
    up.keeps(false);
    // The control: the directory is there from the start, and `r` runs once.
    let scratch = Scratch::new();
    fs::create_dir_all(scratch.path("out/d1")).unwrap();
    let up = Up { in_part: true, ..Up::new(&scratch, "r.out") };
    let (_, runs) = up.drive(true);
    assert_eq!(runs, 1);
    up.keeps(true);
}

/// Many units ask for [`UP`] and are kept, and a pass writes. Whether one of them now has another answer for that path takes
/// one look at it for all of them, and not one for each: a link of hundreds of steps asked this of each of them. That one
/// look is of what is there now: where the engine still keeps a look at the path from before a change, the change is seen.
#[test]
fn a_path_that_goes_up_is_looked_at_once_for_all_units_that_asked_for_it() {
    const READERS: usize = 8;
    let scratch = Scratch::new();
    fs::create_dir_all(scratch.path("out/d1")).unwrap();
    let _up = Up::new(&scratch, "r.out");
    scratch.write("w.in", "w1");
    let readers: Vec<String> = (0..READERS).map(|at| format!("r{at}")).collect();
    let run = |name: &str| {
        let (asked, to, text) = match name {
            "m" => (file("in"), "out/d0/m".to_owned(), scratch.read("in")),
            "w" => (file("w.in"), "out/d1/w".to_owned(), scratch.read("w.in")),
            reader => (file(UP), format!("{reader}.out"), at(&scratch, UP)),
        };
        scratch.write(&to, &text);
        with_path(done(name, vec![Asked::Alone(asked)]), "out", &to)
    };
    let mut units = vec![unit("m"), unit("w")];
    units.extend(readers.iter().map(|reader| needs(reader, &["m"])));
    let mut plugin = Closures::new(units, |_, asked| yes(asked), run);
    let ends = scratch.drive(&mut plugin);
    assert!(ends.values().all(|end| matches!(end, End::Ran(..))), "{ends:?}");
    // `w` runs and writes, and the readers are kept on what they asked before.
    sleep(Duration::from_millis(60));
    scratch.write("w.in", "w2");
    let mut engine = scratch.engine(&mut plugin);
    let ends = drive(&mut engine, &[], 4).unwrap();
    assert!(matches!(ends["w"], End::Ran(..)) && readers.iter().all(|reader| ends[reader] == KEPT), "{ends:?}");
    let before = engine.looked_again();
    assert_eq!(engine.went_up_early(true, readers[..1].iter().map(String::as_str)), None);
    let one = engine.looked_again() - before;
    assert!(one > 0, "a look at the path is not counted, so this shows nothing");
    let before = engine.looked_again();
    assert_eq!(engine.went_up_early(true, readers.iter().map(String::as_str)), None);
    assert_eq!(engine.looked_again() - before, one, "looks for {READERS} units, where one unit takes {one}");
    for reader in &readers {
        assert_eq!(scratch.read(&format!("{reader}.out")), at(&scratch, UP));
    }
    // The engine keeps a look at the path, and then the file that it leads to goes.
    let kept = engine.as_read(Instant::now(), SystemTime::now(), vec![file(UP)]).unwrap();
    assert!(kept[0].1.is_some(), "the engine keeps no answer for the path, so this shows nothing: {kept:?}");
    fs::remove_file(scratch.path("out/d0/m")).unwrap();
    let went = engine.went_up_early(true, readers[..1].iter().map(String::as_str));
    assert_eq!(went.map(|(unit, _)| unit).as_deref(), Some("r0"), "the look that was kept answered");
}

/// The load of the host read a file by a path that leads to what a unit makes and does not say so. `link` leads to
/// `out/p/m`, which `m` makes in a run from nothing, and `u` is made from what the load read of it. The run must not end
/// well with the old value, as it must not where the load read the path that says where it leads (the control).
#[test]
fn a_load_that_read_through_a_link_what_a_unit_makes_does_not_end_well() {
    let run_with = |read: &str| {
        let scratch = Scratch::new();
        fs::create_dir_all(scratch.path("")).unwrap();
        symlink("out/p/m", scratch.path("link")).unwrap();
        scratch.write("in", "1");
        let since = (Instant::now(), SystemTime::now());
        let answer = |_: Option<&str>, asked: &Question| match asked {
            Question::Asks(name) if name == "u" => value(json!({"asks": [{"own": ["seen", ""]}]})),
            Question::Asks(_) => value(json!({"asks": [file("in")]})),
            Question::Own(..) => found("nothing"),
            _ => yes(asked),
        };
        let run = |name: &str| {
            if name == "m" {
                scratch.write("out/p/m", &scratch.read("in"));
                return with_path(done("m", vec![Asked::Alone(file("in"))]), "text", "out/p/m");
            }
            scratch.write("u.out", "nothing");
            let own = Asked::Got(Question::Own("seen".to_owned(), String::new()), Answer::Found("nothing".to_owned()));
            with_path(done("u", vec![own]), "text", "u.out")
        };
        let mut plugin = Closures::new(vec![unit("m"), unit("u")], answer, run);
        plugin.loaded = Some((since.0, since.1, vec![file(read)]));
        drive(&mut scratch.engine(&mut plugin), &[], 1).map(|_| ())
    };
    run_with("out/p/m").expect_err("the load read what `m` makes, and the run ended well");
    run_with("link").expect_err("the load read through a link what `m` makes, and the run ended well");
}

/// A unit, not the load, reads a file by a path that leads through a link to what another unit of the run makes, while the
/// directory of that output is not there yet. Wherever the run ends well, the reader has what the path leads to.
#[test]
fn a_unit_has_what_a_link_leads_to_that_a_unit_of_the_run_made() {
    let scratch = Scratch::new();
    fs::create_dir_all(scratch.path("")).unwrap();
    symlink("out/p/m", scratch.path("link")).unwrap();
    scratch.write("in", "1");
    let run = |name: &str| {
        if name == "m" {
            scratch.write("out/p/m", &scratch.read("in"));
            return with_path(done("m", vec![Asked::Alone(file("in"))]), "out", "out/p/m");
        }
        let text = at(&scratch, "link");
        scratch.write("r.out", &text);
        with_path(done("r", vec![Asked::Alone(file("link"))]), "out", "r.out")
    };
    let mut plugin = Closures::new(vec![unit("r"), unit("m")], |_, asked| yes(asked), run);
    let ends = scratch.drive(&mut plugin);
    assert_eq!(scratch.read("r.out"), at(&scratch, "link"), "{ends:?}");
}

/// What the engine reads counts as what a host read before only where nobody wrote there since. The engine has a look at the path,
/// somebody writes the file, and only then the engine reads it: the host read what was there before that. Where nothing was
/// written, each path is looked at once, also a directory that many of the files are in.
#[test]
fn what_a_host_read_is_not_what_somebody_wrote_after_the_look_at_it() {
    let scratch = Scratch::new();
    let paths = ["a/in", "a/more", "b/in", "b/more"];
    paths.iter().for_each(|path| scratch.write(path, "1"));
    sleep(Duration::from_millis(60));
    let (then, at) = (Instant::now(), SystemTime::now());
    let engine = scratch.engine_of_host();
    engine.share_looks();
    let read = engine.as_read(then, at, paths.map(file).to_vec()).unwrap();
    assert!(read.iter().all(|(_, answer)| answer.is_some()), "nobody wrote anything: {read:?}");
    assert_eq!(engine.looked_again(), 0, "looks at a path that was looked at before");

    let engine = scratch.engine_of_host();
    engine.share_looks();
    let link = engine.as_read(then, at, vec![Question::Link("a/in".to_owned())]).unwrap();
    assert!(link[0].1.is_some(), "UNKNOWN: it changed before the write, so this shows nothing: {link:?}");
    sleep(Duration::from_millis(60));
    scratch.write("a/in", "2");
    let read = engine.as_read(then, at, vec![file("a/in")]).unwrap();
    assert_eq!(read[0].1, None, "the host read \"1\"");
}

/// `r` reads `d/../in` while `d` is a directory. While `r` runs, after that read, somebody puts a file at `d`, and `in` stays as
/// it was. The kernel goes on from no part of a path that is no directory, so the path leads nowhere now, and the next run has
/// `r` run again. Before, the engine's look went up out of `d` by the text of the path and found `in` as it was, so `r` was kept.
#[test]
fn a_path_that_goes_up_out_of_a_directory_that_became_a_file_while_the_unit_ran_leads_nowhere() {
    let scratch = Scratch::new();
    fs::create_dir_all(scratch.path("d")).unwrap();
    scratch.write("in", "1");
    let runs = Cell::new(0);
    let run = |name: &str| {
        runs.set(runs.get() + 1);
        scratch.write("r.out", &at(&scratch, "d/../in"));
        if runs.get() == 1 {
            sleep(Duration::from_millis(60));
            fs::remove_dir(scratch.path("d")).unwrap();
            scratch.write("d", "a file");
        }
        with_path(done(name, vec![Asked::Alone(file("d/../in"))]), "out", "r.out")
    };
    let mut plugin = Closures::new(vec![unit("r")], |_, asked| yes(asked), run);
    let first = scratch.drive(&mut plugin);
    assert_eq!(runs.get(), 1, "{first:?}");
    sleep(Duration::from_millis(60));
    let ends = scratch.drive(&mut plugin);
    assert_eq!(scratch.read("r.out"), at(&scratch, "d/../in"), "{first:?} then {ends:?}");
}
