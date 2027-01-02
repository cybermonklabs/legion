//! Where the engine puts a result back, it takes away what other results of the unit left. What it takes away has to be that and
//! nothing else: one place can have two paths, a file can have moved to another unit, and somebody can have left a link where an
//! output was. So a file goes only where that is certain. Where somebody can have it by another path, it stays, and a line says so.
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::aside;
use incremental::drive::{self, End, Now};
use incremental::engine::{AllUnits, Engine, OwnNames};
use incremental::message::{
    Answer, Asked, Claim, Full, Given, Kept, Output, PutAnswer, Question, Ran, Seen, ToPut, Unit,
};
use incremental::place::Below;
use incremental::store::{InUse, LOOKED_AT, Maker, Store, Withdrawal};
use incremental::world::World;
use std::cell::RefCell;
use std::collections::BTreeMap;
use std::fs;
use std::os::unix::fs::{MetadataExt, PermissionsExt, symlink};
use std::path::{Path, PathBuf};
use std::process::Command;
use std::time::{Duration, SystemTime};

thread_local! {
    static TOLD: RefCell<Vec<String>> = const { RefCell::new(Vec::new()) };
}

/// What the engine said beside the results since this was asked last, in this thread.
fn told() -> Vec<String> {
    TOLD.take()
}

/// Lets [`told`] hear what the engine says beside the results from now on. Each way to drive the engine does this itself, so
/// that a test hears its lines also where it runs alone.
fn hear() {
    aside::tell_by(|line| {
        eprintln!("{line}");
        TOLD.with_borrow_mut(|told| told.push(line.to_owned()));
    });
}

/// One run that asks for these units, or for all where it is none.
fn drive_units(
    scratch: &Scratch,
    units: Vec<Unit>,
    run: impl FnMut(&str) -> Ran,
    wanted: &[&str],
) -> BTreeMap<String, End> {
    hear();
    let mut plugin = Closures::new(units, |_, asked| yes(asked), run);
    plugin.root = Some(scratch.path(""));
    let mut engine =
        Engine::new(World::new(scratch.path("")), scratch.store(), Some(&mut plugin), Maker::default()).unwrap();
    let wanted: Vec<String> = wanted.iter().map(|one| (*one).to_owned()).collect();
    drive::drive(&mut engine, &wanted, 1).unwrap()
}

/// `make` writes the same text to the file that `which` names, or, behind `link `, makes a link to `b` there. `copy` needs it,
/// and writes what it finds there, or that it finds nothing. It runs where `turn` is another one than before.
fn drive_at(scratch: &Scratch, which: &str, turn: &str) -> BTreeMap<String, End> {
    drive_of(scratch, vec![unit("make"), needs("copy", &["make"])], which, turn)
}

/// The same with these of the two units.
fn drive_of(scratch: &Scratch, units: Vec<Unit>, which: &str, turn: &str) -> BTreeMap<String, End> {
    let run = |name: &str| {
        let which = scratch.read("which");
        let own = which.trim_start_matches("link ");
        if name == "copy" {
            let found = fs::read_to_string(scratch.path(own)).unwrap_or_else(|_| "nothing".to_owned());
            scratch.write("copied", &format!("{found}, {}", scratch.read("turn")));
            let asked = [file("which"), file("turn"), file(own)].map(Asked::Alone);
            return with_path(done(name, asked.to_vec()), "copied", "copied");
        }
        if own == which {
            scratch.write(own, "the same");
        } else {
            symlink("b", scratch.path(own)).unwrap();
        }
        with_path(done(name, vec![Asked::Alone(file("which"))]), "it", own)
    };
    scratch.write("which", which);
    scratch.write("turn", turn);
    drive_units(scratch, units, run, &[])
}

/// Each file in this directory, however deep.
fn tree(dir: &Path) -> Vec<String> {
    let below = names(dir).into_iter().flat_map(|name| match dir.join(&name) {
        below if below.is_dir() => tree(&below).iter().map(|one| format!("{name}/{one}")).collect(),
        _ => vec![name],
    });
    below.collect()
}

fn there(scratch: &Scratch) -> Vec<String> {
    names(&scratch.path("out"))
}

/// The names of the project `here`.
fn ours() -> OwnNames {
    [("project".to_owned(), [("here".to_owned(), None)].into())].into()
}

/// Units that say themselves what they make: `path` is a file with one text, the same for each, or with the one after ` = `,
/// `path/: a b` a directory with files of that text, and `path -> to` a link. `path => to` is a link that the unit makes and does
/// not name as its output. `turn reads path` says whether that is there, and `turn lists path` what is in it. `turn sees path` does
/// the first in part: the list of units names the file, and the record asks nothing about it. `turn names path` does the second by
/// a question of its own, whose answer rests on the directory. `path as it is` names what is there, and writes nothing. `waits` waits a
/// bit.
/// More than one are separated by `, `. `place|path` is in the place of that name.
struct Says<'s> {
    scratch: &'s Scratch,
    version: &'static str,
    places: BTreeMap<String, String>,
    /// What a unit needs. The others need nothing.
    needs: BTreeMap<&'static str, &'static str>,
    /// The units that no list of the project names, but only that of another unit.
    made: Vec<&'static str>,
    /// What another run does before this unit is claimed, once.
    meanwhile: Option<(&'static str, &'s dyn Fn())>,
    /// What somebody does as the plug-in is asked about this unit for the first time in a run.
    before_put: Option<(&'static str, &'s dyn Fn())>,
    /// What somebody does after the plug-in said that the outputs of this unit may be put back, and before the first is written.
    comes_back: Option<(&'static str, &'s dyn Fn())>,
    /// What another process does while this unit runs.
    as_it_runs: Option<(&'static str, &'s dyn Fn())>,
    /// What the plug-in says of each output of this unit that would be put back.
    says: Option<(&'static str, PutAnswer)>,
    /// What each unit found that ran and read something, in their order.
    found: RefCell<Vec<String>>,
    /// The units of which the last run or status told the plug-in that their outputs come back.
    come_back: RefCell<Vec<(String, Vec<String>)>>,
    /// Where the host has the files to which it makes links when it checks out.
    cache: Option<&'static str>,
    /// How the project names itself in its results.
    project: Option<&'static str>,
    /// The units of which the plug-in says that they are gone, where it says that itself, and of which it was asked each time.
    gone: Option<Vec<&'static str>>,
    asked_gone: RefCell<Vec<Vec<String>>>,
}

impl<'s> Says<'s> {
    fn new(scratch: &'s Scratch) -> Self {
        Self {
            scratch,
            version: "1",
            places: BTreeMap::new(),
            needs: BTreeMap::new(),
            made: Vec::new(),
            meanwhile: None,
            before_put: None,
            comes_back: None,
            as_it_runs: None,
            says: None,
            found: RefCell::default(),
            come_back: RefCell::default(),
            cache: None,
            project: None,
            gone: None,
            asked_gone: RefCell::default(),
        }
    }

    /// One run in which the units say this and the plug-in says that these are all units, that units read these paths which none makes,
    /// and that the project is `here`. Gives how the units ended and what was told.
    fn all(&self, says: &[(&'static str, &str)], units: &[&str], inputs: &[&str]) -> (String, Vec<String>) {
        told();
        let all = AllUnits {
            units: units.iter().map(|unit| (*unit).to_owned()).collect(),
            inputs: inputs.iter().map(|path| Below::from(*path)).collect(),
        };
        let ends = self.with(says, |engine| {
            engine.own_first(ours());
            engine.has_only(all);
            words(&drive::drive(engine, &[], 1).unwrap())
        });
        (ends, told())
    }

    /// One run in which the units say this, that asks for these, or for all where it is none.
    fn drive(&self, says: &[(&'static str, &str)], wanted: &[&str]) -> BTreeMap<String, End> {
        let wanted: Vec<String> = wanted.iter().map(|one| (*one).to_owned()).collect();
        self.with(says, |engine| drive::drive(engine, &wanted, 1).unwrap())
    }

    /// What a status says of all units that say this, which is what a run would do.
    fn status(&self, says: &[(&'static str, &str)]) -> BTreeMap<String, Now> {
        self.with(says, |engine| drive::status(engine, &[]).unwrap())
    }

    fn with<T>(&self, says: &[(&'static str, &str)], does: impl FnOnce(&mut Engine) -> T) -> T {
        let scratch = self.scratch;
        hear();
        says.iter().for_each(|(name, says)| scratch.write(&format!("says/{name}"), says));
        let of = |name: &&'static str| {
            needs(name, self.needs.get(name).as_slice().iter().map(|need| **need).collect::<Vec<_>>().as_slice())
        };
        let all = says.iter().map(|(name, _)| *name);
        let (made, named): (Vec<_>, Vec<_>) = all.partition(|name| self.made.contains(name));
        let mut units: Vec<Unit> = named.iter().map(of).collect();
        for (unit, (_, says)) in units.iter_mut().zip(says.iter().filter(|(name, _)| !self.made.contains(name))) {
            unit.sees = says.split_once(" sees ").map(|(_, path)| vec![Seen::Asked(file(path))]);
        }
        if !made.is_empty() {
            units.push(Unit { makes: true, ..unit("maker") });
        }
        let made = serde_json::json!(made.iter().map(of).collect::<Vec<_>>());
        let run = |name: &str| if name == "maker" { done(name, Vec::new()) } else { self.run(name) };
        let answer = |_: Option<&str>, asked: &Question| match asked {
            Question::Units(Some(_)) => value(made.clone()),
            Question::Own(kind, dir) => {
                let (listed, rests_on) = (names(&scratch.path(dir)).join(" "), [Question::Dir(dir.to_owned())]);
                match kind.as_str() {
                    "guesses" => {
                        Given::Full(Full { answer: Some(Answer::Found(listed)), rests_on: rests_on.into(), ..full() })
                    }
                    _ => layer(&listed, &rests_on),
                }
            }
            _ => yes(asked),
        };
        let mut plugin = Closures::new(units, answer, run);
        plugin.root = Some(scratch.path(""));
        plugin.version = self.version;
        plugin.places = self.places.clone();
        let mut meanwhile = self.meanwhile;
        plugin.claim = Some(Box::new(move |name, _| {
            let Some((_, does)) = meanwhile.take_if(|(unit, _)| *unit == name) else { return Claim::Mine };
            does();
            Claim::Again
        }));
        if let Some((unit, does)) = self.comes_back {
            plugin.comes_back = Some((unit.to_owned(), Box::new(does)));
        }
        if self.before_put.is_some() || self.says.is_some() {
            let mut before_put = self.before_put;
            plugin.before_put = Some(Box::new(move |name: &str, puts: &[ToPut]| {
                before_put.take_if(|(unit, _)| *unit == name).into_iter().for_each(|(_, does)| does());
                let says = self.says.as_ref().filter(|(unit, _)| *unit == name).map(|(_, says)| says.clone());
                vec![says.unwrap_or(PutAnswer::Put); puts.len()]
            }));
        }
        if let Some(gone) = &self.gone {
            plugin.gone = Some(Box::new(|units| {
                self.asked_gone.borrow_mut().push(units.iter().cloned().collect());
                gone.iter().map(|unit| (*unit).to_owned()).collect()
            }));
        }
        // A run takes the records of its own version in at once, and those of another one wait until somebody asks.
        let world = World::new(scratch.path("")).checking_out(self.cache.iter().map(|at| scratch.path(at)).collect());
        let store = Store::open_to_run(&scratch.store_dir()).unwrap();
        let by = self.project.iter().map(|name| ("project".to_owned(), (*name).to_owned())).collect();
        let maker = Maker { version: self.version.to_owned(), by, ..Maker::default() };
        let did = does(&mut Engine::new(world, store, Some(&mut plugin), maker).unwrap());
        *self.come_back.borrow_mut() = plugin.come_back.take();
        did
    }

    fn run(&self, name: &str) -> Ran {
        let scratch = self.scratch;
        self.as_it_runs.filter(|(unit, _)| *unit == name).into_iter().for_each(|(_, does)| does());
        let mut ran = done(name, vec![Asked::Alone(file(&format!("says/{name}")))]);
        for (number, one) in scratch.read(&format!("says/{name}")).split(", ").enumerate() {
            let (place, one) = one.split_once('|').unwrap_or(("", one));
            let at = |path: &str| self.places.get(place).map_or(path.to_owned(), |place| format!("{place}/{path}"));
            if one == "a text" {
                ran.outputs.insert(format!("output {number}"), Output::Text("the same".to_owned()));
                continue;
            }
            if one == "may miss something" {
                ran.complete = incremental::message::Complete::No("it skipped a part".into());
                continue;
            }
            if one == "fails" {
                ran.ended = incremental::message::Ended::Failed;
                continue;
            }
            if one == "waits" {
                // So that the times of what it writes say that it came after it was decided.
                std::thread::sleep(Duration::from_millis(30));
                continue;
            }
            if let Some((path, to)) = one.split_once(" => ") {
                let _ = fs::remove_file(scratch.path(path));
                symlink(to, scratch.path(path)).unwrap();
                continue;
            }
            let path = if let Some((path, to)) = one.split_once(" -> ") {
                let _ = fs::remove_file(scratch.path(&at(path)));
                symlink(to, scratch.path(&at(path))).unwrap();
                path
            } else if let Some((dir, files)) = one.split_once("/: ") {
                for one in files.split(' ') {
                    let Some((link, to)) = one.split_once('>') else {
                        scratch.write(&at(&format!("{dir}/{one}")), "the same");
                        continue;
                    };
                    let link = scratch.path(&at(&format!("{dir}/{link}")));
                    let _ = fs::remove_file(&link);
                    fs::create_dir_all(link.parent().unwrap()).unwrap();
                    symlink(to, link).unwrap();
                }
                dir
            } else if let Some((turn, read)) = one.split_once(" reads ").or_else(|| one.split_once(" sees ")) {
                let found = if scratch.path(read).exists() { "there" } else { "nothing" };
                let into = if name == "read" { "found" } else { "found.beside" };
                scratch.write(into, found);
                self.found.borrow_mut().push(format!("{turn}: {found}"));
                if one.contains(" reads ") {
                    ran.asked.push(Asked::Alone(file(read)));
                }
                into
            } else if let Some((kind, dir)) =
                ["names", "guesses"].into_iter().find_map(|kind| Some((kind, one.split_once(&format!(" {kind} "))?.1)))
            {
                let found = names(&scratch.path(dir)).join(" ");
                scratch.write("found", &found);
                ran.asked.push(got(own(kind, dir), &found));
                "found"
            } else if let Some((_, dir)) = one.split_once(" lists ") {
                let into = if name == "read" { "found" } else { "found.beside" };
                let found =
                    if scratch.path(dir).is_dir() { names(&scratch.path(dir)).join(" ") } else { "nothing".into() };
                scratch.write(into, &found);
                ran.asked.push(Asked::Alone(Question::Dir(dir.to_owned())));
                into
            } else if let Some(path) = one.strip_suffix(" as it is") {
                path
            } else {
                let (path, text) = one.split_once(" = ").unwrap_or((one, "the same"));
                scratch.write(&at(path), text);
                path
            };
            let path = Below { place: place.to_owned(), path: path.to_owned() };
            ran.outputs.insert(format!("output {number}"), Output::Path(path));
        }
        ran
    }
}

/// How each of these units ended, in one word each.
fn words(ends: &BTreeMap<String, End>) -> String {
    ends.iter().map(|(unit, end)| format!("{unit} {}", word(end))).collect::<Vec<_>>().join(", ")
}

/// How a unit ended, in one word.
fn word(end: &End) -> &'static str {
    match end {
        End::Kept(_) => "kept",
        End::Restored(_) => "restored",
        End::Ran(..) => "ran",
        _ => "failed",
    }
}

/// The file that a unit has now lies where an earlier result of it had one with the same text, by another path: one of the two
/// goes through a link. It is not what the other result left. Whoever needs it runs right after it is put back. Where it was gone
/// by then, that one had a wrong result, and the next run kept it.
#[test]
fn the_own_file_stays_where_another_result_had_it_by_another_path() {
    for (link, to, paths) in [("way", "out", ["way/a", "out/a"]), ("out", "real/out", ["out/a", "real/out/a"])] {
        for [before, now] in [paths, [paths[1], paths[0]]] {
            let scratch = Scratch::new();
            fs::create_dir_all(scratch.path(to)).unwrap();
            symlink(to, scratch.path(link)).unwrap();
            drive_at(&scratch, before, "1");
            drive_at(&scratch, now, "1");
            fs::remove_file(scratch.path(now)).unwrap();
            let run = || {
                let ends = drive_at(&scratch, now, "2");
                (["make", "copy"].map(|unit| word(&ends[unit])), scratch.read("copied"), there(&scratch))
            };
            let is_there = |ends| (ends, "the same, 2".to_owned(), vec!["a".to_owned()]);
            let runs = [run(), run()];
            assert_eq!(runs, [is_there(["restored", "ran"]), is_there(["kept", "kept"])], "{before}, then {now}");
        }
    }
}

/// The files that can be in `out/d`. What is not in `sub` is right in it.
const IN_DIR: [&str; 3] = ["x", "y", "sub/x"];

/// Whether one of these outputs is this file in `d`, or a directory that holds it. An output with a slash at its end is one.
fn has_in_dir(outputs: &[&str], file: &str, only_dirs: bool) -> bool {
    outputs.iter().filter_map(|output| output.split_once("/d/")).any(|(_, output)| {
        if output.is_empty() || output.ends_with('/') { file.starts_with(output) } else { !only_dirs && file == output }
    })
}

/// `make` has the outputs that `which` names, each with the same text in it, or in each file of a directory. `copy` needs `make`,
/// and writes which files it finds in `out/d`.
fn drive_dir(scratch: &Scratch, which: &[&str], turn: &str) -> [&'static str; 2] {
    let run = |name: &str| {
        if name == "copy" {
            scratch.write("copied", &format!("{}, {}", in_dir(scratch).join(" "), scratch.read("turn")));
            let asked = ["which", "turn", "out/d/x", "out/d/y", "out/d/sub/x"].map(|path| Asked::Alone(file(path)));
            return with_path(done(name, asked.to_vec()), "copied", "copied");
        }
        let (top, _) = which[0].split_once("/d/").unwrap();
        for one in IN_DIR.iter().filter(|one| has_in_dir(which, one, false)) {
            scratch.write(&format!("{top}/d/{one}"), "the same");
        }
        let ran = done(name, vec![Asked::Alone(file("which"))]);
        which.iter().fold(ran, |ran, own| with_path(ran, own, own.trim_end_matches('/')))
    };
    scratch.write("which", &which.join(" "));
    scratch.write("turn", turn);
    let ends = drive_units(scratch, vec![unit("make"), needs("copy", &["make"])], run, &[]);
    ["make", "copy"].map(|unit| word(&ends[unit]))
}

/// Which of the files are in `out/d`.
fn in_dir(scratch: &Scratch) -> Vec<&'static str> {
    IN_DIR.into_iter().filter(|one| scratch.path("out/d").join(one).is_file()).collect()
}

/// One result of a unit has files one by one, and another one the whole directory with them, or a directory further down. A file
/// that both have stays where one of them is put back, by whichever path, and however deep it is in the directory. A file that
/// only the other one has by itself goes, if no link leads to it, and so does a whole directory of the other one, if nothing of the
/// result of now is in it. Else that stays, and then nobody is kept who looks for a file in it that the result of now does not have.
/// A file of somebody's stays too. Where a link leads to a file of the other one, or the result of now has that file by a link, it stays too.
#[test]
fn what_a_result_has_stays_in_whichever_directory_another_one_had_it() {
    let both: [(&[&str], &[&str]); 11] = [
        (&["out/d/x"], &["out/d/"]),
        (&["way/d/x"], &["out/d/"]),
        (&["out/d/x"], &["way/d/"]),
        (&["out/d/x", "out/d/y", "out/d/sub/x"], &["out/d/"]),
        (&["way/d/x", "way/d/sub/x"], &["out/d/"]),
        (&["out/d/sub/"], &["out/d/"]),
        (&["way/d/sub/"], &["out/d/"]),
        (&["out/d/sub/"], &["way/d/"]),
        (&["out/d/x"], &["out/d/y"]),
        (&["way/d/x", "way/d/y"], &["out/d/sub/"]),
        (&["out/d/x", "out/d/sub/x"], &["way/d/y", "way/d/sub/x"]),
    ];
    for (before, now) in both.into_iter().flat_map(|(one, other)| [(one, other), (other, one)]) {
        for is_all_gone in [true, false] {
            let scratch = Scratch::new();
            fs::create_dir_all(scratch.path("out")).unwrap();
            symlink("out", scratch.path("way")).unwrap();
            drive_dir(&scratch, before, "1");
            drive_dir(&scratch, now, "1");
            let own = |one: &&str| has_in_dir(now, one, false);
            // A whole directory that has another file in it is another one, and is put back whole.
            let has_mine = !is_all_gone && !now.iter().any(|own| own.ends_with("/d/"));
            if has_mine {
                scratch.write("out/d/mine", "mine");
            }
            if is_all_gone {
                fs::remove_dir_all(scratch.path("out/d")).unwrap();
            } else {
                let lost = IN_DIR.iter().filter(|one| own(one)).max_by_key(|one| has_in_dir(before, one, false));
                fs::remove_file(scratch.path("out/d").join(lost.unwrap())).unwrap();
            }
            // Whether the older result had this file by itself, it is still there, and the path of the one or the other has a link.
            let is_unsure = IN_DIR.into_iter().any(|one| {
                let had = before.iter().find(|output| output.ends_with(&format!("/d/{one}")));
                had.is_some_and(|had| {
                    let is_same_way = had[..3] == now[0][..3];
                    let there = scratch.path("out/d").join(one).exists();
                    there
                        && if is_same_way {
                            !own(&one) && had.starts_with("way")
                        } else {
                            own(&one) || had.starts_with("way")
                        }
                })
            });
            // A whole directory of the older result goes only where nobody can have something in it.
            let is_in_one = |one: &str| {
                before.iter().filter(|had| had.ends_with('/') && has_in_dir(&[had], one, true)).any(|had| {
                    had.starts_with("way") || IN_DIR.iter().any(|other| own(other) && has_in_dir(&[had], other, true))
                })
            };
            let stays = |one: &&str| {
                own(one) || !is_all_gone && (is_in_one(one) || is_unsure && has_in_dir(before, one, false))
            };
            let there: Vec<&str> = IN_DIR.into_iter().filter(stays).collect();
            let run = || (drive_dir(&scratch, now, "2"), scratch.read("copied"), in_dir(&scratch));
            let is_there = |ends| (ends, format!("{}, 2", there.join(" ")), there.clone());
            let runs = [run(), run()];
            let case = format!("{before:?}, then {now:?}, all gone: {is_all_gone}");
            // Where a file stays that only the older result had, whoever looks for it runs each time.
            let copy = if there.iter().any(|one| !own(one)) { "ran" } else { "kept" };
            assert_eq!(runs, [is_there(["restored", "ran"]), is_there(["kept", copy])], "{case}");
            assert_eq!(scratch.path("out/d/mine").exists(), has_mine, "{case}");
        }
    }
}

/// A link leads deeper into the directory than to where that lies: nothing above the older path is that directory. And two
/// places of different names can be one directory. What the unit has stays, for whoever reads it then. Where an older file is
/// there to which such a link leads, it stays.
#[test]
fn what_a_result_has_stays_wherever_another_path_leads_into_it() {
    let places = [("top", "build"), ("side", "side/build")].map(|(name, at)| (name.to_owned(), at.to_owned()));
    let mut wrong = Vec::new();
    for (link, to, before, now, gone, own) in [
        ("way", "real/out", "way/x", "real/: out/x out/y", "real", "real/out/x"),
        ("way", "real/out", "way/x, way/y", "real/: out/x out/y", "real/out/x", "real/out/x"),
        ("way", "real/in/out", "way/d/: x", "real/: in/out/d/x in/y", "real", "real/in/out/d/x"),
        ("way", "real/out", "real/: out/x out/y", "way/x", "real/out/x", "real/out/x"),
        ("side/build", "../build", "top|lib/a", "side|lib/a", "build/lib/a", "build/lib/a"),
        ("side/build", "../build", "side|lib/a", "top|lib/a", "build/lib/a", "build/lib/a"),
        ("side/build", "../build", "side|lib/a", "top|lib/: a b", "build/lib", "build/lib/a"),
        ("side/build", "../build", "top|lib/a", "side|lib/: a b", "build/lib/a", "build/lib/a"),
        // The older file is there still, by a path without a link, and the result of now has it by one.
        ("side/build", "../build", "top|lib/a, top|lib/b", "side|lib/: a b", "build/lib/a", "build/lib/a"),
        ("side/build", "../build", "top|lib/a, top|lib/b", "side|lib/a, side|lib/b", "build/lib/a", "build/lib/a"),
    ] {
        let scratch = Scratch::new();
        let dir = scratch.path(link).parent().unwrap().to_owned();
        fs::create_dir_all(&dir).unwrap();
        fs::create_dir_all(dir.join(to)).unwrap();
        symlink(to, scratch.path(link)).unwrap();
        let says = Says { places: places.clone().into(), needs: [("read", "make")].into(), ..Says::new(&scratch) };
        // `read` is told another thing in the run after the loss, so it runs there.
        let drive = |make: &str, read: &str| {
            let ends = says.drive(&[("make", make), ("read", &format!("{read} reads {own}"))], &[]);
            (words(&ends), scratch.read("found"), scratch.path(own).exists())
        };
        drive(before, "read 1");
        drive(now, "read 1");
        let at = scratch.path(gone);
        if at.is_dir() {
            fs::remove_dir_all(&at).unwrap()
        } else {
            fs::remove_file(&at).unwrap()
        }
        let runs = [drive(now, "read 2"), drive(now, "read 2")];
        let right = ["make restored, read ran", "make kept, read kept"];
        let right = right.map(|ends| (ends.to_owned(), "there".to_owned(), true));
        if runs != right {
            wrong.push(format!("{before}, then {now}, without {gone}: {runs:?}"));
        }
    }
    assert!(wrong.is_empty(), "{wrong:#?}");
}

/// One earlier result named the file that it left by one path, and the next one by another. If the other one is only another
/// place of the plug-in, the file goes once, and that nothing is at the second path then is no fault. If it is a link, nobody can
/// tell what is behind that. By the path without a link it is certain, and the file goes all the same, so nothing stays.
#[test]
fn a_file_that_was_left_by_two_names_goes_once() {
    for second in ["top|b", "way/b"] {
        let scratch = Scratch::new();
        fs::create_dir_all(scratch.path("out")).unwrap();
        symlink("out", scratch.path("way")).unwrap();
        let places = [("top".to_owned(), "out".to_owned())].into();
        let says = Says { places, needs: [("read", "make")].into(), ..Says::new(&scratch) };
        let drive = |make: &str| says.drive(&[("make", make), ("read", "read")], &[]);
        for one in ["out/b", second, "out/a"] {
            drive(one);
        }
        fs::remove_file(scratch.path("out/a")).unwrap();
        assert_eq!(words(&drive("out/a")), "make restored, read kept", "{second}");
        assert_eq!((there(&scratch), told()), (vec!["a".to_owned()], vec![]), "{second}");
        assert_eq!(words(&drive("out/a")), "make kept, read kept", "{second}");

        // For a unit that the project does not have any more nothing can run. The file goes by its path without a link.
        let old = |path: &str| path.replace('b', "c");
        for old in [&old("out/b"), &old(second)] {
            says.drive(&[("old", old)], &[]);
        }
        let went = says.with(&[], |engine| engine.clear_gone(&["old".to_owned()].into()).unwrap());
        assert_eq!((went, scratch.path("out/c").exists(), told()), (1, false, vec![]), "{second}");
    }
}

/// The file has moved from `one` to `two`, and the run asks for `one` alone. Whose the file is now, the store says in a way that
/// the run does not come to: in results from before the version changed, of a unit that only another one's list names, or for a
/// directory in which somebody else wrote since then.
#[test]
fn the_file_of_a_unit_that_the_run_does_not_come_to_stays() {
    let mut wrong = Vec::new();
    for (case, version, made, before, now, note) in [
        ("of this version", "1", vec![], "out/b", "out/b", None),
        ("of an older version", "2", vec![], "out/b", "out/b", None),
        ("made by a unit", "1", vec!["two"], "out/b", "out/b", None),
        ("with a note beside it", "1", vec![], "out/d/x", "out/d/: x", Some("out/d/note")),
        ("in a directory that a link leads into", "1", vec![], "way/x", "out/: d/x c", None),
    ] {
        let scratch = Scratch::new();
        fs::create_dir_all(scratch.path("out/d")).unwrap();
        symlink("out/d", scratch.path("way")).unwrap();
        let mut says = Says { made, ..Says::new(&scratch) };
        says.drive(&[("one", before), ("two", "far/c")], &[]);
        let both = [("one", "far/a"), ("two", now)];
        says.drive(&both, &[]);
        says.version = version;
        let is_new = word(&says.drive(&both, &["one"])["one"]);
        assert_eq!(is_new, if version == "1" { "kept" } else { "ran" }, "{case}");
        note.into_iter().for_each(|note| scratch.write(note, "somebody's"));
        let was = tree(&scratch.path("out"));
        fs::remove_file(scratch.path("far/a")).unwrap();
        let ends = says.drive(&both, &["one"]);
        let now = tree(&scratch.path("out"));
        if (word(&ends["one"]), &now) != ("restored", &was) {
            wrong.push(format!("{case}: {}, there was {was:?} and is {now:?}", words(&ends)));
        }
    }
    assert!(wrong.is_empty(), "{wrong:#?}");
}

/// `list` makes the link `way`, by which `two` names its file, and does not say so. The link is gone as the run begins and comes
/// back in it, as `list` runs. The file is `two`'s all the same, whether the run asks for that one too and is done with it by
/// then, or not.
#[test]
fn the_file_of_another_unit_stays_where_the_link_to_it_comes_back_in_the_same_run() {
    for wanted in [&["one"][..], &[]] {
        let scratch = Scratch::new();
        fs::create_dir_all(scratch.path("out")).unwrap();
        let says = Says { needs: [("two", "list"), ("one", "list")].into(), ..Says::new(&scratch) };
        says.drive(&[("list", "note = 1, way => out"), ("one", "out/b")], &[]);
        let drive =
            |list, wanted: &[&str]| words(&says.drive(&[("list", list), ("two", "way/b"), ("one", "out/a")], wanted));
        assert_eq!(drive("note = 1, way => out", &[]), "list kept, one ran, two ran");
        ["way", "out/a"].iter().for_each(|path| fs::remove_file(scratch.path(path)).unwrap());
        let ends = drive("note = 2, way => out", wanted);
        let two = if wanted.is_empty() { ", two kept" } else { "" };
        assert_eq!(ends, format!("list ran, one restored{two}"));
        assert_eq!(there(&scratch), ["a", "b"], "{wanted:?}: {ends}");
    }
}

/// Somebody wrote to a file after a result left it. It is not as that result had it, so it is his: it stays, and the unit is put
/// back.
#[test]
fn a_file_that_was_left_and_changed_since_stays() {
    let scratch = Scratch::new();
    let says = Says::new(&scratch);
    let drive = |make: &str| words(&says.drive(&[("make", make)], &[]));
    drive("out/b");
    drive("out/a");
    scratch.write("out/b", "somebody's");
    fs::remove_file(scratch.path("out/a")).unwrap();
    assert_eq!(drive("out/a"), "make restored");
    assert_eq!((there(&scratch).join(" "), scratch.read("out/b")), ("a b".to_owned(), "somebody's".to_owned()));
}

/// `two` had a file at the old place of `one` once, but with another text. What lies there is what `one` left, and it goes.
#[test]
fn a_file_that_another_unit_had_with_another_text_goes() {
    let scratch = Scratch::new();
    let says = Says::new(&scratch);
    says.drive(&[("one", "far/a"), ("two", "out/b = another")], &[]);
    says.drive(&[("one", "out/b"), ("two", "far/c")], &[]);
    let now = [("one", "out/a"), ("two", "far/c")];
    says.drive(&now, &[]);
    fs::remove_file(scratch.path("out/a")).unwrap();
    let ends = says.drive(&now, &["one"]);
    assert_eq!((words(&ends), there(&scratch).join(" ")), ("one restored".to_owned(), "a".to_owned()));
}

/// A unit also gives a link to the directory in which an older result of it left a file. Whoever reads through that link reads the
/// file too, so the file stays.
#[test]
fn a_file_stays_where_an_output_leads_to_its_directory() {
    let scratch = Scratch::new();
    let says = Says::new(&scratch);
    let drive = |make: &str| says.drive(&[("make", make)], &[]);
    drive("out/b, latest -> out");
    drive("far/a, latest -> out");
    fs::remove_file(scratch.path("far/a")).unwrap();
    let ends = [(); 2].map(|()| words(&drive("far/a, latest -> out")));
    assert_eq!((ends, there(&scratch)), (["make restored", "make kept"].map(str::to_owned), vec!["b".to_owned()]));
}

/// `late` is decided once `early` was given out, and an earlier result of `late` had the file that `early` has now. Whoever reads
/// that finds it.
#[test]
fn what_was_put_back_for_a_unit_stays_in_a_later_round() {
    let scratch = Scratch::new();
    let says = Says { needs: [("late", "early"), ("read", "late")].into(), ..Says::new(&scratch) };
    let read = ["read 1 reads out/b", "read 2 reads out/b"];
    says.drive(&[("early", "out/c"), ("late", "out/b"), ("read", read[0])], &[]);
    let now = |read| [("early", "out/b"), ("late", "out/a"), ("read", read)];
    says.drive(&now(read[0]), &[]);
    ["out/a", "out/b"].iter().for_each(|path| fs::remove_file(scratch.path(path)).unwrap());
    let runs =
        [(); 2].map(|()| (words(&says.drive(&now(read[1]), &[])), scratch.read("found"), there(&scratch).join(" ")));
    let right = ["early restored, late restored, read ran", "early kept, late kept, read kept"];
    assert_eq!(runs, right.map(|ends| (ends.to_owned(), "there".to_owned(), "a b".to_owned())));
}

/// `one` waits for another run, which makes `two` meanwhile, and `two` has its file where an older result of `one` had one with the
/// same text. The engine had looked for whose files are there before that, as `early` had left one. The file of `two` stays.
#[test]
fn the_file_of_a_unit_that_another_run_made_meanwhile_stays() {
    let scratch = Scratch::new();
    let needs = BTreeMap::from([("one", "early")]);
    let says = Says { needs: needs.clone(), ..Says::new(&scratch) };
    says.drive(&[("early", "out/e1"), ("one", "out/b")], &[]);
    let now = [("early", "out/e2"), ("one", "out/c")];
    assert_eq!(words(&says.drive(&now, &[])), "early ran, one ran");
    ["out/e2", "out/b", "out/c"].iter().for_each(|path| fs::remove_file(scratch.path(path)).unwrap());
    let other_run = || {
        assert_eq!(there(&scratch), ["e2"], "what `early` had left is away by now");
        assert_eq!(words(&Says::new(&scratch).drive(&[("two", "out/b")], &[])), "two ran");
    };
    let says = Says { needs, meanwhile: Some(("one", &other_run)), ..Says::new(&scratch) };
    assert_eq!(words(&says.drive(&now, &[])), "early restored, one restored");
    assert_eq!(there(&scratch), ["b", "c", "e2"]);
}

/// `first` left a file, so the engine looks for whose files are there while the link `way` is missing. `list` makes that again, and
/// then the file is `two`'s, whose directory lies behind it.
#[test]
fn whose_a_file_is_counts_from_the_moment_in_which_it_would_go() {
    let scratch = Scratch::new();
    fs::create_dir_all(scratch.path("out")).unwrap();
    let needs = [("list", "first"), ("one", "list"), ("two", "list")].into();
    let says = Says { needs, ..Says::new(&scratch) };
    let list = |turn| ("list", if turn == 1 { "note = 1, way => out" } else { "note = 2, way => out" });
    says.drive(&[("first", "out/f1"), list(1), ("one", "out/d/x"), ("two", "far/c")], &[]);
    let now = |turn| [("first", "out/f2"), list(turn), ("one", "far/a"), ("two", "way/d/: x")];
    assert_eq!(words(&says.drive(&now(1), &[])), "first ran, list kept, one ran, two ran");
    ["way", "out/f2", "far/a"].iter().for_each(|path| fs::remove_file(scratch.path(path)).unwrap());
    assert_eq!(words(&says.drive(&now(2), &["one"])), "first restored, list ran, one restored");
    assert_eq!(tree(&scratch.path("out")), ["d/x", "f2"]);
}

/// One output of a unit can lie in another one, or at its place by another path. The second one is put over a part of the first,
/// and that is no reason to run the unit.
#[test]
fn a_unit_is_put_back_whose_outputs_lie_in_one_another() {
    for (make, gone) in [
        ("out/d/: x y, out/d/x", "out/d"),
        ("out/d/x, out/d/: x y", "out/d"),
        ("out/d/: x y, out/d/x", "out/d/x"),
        ("way/a, out/a", "out/a"),
        ("out/a, way/a", "out/a"),
        ("way/d/: x y, out/d/x", "out/d"),
        ("out/d/x, way/d/: x y", "out/d/x"),
    ] {
        // One that comes back after another one of the unit finds that one there, which is nobody's. Through a link that is newer than
        // the result nothing is replaced that no result had there.
        let edited: &[bool] = if make.contains("way") { &[false] } else { &[false, true] };
        for is_edited in edited.iter().copied() {
            let scratch = Scratch::new();
            fs::create_dir_all(scratch.path("out")).unwrap();
            symlink("out", scratch.path("way")).unwrap();
            let says = Says::new(&scratch);
            says.drive(&[("make", make)], &[]);
            let (at, was) = (scratch.path(gone), tree(&scratch.path("out")));
            if is_edited {
                fs::write(if at.is_dir() { at.join("x") } else { at }, "edited").unwrap()
            } else if at.is_dir() {
                fs::remove_dir_all(at).unwrap()
            } else {
                fs::remove_file(at).unwrap()
            }
            let ends = [(); 2].map(|()| words(&says.drive(&[("make", make)], &[])));
            assert_eq!(ends, ["make restored", "make kept"], "{make}, {gone}, edited: {is_edited}");
            assert_eq!(tree(&scratch.path("out")), was, "{make}, {gone}, edited: {is_edited}");
        }
    }
}

/// The file that one unit left has the name of the directory in which the file of another one lies now. All come back in one run,
/// whichever is the first: also where each is in the way of the next one, or two in the way of each other.
#[test]
fn a_file_that_was_left_is_not_in_the_way_of_another_unit() {
    for units in [
        [("one", "out/d", "out/a"), ("two", "far/2", "out/d/x")].as_slice(),
        &[("two", "far/2", "out/d/x"), ("one", "out/d", "out/a")],
        &[("two", "far/2", "out/d/x"), ("one", "out/d", "out/d/a")],
        &[("one", "out/1", "out/2/x"), ("two", "out/2", "out/3/x"), ("three", "out/3", "out/4")],
        &[("one", "out/d", "out/e/x"), ("two", "out/e", "out/d/x")],
    ] {
        let scratch = Scratch::new();
        let says = Says::new(&scratch);
        let was: Vec<_> = units.iter().map(|(name, was, _)| (*name, *was)).collect();
        let now: Vec<_> = units.iter().map(|(name, _, now)| (*name, *now)).collect();
        says.drive(&was, &[]);
        fs::remove_dir_all(scratch.path("out")).unwrap();
        says.drive(&now, &[]);
        fs::remove_dir_all(scratch.path("out")).unwrap();
        was.iter().for_each(|(_, path)| scratch.write(path, "the same"));
        let foreseen = says.status(&now);
        assert!(foreseen.values().all(|now| matches!(now, Now::Restores(..))), "{units:?}: {foreseen:?}");
        let ends = says.drive(&now, &[]);
        assert!(ends.values().all(|end| word(end) == "restored"), "{units:?}: {}", words(&ends));
        assert!(now.iter().all(|(_, path)| scratch.read(path) == "the same"), "{units:?}");
        assert!(was.iter().all(|(_, path)| !scratch.path(path).is_file()), "{units:?}");
    }
}

/// What goes frees its own place and no other one. Another unit has an output of the same name in another directory, and somebody
/// has a directory there: that is in its way as ever, and a status says so.
#[test]
fn a_file_that_goes_frees_only_its_own_place() {
    let scratch = Scratch::new();
    let says = Says::new(&scratch);
    says.drive(&[("one", "out/b"), ("two", "far/b")], &[]);
    let now = [("one", "out/a"), ("two", "far/b")];
    says.drive(&now, &[]);
    fs::remove_file(scratch.path("out/a")).unwrap();
    fs::remove_file(scratch.path("far/b")).unwrap();
    scratch.write("far/b/own", "somebody's");
    let foreseen = says.status(&now);
    assert!(matches!(foreseen["two"], Now::Unplaced(_)), "{foreseen:?}");
    assert_eq!(words(&says.drive(&now, &[])), "one restored, two failed");
    assert_eq!((there(&scratch), scratch.read("far/b/own")), (vec!["a".to_owned()], "somebody's".to_owned()));
}

/// What was left goes once the plug-in was asked, and before anything is put back. Where the output can not be put back then, nobody
/// says that the unit has it: something was withdrawn meanwhile, the store lost it, or somebody has a directory there.
#[test]
fn nothing_is_said_to_be_there_that_could_not_be_put_back() {
    for (case, first, second) in
        [("withdrawn", "ran", "kept"), ("lost", "ran", "kept"), ("in the way", "failed", "restored")]
    {
        let scratch = Scratch::new();
        let mut says = Says::new(&scratch);
        says.drive(&[("one", "out/b")], &[]);
        says.drive(&[("one", "out/a")], &[]);
        fs::remove_file(scratch.path("out/a")).unwrap();
        let does = || {
            assert!(
                there(&scratch).contains(&"b".to_owned()),
                "{case}: the plug-in is asked before anything is written"
            );
            match case {
                "withdrawn" => {
                    let gone = Withdrawal::Record { id: "another".to_owned(), why: "a doubt".to_owned() };
                    scratch.store().withdraw(&gone).unwrap();
                }
                "lost" => {
                    let objects = scratch.store_dir().join("objects");
                    fs::remove_dir_all(&objects).unwrap();
                    fs::create_dir(objects).unwrap();
                }
                _ => scratch.write("out/a/own", "somebody's"),
            }
        };
        says.before_put = Some(("one", &does));
        assert_eq!(words(&says.drive(&[("one", "out/a")], &[])), format!("one {first}"), "{case}");
        says.before_put = None;
        if case == "in the way" {
            assert_eq!(
                tree(&scratch.path("out")),
                ["a/own", "b"],
                "nothing of the unit can come back, so nothing goes"
            );
            fs::remove_dir_all(scratch.path("out/a")).unwrap();
        }
        assert_eq!(words(&says.drive(&[("one", "out/a")], &[])), format!("one {second}"), "{case}");
        assert_eq!((there(&scratch), scratch.read("out/a")), (vec!["a".to_owned()], "the same".to_owned()), "{case}");
    }
}

/// The file at the old place is the output of now, by a link that is not there as the run begins and is back before the output is.
/// The file can go, as nobody can tell whose it is by then, and it is there in the end.
#[test]
fn the_own_file_is_there_in_the_end_where_the_link_to_it_comes_back_in_the_same_run() {
    let scratch = Scratch::new();
    fs::create_dir_all(scratch.path("out")).unwrap();
    let link = || symlink("out", scratch.path("way")).unwrap();
    let mut says = Says::new(&scratch);
    says.drive(&[("one", "out/b")], &[]);
    link();
    let now = [("one", "way/b")];
    assert_eq!(words(&says.drive(&now, &[])), "one ran");
    fs::remove_file(scratch.path("way")).unwrap();
    says.before_put = Some(("one", &link));
    let is_there = |ends| (ends, vec!["b".to_owned()], "the same".to_owned());
    let ends = words(&says.drive(&now, &[]));
    assert_eq!((ends, there(&scratch), scratch.read("way/b")), is_there("one restored".to_owned()));
    says.before_put = None;
    let ends = words(&says.drive(&now, &[]));
    assert_eq!((ends, there(&scratch), scratch.read("way/b")), is_there("one kept".to_owned()));
}

/// The host checks out by links to one file of its cache, or by further names of it. Then what a result left and what the unit has
/// now are one file. The name that was left goes, and the others stay.
#[test]
fn what_was_left_goes_where_the_host_has_one_file_for_all() {
    for is_link in [true, false] {
        let scratch = Scratch::new();
        let says = Says { cache: Some("cache"), ..Says::new(&scratch) };
        says.drive(&[("one", "out/b"), ("two", "out/d/: x")], &[]);
        let now = [("one", "out/a, out/c"), ("two", "out/d/: x")];
        says.drive(&now, &[]);
        scratch.write("cache/on/file", "the same");
        for path in ["out/a", "out/b", "out/d/x"] {
            let (from, to) = (scratch.path("cache/on/file"), scratch.path(path));
            fs::remove_file(&to).unwrap();
            if is_link && path != "out/d/x" { symlink(from, to).unwrap() } else { fs::hard_link(from, to).unwrap() }
        }
        fs::remove_file(scratch.path("out/c")).unwrap();
        let ends = says.drive(&now, &[]);
        assert_eq!(words(&ends), "one restored, two kept");
        assert_eq!(tree(&scratch.path("out")), ["a", "c", "d/x"], "{is_link}");
        assert_eq!(fs::read_link(scratch.path("out/a")).is_ok(), is_link, "it was in its place");
    }
}

/// Somebody put a link in the place of `two`'s output that leads to what `one` left, with the same text. So `two` has its output by
/// that link, and the file stays, whether the run asks for `two` or not.
#[test]
fn a_file_to_which_the_output_of_another_unit_leads_stays() {
    for wanted in [&["one"][..], &[]] {
        let scratch = Scratch::new();
        let says = Says::new(&scratch);
        says.drive(&[("one", "out/b"), ("two", "out/t")], &[]);
        let now = [("one", "out/a"), ("two", "out/t")];
        says.drive(&now, &[]);
        ["out/a", "out/t"].iter().for_each(|path| fs::remove_file(scratch.path(path)).unwrap());
        symlink("b", scratch.path("out/t")).unwrap();
        let ends = says.drive(&now, wanted);
        assert_eq!((word(&ends["one"]), there(&scratch).join(" ")), ("restored", "a b t".to_owned()), "{wanted:?}");
        assert!(ends.get("two").is_none_or(|end| word(end) == "kept"), "{}", words(&ends));
        assert_eq!(scratch.read("out/t"), "the same");
    }
}

/// A link that lies in a directory which the unit has as a whole is a part of that, also where an older result had the link alone.
#[test]
fn a_link_in_the_directory_of_a_unit_stays() {
    let scratch = Scratch::new();
    let says = Says::new(&scratch);
    let drive = |make: &str| words(&says.drive(&[("make", make)], &[]));
    drive("out/d/x, out/d/l -> x");
    drive("out/d/: x l>x, out/c");
    fs::remove_file(scratch.path("out/c")).unwrap();
    assert_eq!(drive("out/d/: x l>x, out/c"), "make restored");
    assert_eq!(tree(&scratch.path("out")), ["c", "d/l", "d/x"]);
}

/// Somebody has a link of his own where an older result had a file, and the link leads to the same text. It is no file that a
/// result left: it stays, and the unit is put back.
#[test]
fn a_link_of_somebody_at_the_old_place_stays() {
    let scratch = Scratch::new();
    let says = Says::new(&scratch);
    let drive = |make: &str| words(&says.drive(&[("make", make)], &[]));
    drive("out/b");
    drive("out/a");
    scratch.write("far/own", "the same");
    ["out/a", "out/b"].iter().for_each(|path| fs::remove_file(scratch.path(path)).unwrap());
    symlink("../far/own", scratch.path("out/b")).unwrap();
    assert_eq!(drive("out/a"), "make restored");
    assert_eq!(there(&scratch), ["a", "b"]);
}

/// What `one` left is there still, and who reads by a link that a unit has as its output comes to it: by one that leads to it, or
/// by the link that `one` itself left. Whoever reads finds the file. The link in the directory of `two` lies at the very place, so
/// there the file is `two`'s.
#[test]
fn a_file_stays_to_which_a_link_of_a_unit_leads() {
    for (case, before, now, read) in [
        ("its own link", ["out/b", "far/c"], ["out/t -> b, far/a", "far/c"], "out/t"),
        ("the link of another one", ["out/b", "far/c"], ["far/a", "out/t -> b"], "out/t"),
        ("a link that is left", ["way -> out", "far/c"], ["far/a", "way/b"], "way/b"),
        ("the link of a host", ["out/d/x", "far/c"], ["far/a", "the link of a host"], "out/d/x"),
    ] {
        let scratch = Scratch::new();
        fs::create_dir_all(scratch.path("out")).unwrap();
        scratch.write("cache/on/file", "the same");
        let needs = [("one", "two"), ("read", "one")].into();
        let says = Says { needs, cache: Some("cache"), ..Says::new(&scratch) };
        let on = format!("out/d/: x>{}", scratch.path("cache/on/file").display());
        let drive = |[one, two]: [&str; 2], turn: u32| {
            let two = if two == "the link of a host" { &on } else { two };
            let read = format!("read {turn} reads {read}");
            words(&says.drive(&[("one", one), ("two", two), ("read", &read)], &[]))
        };
        drive(before, 1);
        drive(now, 1);
        fs::remove_file(scratch.path("far/a")).unwrap();
        // What `two` left itself is not what this is about.
        if now[1] != "far/c" {
            fs::remove_file(scratch.path("far/c")).unwrap();
        }
        says.found.borrow_mut().clear();
        let ends = [drive(now, 2), drive(now, 2)];
        // What is read there is what `one` left, except where it is `two`'s.
        let (read, found) = if case == "the link of a host" { ("kept", 1) } else { ("ran", 2) };
        let right = ["one restored, read ran, two kept".to_owned(), format!("one kept, read {read}, two kept")];
        assert_eq!(ends, right, "{case}");
        assert_eq!(*says.found.borrow(), vec!["read 2: there"; found], "{case}");
    }
}

/// `two` has a directory with the file that `one` left, and the store lost the list of what is in it. So nobody can tell, and the
/// file stays, whether the run asks for `two` or not.
#[test]
fn a_file_stays_in_a_directory_whose_list_is_lost() {
    for wanted in [&["one"][..], &[]] {
        let scratch = Scratch::new();
        let says = Says::new(&scratch);
        says.drive(&[("one", "out/d/x"), ("two", "far/c")], &[]);
        let now = [("one", "far/a"), ("two", "out/d/: x")];
        says.drive(&now, &[]);
        fs::remove_file(scratch.path("far/a")).unwrap();
        let objects = scratch.store_dir().join("objects");
        let mut lists: Vec<_> = tree(&objects).into_iter().map(|one| objects.join(one)).collect();
        lists.retain(|one| fs::read(one).unwrap() != b"the same");
        assert!(!lists.is_empty(), "UNKNOWN: no list is in the store");
        lists.iter().for_each(|list| fs::remove_file(list).unwrap());
        let ends = says.drive(&now, wanted);
        assert_eq!((word(&ends["one"]), scratch.path("out/d/x").exists()), ("restored", true), "{wanted:?}: {ends:?}");
    }
}

/// Refuses this call in this thread and in each that it starts, as an older kernel or a sandbox does.
fn refuse(call: libc::c_long, error: i32) {
    let step = |code: u32, k: u32, no: u8| libc::sock_filter { code: u16::try_from(code).unwrap(), jt: 0, jf: no, k };
    let (call, error) = (u32::try_from(call).unwrap(), error.unsigned_abs());
    let mut steps = [
        step(libc::BPF_LD | libc::BPF_W | libc::BPF_ABS, 0, 0),
        step(libc::BPF_JMP | libc::BPF_JEQ | libc::BPF_K, call, 1),
        step(libc::BPF_RET | libc::BPF_K, libc::SECCOMP_RET_ERRNO | error, 0),
        step(libc::BPF_RET | libc::BPF_K, libc::SECCOMP_RET_ALLOW, 0),
    ];
    let program = libc::sock_fprog { len: 4, filter: steps.as_mut_ptr() };
    // SAFETY: both change only what this thread may call, and the kernel copies the four steps.
    let done = unsafe {
        libc::prctl(libc::PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0)
            | libc::prctl(libc::PR_SET_SECCOMP, libc::SECCOMP_MODE_FILTER, &raw const program)
    };
    assert_eq!(done, 0, "UNKNOWN: no call can be refused here");
}

/// An older kernel does not have the call that opens a path with no link on it, and a sandbox can refuse it. What goes is the same.
#[test]
fn a_file_goes_on_each_kernel() {
    for error in [libc::ENOSYS, libc::EPERM] {
        let does = move || {
            let scratch = Scratch::new();
            let says = Says::new(&scratch);
            says.drive(&[("one", "out/b")], &[]);
            says.drive(&[("one", "out/a")], &[]);
            fs::remove_file(scratch.path("out/a")).unwrap();
            refuse(libc::SYS_openat2, error);
            let ends = says.drive(&[("one", "out/a")], &[]);
            assert_eq!((words(&ends), there(&scratch).join(" ")), ("one restored".to_owned(), "a".to_owned()));
        };
        std::thread::spawn(does).join().unwrap();
    }
}

/// The two files of two units are one file with two names, as where a host has each text once. What `one` left is one of these
/// names, and nobody's: it goes, and the other one stays.
#[test]
fn a_name_goes_where_another_unit_has_another_name_of_the_file() {
    for path in ["out/c", "far/b"] {
        let scratch = Scratch::new();
        let says = Says::new(&scratch);
        let two = format!("{path} = ");
        says.drive(&[("one", "out/b = "), ("two", &two)], &[]);
        says.drive(&[("one", "out/a = "), ("two", &two)], &[]);
        ["out/a", path].iter().for_each(|path| fs::remove_file(scratch.path(path)).unwrap());
        fs::hard_link(scratch.path("out/b"), scratch.path(path)).unwrap();
        assert_eq!(words(&says.drive(&[("one", "out/a = "), ("two", &two)], &[])), "one restored, two kept", "{path}");
        assert!(scratch.path(path).exists() && scratch.path("out/a").exists() && !scratch.path("out/b").exists());
    }
}

/// The plug-in says to leave what is at the place of `two`'s output. That is not as the output was, and what `one` had is there, or
/// in it. It stays, whether `two` was decided before or is in this round.
#[test]
fn what_the_plug_in_leaves_for_another_unit_stays() {
    for needs in [vec![("one", "two")], vec![]] {
        for (left, two, changed) in [("out/b", "out/b = 2", "out/b"), ("out/d/x", "waits, out/d/: x y", "out/d/y")] {
            let scratch = Scratch::new();
            let mut says = Says { needs: needs.iter().copied().collect(), ..Says::new(&scratch) };
            says.drive(&[("one", left), ("two", "far/c")], &[]);
            let now = [("one", "far/a"), ("two", two)];
            says.drive(&now, &[]);
            scratch.write(changed, if changed == left { "the same" } else { "somebody's" });
            ["far/a", "far/c"].iter().for_each(|path| fs::remove_file(scratch.path(path)).unwrap());
            says.says = Some(("two", PutAnswer::Leave("it is somebody's".to_owned())));
            let ends = says.drive(&now, &[]);
            assert_eq!(scratch.read(left), "the same", "{two}, {needs:?}: {}", words(&ends));
            assert_eq!(words(&ends), "one restored, two kept", "{two}, {needs:?}");
        }
    }
}

/// The plug-in is asked before anything of a unit is written. Where it lets nothing of it come back, what an older result left stays.
/// It hears once that the outputs come back.
#[test]
fn nothing_goes_where_the_plug_in_lets_nothing_come_back() {
    let scratch = Scratch::new();
    let mut says = Says::new(&scratch);
    says.drive(&[("one", "out/b")], &[]);
    says.drive(&[("one", "out/a")], &[]);
    fs::remove_file(scratch.path("out/a")).unwrap();
    for (answer, does, left) in [
        (PutAnswer::Refuse("it is somebody's".to_owned()), "failed", "b"),
        (PutAnswer::Leave("it is somebody's".to_owned()), "kept", "b"),
        (PutAnswer::Put, "restored", "a"),
    ] {
        says.says = Some(("one", answer));
        assert_eq!(words(&says.drive(&[("one", "out/a")], &[])), format!("one {does}"));
        assert_eq!(there(&scratch), [left], "{does}");
        let heard = vec![("one".to_owned(), vec!["output 0".to_owned()])];
        assert_eq!(*says.come_back.borrow(), if does == "restored" { heard } else { vec![] }, "{does}");
    }
}

/// The plug-in hears which outputs the result that comes back has, also those that are in their places already: what lies there of
/// another result and is none of them can go before the first output comes.
#[test]
fn the_plug_in_hears_each_output_of_the_result_that_comes_back() {
    let scratch = Scratch::new();
    let says = Says::new(&scratch);
    says.drive(&[("one", "out/a, out/c")], &[]);
    fs::remove_file(scratch.path("out/a")).unwrap();
    assert_eq!(words(&says.drive(&[("one", "out/a, out/c")], &[])), "one restored");
    assert_eq!(there(&scratch), ["a", "c"]);
    let heard = vec![("one".to_owned(), vec!["output 0".to_owned(), "output 1".to_owned()])];
    assert_eq!(*says.come_back.borrow(), heard);
}

/// Somebody puts a directory where the file was that `one` left, right before that would go. It stays, and `one` is put back.
#[test]
fn a_unit_is_put_back_beside_a_directory_that_came_there() {
    let scratch = Scratch::new();
    let mut says = Says::new(&scratch);
    says.drive(&[("one", "out/b")], &[]);
    says.drive(&[("one", "out/a")], &[]);
    fs::remove_file(scratch.path("out/a")).unwrap();
    let does = || {
        fs::remove_file(scratch.path("out/b")).unwrap();
        scratch.write("out/b/own", "somebody's");
    };
    says.before_put = Some(("one", &does));
    assert_eq!(words(&says.drive(&[("one", "out/a")], &[])), "one restored");
    assert_eq!(tree(&scratch.path("out")), ["a", "b/own"]);
}

/// `one` left a file in a directory in which nobody may write now, so it can't be taken away. It stays, and `one` is put back.
#[test]
fn a_unit_is_put_back_beside_what_can_not_be_taken_away() {
    if unsafe { libc::geteuid() } == 0 {
        return; // root may take away any file
    }
    let scratch = Scratch::new();
    let says = Says::new(&scratch);
    says.drive(&[("one", "shut/b")], &[]);
    says.drive(&[("one", "out/a")], &[]);
    fs::remove_file(scratch.path("out/a")).unwrap();
    let set = |mode| fs::set_permissions(scratch.path("shut"), fs::Permissions::from_mode(mode)).unwrap();
    set(0o555);
    let ends = says.drive(&[("one", "out/a")], &[]);
    set(0o755);
    assert_eq!(words(&ends), "one restored");
    assert_eq!((scratch.read("shut/b"), scratch.read("out/a")), ("the same".to_owned(), "the same".to_owned()));
}

/// Somebody writes to the file that `one` left while the plug-in is asked about `one`, right before the file would go. It is his from
/// then on: it stays, and `one` is put back.
#[test]
fn a_file_stays_that_changed_right_before_it_would_go() {
    let scratch = Scratch::new();
    let mut says = Says::new(&scratch);
    says.drive(&[("one", "out/b")], &[]);
    says.drive(&[("one", "out/a")], &[]);
    fs::remove_file(scratch.path("out/a")).unwrap();
    let does = || scratch.write("out/b", "somebody");
    says.before_put = Some(("one", &does));
    assert_eq!(words(&says.drive(&[("one", "out/a")], &[])), "one restored");
    assert_eq!((there(&scratch).join(" "), scratch.read("out/b")), ("a b".to_owned(), "somebody".to_owned()));
}

/// A file that one unit left lies in the directory of another one, whose list does not have it, and both are in one round. It is
/// there as long as the directory is: it stays where the plug-in leaves that as it is, and goes where that is put back as a whole.
#[test]
fn a_file_in_the_directory_of_another_unit_stays_or_goes_with_that() {
    for (one, two) in [("one", "two"), ("two", "one")] {
        let scratch = Scratch::new();
        let mut says = Says::new(&scratch);
        says.drive(&[(one, "out/d/z"), (two, "far/c")], &[]);
        fs::remove_file(scratch.path("out/d/z")).unwrap();
        let now = [(one, "far/a"), (two, "out/d/: x y")];
        says.drive(&now, &[]);
        scratch.write("out/d/z", "the same");
        let leave = PutAnswer::Leave("it is somebody's".to_owned());
        for (answer, does, files) in [(leave, "kept", "x y z"), (PutAnswer::Put, "restored", "x y")] {
            fs::remove_file(scratch.path("far/a")).unwrap();
            says.says = Some((two, answer));
            let ends = says.drive(&now, &[]);
            assert_eq!(tree(&scratch.path("out/d")).join(" "), files, "{one} left it: {ends:?}");
            assert_eq!([one, two].map(|unit| word(&ends[unit])), ["restored", does], "{one} left it: {ends:?}");
        }
    }
}

/// Where nothing of a unit comes back, a file that nobody can tell the owner of is no reason to run it. Somebody has a text of his at
/// the place of its output, and the plug-in refuses to put anything over it, or leaves it. A run would write over it.
#[test]
fn a_doubt_runs_no_unit_of_which_the_plug_in_lets_nothing_come_back() {
    for left in ["way/b", "out/b"] {
        for (answer, does) in
            [(PutAnswer::Refuse("his".to_owned()), "failed"), (PutAnswer::Leave("his".to_owned()), "kept")]
        {
            let scratch = Scratch::new();
            fs::create_dir_all(scratch.path("out")).unwrap();
            symlink("out", scratch.path("way")).unwrap();
            let mut says = Says::new(&scratch);
            says.drive(&[("one", left)], &[]);
            says.drive(&[("one", "out/a")], &[]);
            scratch.write("out/a", "somebody's");
            says.says = Some(("one", answer));
            let foreseen = says.status(&[("one", "out/a")]);
            let ends = says.drive(&[("one", "out/a")], &[]);
            assert_eq!(
                (there(&scratch).join(" "), scratch.read("out/a")),
                ("a b".to_owned(), "somebody's".to_owned()),
                "{left}: {ends:?}"
            );
            assert_eq!(words(&ends), format!("one {does}"), "{left}");
            assert!(
                matches!((&foreseen["one"], does), (Now::Unplaced(_), "failed") | (Now::Holds(_), "kept")),
                "{left}: {foreseen:?}"
            );
        }
    }
}

/// The same where the system does not let the engine read what is at the place of an output, or put anything there.
#[test]
fn a_doubt_runs_no_unit_whose_outputs_can_not_be_put_back() {
    if unsafe { libc::geteuid() } == 0 {
        return; // root may do all of this
    }
    for left in ["way/b", "out/b"] {
        // Somebody's directory in the one that would come back, which nobody may read, or a directory in which nobody may write.
        for (now, shut, mode, own) in
            [("out/d/: x", "out/d/shut", 0o000, "out/d/x"), ("out/d/sub/x", "out/d/sub", 0o555, "out/d/sub/x/own")]
        {
            let scratch = Scratch::new();
            fs::create_dir_all(scratch.path("out")).unwrap();
            symlink("out", scratch.path("way")).unwrap();
            let says = Says::new(&scratch);
            says.drive(&[("one", left)], &[]);
            says.drive(&[("one", now)], &[]);
            fs::remove_file(scratch.path(if own.ends_with("own") { "out/d/sub/x" } else { own })).unwrap();
            scratch.write(own, "somebody's");
            fs::create_dir_all(scratch.path(shut)).unwrap();
            let set = |mode| fs::set_permissions(scratch.path(shut), fs::Permissions::from_mode(mode)).unwrap();
            set(mode);
            let foreseen = says.status(&[("one", now)]);
            let ends = says.drive(&[("one", now)], &[]);
            set(0o755);
            assert_eq!(
                (scratch.read(own), scratch.read("out/b")),
                ("somebody's".to_owned(), "the same".to_owned()),
                "{left}, {now}: {ends:?}"
            );
            assert_eq!(words(&ends), "one failed", "{left}, {now}");
            assert!(matches!(foreseen["one"], Now::Unplaced(_)), "{left}, {now}: {foreseen:?}");
        }
    }
}

/// A unit has a directory as its output, and in it is a file that its result does not have: another result left it there, of this
/// unit or of another one, or somebody put it there. The directory is as the result has it after the run, also where the unit left a
/// file somewhere of which nobody can tell whose it is, or where it runs, for its input or for a file that the store lost. Else what
/// another unit left would be in its next result.
#[test]
fn nothing_else_is_in_the_directory_that_a_unit_has() {
    let two = "out/d/: x y";
    // What the units make first, and what makes the unit `two` run in the end where it is not the doubt.
    for (case, first, again) in [
        ("another unit left it", [("one", "out/d/z"), ("two", "DOUBT")], two),
        ("another unit left it, and it runs for its own input", [("one", "out/d/z"), ("two", "far/c")], "out/d/: y x"),
        ("another unit left it, and the store lost a file", [("one", "out/d/z"), ("two", "far/c = c")], two),
        ("the unit left it", [("one", "far/1"), ("two", "out/d/z, DOUBT")], two),
        ("the unit left it by another path", [("one", "far/1"), ("two", "way/d/z")], two),
        ("somebody put it there", [("one", "far/1"), ("two", "DOUBT")], two),
    ] {
        for doubt in ["way/c", "out/c"] {
            let scratch = Scratch::new();
            fs::create_dir_all(scratch.path("out")).unwrap();
            symlink("out", scratch.path("way")).unwrap();
            let says = Says::new(&scratch);
            let now = [("one", "far/1 = 1"), ("two", two)];
            says.drive(&now, &[]);
            says.drive(
                &first
                    .map(|(unit, what)| (unit, what.replace("DOUBT", doubt)))
                    .each_ref()
                    .map(|(unit, what)| (*unit, what.as_str())),
                &[],
            );
            scratch.write("out/d/z", "the same");
            let _ = fs::remove_file(scratch.path("far/1"));
            let is_lost = case.ends_with("lost a file");
            if is_lost {
                let objects = scratch.store_dir().join("objects");
                let mut all: Vec<_> = tree(&objects).into_iter().map(|one| objects.join(one)).collect();
                all.retain(|one| fs::read(one).unwrap() == b"the same");
                assert_eq!(all.len(), 1, "UNKNOWN: the store has the text in another way");
                fs::remove_file(&all[0]).unwrap();
                fs::remove_file(scratch.path("out/d/y")).unwrap();
            }
            let now = [("one", "far/1 = 1"), ("two", again)];
            let foreseen = says.status(&now);
            let ends = says.drive(&now, &[]);
            let what = format!("{case}, {doubt}: {ends:?}");
            assert_eq!(tree(&scratch.path("out/d")), ["x", "y"], "{what}");
            let does = if is_lost || again != two { "ran" } else { "restored" };
            assert_eq!(words(&ends), format!("one restored, two {does}"), "{what}");
            assert_eq!(matches!(foreseen["two"], Now::Runs(_)), does == "ran", "{what}, {foreseen:?}");
            assert_eq!(words(&says.drive(&now, &[])), "one kept, two kept", "{what}");
            assert_eq!(tree(&scratch.path("out/d")), ["x", "y"], "{what}");
        }
    }
}

/// A file that one unit left lies in the directory of another one, for which the plug-in refuses that anything is put back: in the same
/// round, or in one before. That directory stays as it is, and so does the file. Without a refusal the file goes.
#[test]
fn a_file_stays_in_a_directory_for_which_the_plug_in_refuses() {
    for needs in [vec![], vec![("late", "two"), ("one", "early")]] {
        for (answer, does, files) in [("his", "failed", "x y z"), ("", "restored", "x y")] {
            let scratch = Scratch::new();
            let mut says = Says { needs: needs.iter().copied().collect(), ..Says::new(&scratch) };
            let of = |one, two| [("early", "far/e"), ("one", one), ("two", two)];
            says.drive(&of("out/d/z", "far/c"), &[]);
            fs::remove_file(scratch.path("out/d/z")).unwrap();
            let now = of("far/a", "out/d/: x y");
            says.drive(&now, &[]);
            scratch.write("out/d/z", "the same");
            // `two` has no older file there. So it is asked first for the file in its directory alone.
            ["far/a", "far/c"].iter().for_each(|path| fs::remove_file(scratch.path(path)).unwrap());
            if !answer.is_empty() {
                says.says = Some(("two", PutAnswer::Refuse(answer.to_owned())));
            }
            let ends = says.drive(&now, &[]);
            assert_eq!(tree(&scratch.path("out/d")).join(" "), files, "{needs:?}: {ends:?}");
            assert_eq!(["one", "two"].map(|unit| word(&ends[unit])), ["restored", does], "{needs:?}: {ends:?}");
        }
    }
}

/// The line names a file that stays, once the outputs are back, and no other one: not one that went with the directory in which it
/// lay, nor one that is an output of the unit now by another path. A status says the same as the run.
#[test]
fn a_line_names_each_file_that_stays_and_no_other_one() {
    for (case, first, now, before, gone, lines) in [
        ("it stays", ["way/b", "far/2"], ["out/a", "far/2"], None, "out/a", &["way/b"][..]),
        ("two stay", ["way/b, way/c", "far/2"], ["out/a", "far/2"], None, "out/a", &["way/b", "way/c"]),
        ("in a directory that comes back", ["way/d/z", "far/2"], ["far/1", "out/d/: x y"], Some("z"), "far/1", &[]),
        ("it was the output of now, with another text", ["way/a = z", "far/2"], ["out/a", "far/2"], Some("a"), "", &[]),
        ("it is the output of now", ["way/a, way/c", "far/2"], ["out/a, out/c", "far/2"], None, "out/c", &[]),
        ("it is in one of now", ["way/d/x, way/c", "far/2"], ["out/d/: x, out/c", "far/2"], None, "out/c", &[]),
        ("it is another file then", ["way/b", "far/2"], ["out/a", "out/b = other"], Some("b"), "out/a", &[]),
        ("somebody has a link there", ["out/b", "far/2"], ["out/a", "far/2"], Some("link"), "out/a", &[]),
    ] {
        let scratch = Scratch::new();
        fs::create_dir_all(scratch.path("out")).unwrap();
        // So that neither directory is empty once a file went.
        ["out/beside", "far/beside"].iter().for_each(|one| scratch.write(one, "somebody's"));
        symlink("out", scratch.path("way")).unwrap();
        let says = Says::new(&scratch);
        let of = |[one, two]: [&'static str; 2]| [("one", one), ("two", two)];
        says.drive(&of(first), &[]);
        if before == Some("z") {
            fs::remove_file(scratch.path("out/d/z")).unwrap();
        }
        says.drive(&of(now), &[]);
        match before {
            Some("z") => scratch.write("out/d/z", "the same"),
            Some("b") => scratch.write("out/b", "the same"),
            Some("link") => {
                scratch.write("far/own", "the same");
                fs::remove_file(scratch.path("out/b")).unwrap();
                symlink("../far/own", scratch.path("out/b")).unwrap();
            }
            Some(_) => scratch.write("out/a", "z"),
            None => {}
        }
        if !gone.is_empty() {
            fs::remove_file(scratch.path(gone)).unwrap();
        }
        told();
        let foreseen = (says.status(&of(now)), told());
        let ends = says.drive(&of(now), &[]);
        let right: Vec<String> = lines
            .iter()
            .map(|one| format!("{one}, which a result of one left, stays: way is a symbolic link"))
            .collect();
        assert_eq!(told(), right, "{case}: {ends:?}");
        assert_eq!(foreseen.1, right, "{case}: {:?}", foreseen.0);
        assert_eq!(word(&ends["one"]), "restored", "{case}: {ends:?}");
    }
}

/// Where the plug-in lets nothing of a unit come back, it says so itself, and no line names an older file of the unit.
#[test]
fn no_line_names_a_file_of_a_unit_of_which_nothing_comes_back() {
    let scratch = Scratch::new();
    fs::create_dir_all(scratch.path("out")).unwrap();
    symlink("out", scratch.path("way")).unwrap();
    let mut says = Says::new(&scratch);
    says.drive(&[("one", "way/b")], &[]);
    says.drive(&[("one", "out/a")], &[]);
    fs::remove_file(scratch.path("out/a")).unwrap();
    says.says = Some(("one", PutAnswer::Refuse("it is somebody's".to_owned())));
    told();
    assert_eq!(words(&says.drive(&[("one", "out/a")], &[])), "one failed");
    assert_eq!((told(), there(&scratch).join(" ")), (Vec::new(), "b".to_owned()));
}

/// The project does not have the unit any more, and nobody can tell whose its file is. It stays, and each run says so, as a tool can
/// find a file there that no unit makes.
#[test]
fn each_run_names_what_a_unit_left_that_is_gone() {
    let scratch = Scratch::new();
    fs::create_dir_all(scratch.path("out")).unwrap();
    symlink("out", scratch.path("way")).unwrap();
    let says = Says::new(&scratch);
    says.drive(&[("old", "way/a, out/b")], &[]);
    for went in [1, 0] {
        told();
        assert_eq!(says.with(&[], |engine| engine.clear_gone(&["old".to_owned()].into()).unwrap()), went);
        assert_eq!(told(), ["way/a, which a result of old left, stays: way is a symbolic link"]);
        assert_eq!(there(&scratch), ["a"]);
    }
}

/// What `one` left stays, as nobody can tell whose it is, and a unit rests on that: it opens the file or looks for it, or lists the
/// directory, by whichever path, or it sees the file in part, or the plug-in lists the directory for it, whether that says that
/// nothing is missing or not. From nothing the file would not be there, so no result of that unit is kept, also not the one from
/// when the file was there rightly, and not in a later run in which nothing is put back. Whoever looks elsewhere is kept. Once
/// somebody takes the file away, it runs once more, and then it is kept.
#[test]
fn nothing_is_kept_that_rests_on_a_file_that_stays() {
    let looks = [
        "reads out/b",
        "reads way/b",
        "reads last/b",
        "lists out",
        "lists way",
        "sees out/b",
        "names out",
        "guesses out",
    ];
    for looks in looks {
        let is_told = looks.starts_with("names") || looks.starts_with("guesses");
        // `read` is decided after `one`, in the same round, or before it.
        for needs in [vec![("read", "one")], vec![], vec![("one", "early")]] {
            let scratch = Scratch::new();
            scratch.write("src/own", "somebody's");
            fs::create_dir_all(scratch.path("out")).unwrap();
            ["way", "last"].iter().for_each(|link| symlink("out", scratch.path(link)).unwrap());
            let says = Says { needs: needs.iter().copied().collect(), ..Says::new(&scratch) };
            let read = format!("read 1 {looks}");
            let of = |one| [("beside", "beside 1 reads src/own"), ("early", "far/e"), ("one", one), ("read", &*read)];
            says.drive(&of("way/b"), &[]);
            says.drive(&of("out/a"), &[]);
            fs::remove_file(scratch.path("out/a")).unwrap();
            let case = format!("{looks}, {needs:?}");
            for (turn, one) in ["restored", "kept", "kept"].into_iter().enumerate() {
                let foreseen = says.status(&of("out/a"));
                let ends = says.drive(&of("out/a"), &[]);
                assert_eq!(words(&ends), format!("beside kept, early kept, one {one}, read ran"), "{case}: {ends:?}");
                let End::Ran(why, _) = &ends["read"] else { panic!("{case}: {ends:?}") };
                let why = format!("{why:?}");
                // For such an answer nobody waits. Without the output of `one` it is another one, and `read` can have run before that
                // was back.
                let is_another = turn < 2 && looks.starts_with("guesses");
                let is_named = why.contains("out/b") && why.contains("a result of one left");
                assert!(is_named || is_another && why.starts_with("Changed"), "{case}: {why}");
                // What the plug-in will say once `one` is put back nobody knows before that.
                let is_so = match &foreseen["read"] {
                    Now::Waits(_) => turn == 0 && is_told,
                    Now::Runs(_) => is_another || turn > 0 || !is_told,
                    _ => false,
                };
                assert!(is_so, "{case}: {foreseen:?}");
                assert!(matches!(foreseen["beside"], Now::Holds(_)), "{case}: {foreseen:?}");
                assert_eq!(there(&scratch), ["a", "b"], "{case}");
            }
            fs::remove_file(scratch.path("out/b")).unwrap();
            // Where `read` ran before `one` in the first run of all, a result of it is from when nothing was there.
            let is_list = looks.starts_with("lists") || is_told;
            let had_nothing = needs.contains(&("one", "early")) && !is_list;
            for read in [if had_nothing { "restored" } else { "ran" }, "kept"] {
                let ends = says.drive(&of("out/a"), &[]);
                assert_eq!(words(&ends), format!("beside kept, early kept, one kept, read {read}"), "{case}: {ends:?}");
            }
            assert_eq!(scratch.read("found"), if is_list { "a" } else { "nothing" }, "{case}");
        }
    }
}

/// The same for a unit that ran in the run that finds the file, before that or after: the run says that the next one starts it, and
/// so that one does.
#[test]
fn what_ran_in_the_run_that_finds_a_file_that_stays_is_started_by_the_next_one() {
    // `one` waits for the first of these, which runs, and `read` for nobody.
    for waits_for in ["early", "then"] {
        let scratch = Scratch::new();
        fs::create_dir_all(scratch.path("out")).unwrap();
        symlink("out", scratch.path("way")).unwrap();
        let says = Says { needs: [("one", waits_for)].into(), ..Says::new(&scratch) };
        let of = |one, other, read| [(waits_for, other), ("one", one), ("read", read)];
        says.drive(&of("way/b", "far/e = 1", "read 1 reads far/e"), &[]);
        says.drive(&of("out/a", "far/e = 1", "read 1 reads far/e"), &[]);
        fs::remove_file(scratch.path("out/a")).unwrap();
        let now = of("out/a", "far/e = 2", "read 2 reads out/b");
        told();
        let ends = says.drive(&now, &[]);
        let lines = told();
        assert_eq!(["one", waits_for, "read"].map(|unit| word(&ends[unit])), ["restored", "ran", "ran"]);
        let is_line = |line: &&String| {
            line.starts_with("read: ") && line.contains("the next run starts it") && line.contains("out/b")
        };
        assert_eq!(lines.iter().filter(is_line).count(), 1, "{waits_for}: {lines:?}");
        for _ in 0..2 {
            let ends = says.drive(&now, &[]);
            assert_eq!(
                ["one", waits_for, "read"].map(|unit| word(&ends[unit])),
                ["kept", "kept", "ran"],
                "{waits_for}"
            );
        }
    }
}

/// The same for a file or a directory of a unit that the project does not have any more.
#[test]
fn nothing_is_kept_that_rests_on_what_a_unit_left_that_is_gone() {
    let link = "out/a, which a result of old left, stays: way is a symbolic link";
    for (old, looks, line) in [
        ("way/a", "reads out/a", link),
        ("way/a/: x", "reads out/a/x", link),
        ("way/a/: x", "lists out", link),
        ("way/a/: x deep/y", "lists out/a", link),
    ] {
        let scratch = Scratch::new();
        scratch.write("out/own", "somebody's");
        symlink("out", scratch.path("way")).unwrap();
        scratch.write("src/own", "somebody's");
        let says = Says { needs: [("read", "old")].into(), ..Says::new(&scratch) };
        let read = format!("read 1 {looks}");
        let now = [("beside", "beside 1 reads src/own"), ("read", &*read)];
        says.drive(&[now[0], now[1], ("old", old)], &[]);
        let says = Says::new(&scratch);
        let run = || {
            says.with(&now, |engine| {
                assert_eq!(engine.clear_gone(&["old".to_owned()].into()).unwrap(), 0, "{old}");
                words(&drive::drive(engine, &[], 1).unwrap())
            })
        };
        told();
        assert_eq!([run(), run()], ["beside kept, read ran"; 2], "{old}, {looks}");
        let is_line = |told: &&String| told.replace("way/a, which", "out/a, which") == line;
        assert_eq!(told().iter().filter(is_line).count(), 2, "{old}, {looks}: each run says it");
        fs::remove_file(scratch.path("out/a")).or_else(|_| fs::remove_dir_all(scratch.path("out/a"))).unwrap();
        assert_eq!([run(), run()], ["beside kept, read ran", "beside kept, read kept"], "{old}, {looks}");
    }
}

/// The directory of a unit that the project does not have any more goes where a file of one would, and nothing else does.
#[test]
fn a_directory_that_a_unit_left_that_is_gone_goes() {
    for somebodys in [None, Some("out/a/mine"), Some("out/a/x")] {
        let scratch = Scratch::new();
        scratch.write("out/own", "somebody's");
        let says = Says::new(&scratch);
        says.drive(&[("old", "out/a/: x deep/y, out/b")], &[]);
        somebodys.iter().for_each(|at| scratch.write(at, "mine"));
        told();
        let went = says.with(&[], |engine| engine.clear_gone(&["old".to_owned()].into()).unwrap());
        let Some(at) = somebodys else {
            assert_eq!((went, there(&scratch).join(" "), told()), (2, "own".to_owned(), vec![]));
            continue;
        };
        assert_eq!((went, there(&scratch).join(" "), scratch.read(at)), (1, "a own".to_owned(), "mine".to_owned()));
        let line = "out/a, which a result of old left, stays: not all that is in it is as it was then";
        assert_eq!((told(), scratch.read("out/a/deep/y")), (vec![line.to_owned()], "the same".to_owned()), "{at}");
    }
}

/// `make` had `out/b` once and has `out/a` now. It ran for that, or was kept since an older result of it was whole again, or it
/// fails, or the run is not asked for it. None of these takes `out/b` away. From nothing it would not be there, so whoever opens it,
/// looks for it or lists its directory runs each time, and says which file it is, who left it and what ends that.
#[test]
fn nothing_is_kept_that_rests_on_what_a_unit_left_that_was_not_put_back() {
    // What `make` made before, what it says now and how it ends, and what is asked for.
    let cases = [
        ("it ran", &["out/b"][..], "out/a", "make ran, ", &[][..]),
        ("it ran, and has one output less", &["out/a, out/b"], "out/a", "make ran, ", &[]),
        ("it ran, and has a directory now", &["out/b"], "out/a/: x", "make ran, ", &[]),
        ("an older result is whole", &["out/a", "out/b"], "out/a", "make kept, ", &[]),
        ("it fails", &["out/b", "out/a"], "fails", "make failed, ", &[]),
        ("the run is not asked for it", &["out/b", "out/a"], "out/a", "", &["read"]),
        ("the run is not asked for it, and two results are whole", &["out/a", "out/b"], "out/a", "", &["read"]),
    ];
    for (case, before, now, end, wanted) in cases {
        for (read, needed) in
            [("reads out/b", false), ("reads way/b", false), ("lists out", false), ("reads out/b", true)]
        {
            // One that needs it waits for one that fails, and has the run ask for it.
            if needed && (now == "fails" || !wanted.is_empty()) {
                continue;
            }
            let case = format!("{case}, read {read}, needs it: {needed}");
            let scratch = Scratch::new();
            fs::create_dir_all(scratch.path("out")).unwrap();
            symlink("out", scratch.path("way")).unwrap();
            scratch.write("far/x", "somebody's");
            let needs = needed.then_some(("read", "make")).into_iter().collect();
            let says = Says { needs, ..Says::new(&scratch) };
            let drive = |make: &str, turn: u32, wanted: &[&str]| {
                says.drive(
                    &[("make", make), ("read", &format!("read {turn} {read}")), ("same", "reads 1 reads far/x")],
                    wanted,
                )
            };
            before.iter().for_each(|make| drop(drive(make, 1, &[])));
            let of_all = |end: &str, read: &str| {
                format!("{end}read {read}{}", if wanted.is_empty() { ", same kept" } else { "" })
            };
            // It has seen both files, so nothing that it asks is another one.
            assert_eq!(
                words(&drive(before[before.len() - 1], 2, &["read"])).split("read ").last(),
                Some("ran"),
                "{case}"
            );

            let ends = drive(now, 2, wanted);
            assert_eq!(words(&ends), of_all(end, "ran"), "{case}: {ends:?}");
            let again = drive(now, 2, wanted);
            let is_same = if end == "make ran, " { "make kept, " } else { end };
            assert_eq!(words(&again), of_all(is_same, "ran"), "{case}, once more");
            let why = format!("{:?}", again["read"]);
            // Where two results are whole and nobody can tell which one is wanted, nothing in the directory is certain.
            let is_settled = end.starts_with("make ran") || end.starts_with("make kept");
            let (path, what) = if is_settled || read != "lists out" { ("out/b", "file") } else { ("out", "directory") };
            let line = format!(
                "it looked where {path} is, which a result of make left and which may not be there from nothing; it runs each \
                 time until somebody deletes that {what}"
            );
            assert!(why.contains(&line), "{case}: {why}");

            fs::remove_file(scratch.path("out/b")).unwrap();
            assert_eq!(words(&drive(now, 2, wanted)), of_all(is_same, "ran"), "{case}, deleted");
            assert_eq!(words(&drive(now, 2, wanted)), of_all(is_same, "kept"), "{case}, deleted, once more");
            // What is not as `make` had it is somebody's own. A list of the directory has the same names as when `read` ran last.
            scratch.write("out/b", "by hand");
            let does = if read == "lists out" { "restored" } else { "ran" };
            assert_eq!(words(&drive(now, 2, wanted)), of_all(is_same, does), "{case}, by hand");
            assert_eq!(words(&drive(now, 2, wanted)), of_all(is_same, "kept"), "{case}, by hand, once more");
        }
    }
}

/// `two` gives a whole directory in which a file lies that `one` left, and does not empty it. So the file is in the result of `two`,
/// which is never kept with it, and it is no more an output of now for that: whoever opens it is not kept either, until it goes.
#[test]
fn nothing_is_kept_that_rests_on_what_was_left_in_the_directory_of_another_unit() {
    for read in ["read 1 reads out/d/z", "read 1 lists out/d", "read 1 reads out/d/x"] {
        let scratch = Scratch::new();
        let says = Says { needs: [("two", "one"), ("read", "two")].into(), ..Says::new(&scratch) };
        let drive = |one: &str, two: &str| words(&says.drive(&[("one", one), ("two", two), ("read", read)], &[]));
        drive("out/d/z", "far/2");
        assert_eq!(drive("far/1", "out/d/: x y"), "one ran, read ran, two ran", "{read}");
        // What `two` wrote itself is its own.
        let does = if read.ends_with("/x") { "kept" } else { "ran" };
        for _ in 0..2 {
            assert_eq!(drive("far/1", "out/d/: x y"), format!("one kept, read {does}, two ran"), "{read}");
        }
        fs::remove_file(scratch.path("out/d/z")).unwrap();
        drive("far/1", "out/d/: x y");
        assert_eq!(drive("far/1", "out/d/: x y"), "one kept, read kept, two kept", "{read}, deleted");
    }
}

/// `one` left a link, and `two` writes through it, as most tools do. So a link is in the result of `two`, where a run from nothing
/// makes a file: that result is never kept, nor is one of who looks at it, until the link goes. Where `two` makes the link itself,
/// it is its own. `two` waits, so that the time of what it writes says that it did.
#[test]
fn nothing_is_kept_that_rests_on_a_link_of_another_unit_through_which_a_unit_wrote() {
    for (two, read, is_made_anew, to) in [
        ("waits, out/d/: k l", "read 1 lists out/d", false, "k"),
        ("waits, out/d/: k l", "read 1 reads out/d/l", false, "k"),
        ("waits, out/d/l", "read 1 reads out/d/l", false, "k"),
        ("waits, out/d/: k l>k", "read 1 reads out/d/l", true, "k"),
        ("waits, out/d/k, out/d/l -> k", "read 1 reads out/d/l", true, "k"),
        // Here nothing is in doubt but the link.
        ("waits, out/d/l", "read 1 reads out/d/l", false, "../../far/own"),
        ("waits, out/d/: l", "read 1 reads out/d/l", false, "../../far/own"),
    ] {
        let scratch = Scratch::new();
        let says = Says { needs: [("two", "one"), ("read", "two")].into(), ..Says::new(&scratch) };
        let drive = |one: &str, two: &str| words(&says.drive(&[("one", one), ("two", two), ("read", read)], &[]));
        scratch.write("far/own", "somebody's");
        drive(&format!("out/d/k, out/d/l -> {to}"), "far/2");
        let does = if is_made_anew { "kept" } else { "ran" };
        assert_eq!(drive("far/1", two), format!("one ran, read {does}, two ran"), "{two}, {read}");
        assert_eq!(scratch.read("out/d/l"), "the same");
        for _ in 0..2 {
            assert_eq!(drive("far/1", two), format!("one kept, read {does}, two {does}"), "{two}, {read}");
        }
        for path in ["out/d/l", "out/d/k"] {
            fs::remove_file(scratch.path(path)).unwrap();
        }
        drive("far/1", two);
        assert_eq!(drive("far/1", two), "one kept, read kept, two kept", "{two}, {read}, deleted");
    }
}

/// A file that moved from one unit to another is what that one has now, also in a run that is asked for neither. Where that one has
/// another result that is whole too, nobody can tell there which of the two is wanted, and the file is in doubt.
#[test]
fn what_another_unit_has_now_is_not_left_though_the_run_is_asked_for_neither() {
    for (wanted, are_both_whole, ends) in [
        (&[][..], false, "one kept, read kept, two kept"),
        (&[], true, "one kept, read kept, two kept"),
        (&["read"], false, "read kept"),
        (&["read"], true, "read ran"),
        // Here `one` left the file, and `two`, which can still want it, has no say.
        (&["one", "read"], false, "one kept, read ran"),
    ] {
        let scratch = Scratch::new();
        let says = Says::new(&scratch);
        let drive = |one: &str, two: &str, wanted: &[&str]| {
            words(&says.drive(&[("one", one), ("two", two), ("read", "read 1 reads out/b")], wanted))
        };
        drive("out/b", "far/2", &[]);
        drive("far/1", "out/b", &[]);
        if !are_both_whole {
            fs::remove_file(scratch.path("far/2")).unwrap();
        }
        for _ in 0..2 {
            assert_eq!(drive("far/1", "out/b", wanted), ends, "{wanted:?}, both: {are_both_whole}");
        }
    }
}

/// The project had the unit `p/bbb` once and has `p/aaa` now, and the plug-in says so. What the first one left stays, each run names it,
/// and nobody is kept who looks there, until somebody deletes it. Where the plug-in gives no list, all is as if nobody knew.
#[test]
fn what_a_unit_left_that_no_list_names_stays_and_counts_as_left() {
    for (left, at, looks) in [
        ("p/bbb/f", "p/bbb/f", "reads p/bbb/f"),
        ("p/bbb/f", "p/bbb/f", "lists p/bbb"),
        ("p/bbb", "p/bbb", "lists p"),
        ("p/bbb/: x deep/y", "p/bbb", "reads p/bbb/deep/y"),
        ("p/bbb/: x deep/y", "p/bbb", "lists p"),
        ("way/bbb", "way/bbb", "reads p/bbb"),
    ] {
        let scratch = Scratch::new();
        scratch.write("p/own", "somebody's");
        scratch.write("p/bbb.own/own", "somebody's");
        symlink("p", scratch.path("way")).unwrap();
        let before = Says { project: Some("here"), needs: [("read", "p.bbb")].into(), ..Says::new(&scratch) };
        let says = Says { project: Some("here"), needs: [("read", "p.aaa")].into(), ..Says::new(&scratch) };
        let read = format!("read 1 {looks}");
        before.drive(&[("p.bbb", left), ("read", &read)], &[]);
        let now = [("p.aaa", "p/aaa/f"), ("read", &*read)];
        // It lists `p` once more, where `p/aaa` is new.
        says.drive(&now, &[]);
        assert_eq!(words(&says.drive(&now, &[])), "p.aaa kept, read kept", "{left}, {looks}: nobody gives a list");
        let line = format!(
            "{at}, which a result of p.bbb left, stays: the project does not have that unit any more; delete it, or declare it \
             as an input"
        );
        let was = tree(&scratch.path("p"));
        for _ in 0..2 {
            let (ends, told) = says.all(&now, &["p.aaa", "read"], &[]);
            assert_eq!(ends, "p.aaa kept, read ran", "{left}, {looks}");
            assert_eq!(told.iter().filter(|told| **told == line).count(), 1, "{left}, {looks}: {told:?}");
            assert_eq!(
                told.iter().filter(|told| told.contains(" left, stays")).count(),
                1,
                "{left}, {looks}: {told:?}"
            );
        }
        assert_eq!(tree(&scratch.path("p")), was, "{left}: nothing goes");
        let gone = scratch.path(if left.contains("/f") { "p/bbb" } else { at });
        fs::remove_file(&gone).or_else(|_| fs::remove_dir_all(&gone)).unwrap();
        says.all(&now, &["p.aaa", "read"], &[]);
        let after = says.all(&now, &["p.aaa", "read"], &[]);
        assert_eq!(after, ("p.aaa kept, read kept".to_owned(), vec![]), "{left}, {looks}");
    }
}

/// A file moved from `one` to `two`, and `two` is gone, as the plug-in says. The run asks for `read` alone, so it does not come to `one`,
/// which made the file once. What `two` had last is not what somebody has now: the file counts as left. Without the list `two` can still
/// be there, and the file is its own.
#[test]
fn what_a_gone_unit_had_last_is_not_what_somebody_has_now() {
    let scratch = Scratch::new();
    let says = Says { project: Some("here"), ..Says::new(&scratch) };
    let read = ("read", "read 1 reads out/b");
    for (one, two) in [("out/b", "far/2"), ("far/1", "out/b")] {
        says.drive(&[("one", one), ("two", two), read], &[]);
    }
    fs::remove_file(scratch.path("far/2")).unwrap();
    let now = [("one", "far/1"), read];
    for _ in 0..2 {
        assert_eq!(words(&says.drive(&now, &["read"])), "read kept", "nobody gives a list");
    }
    for _ in 0..2 {
        let ends = says.with(&now, |engine| {
            engine.own_first(ours());
            engine.has_only(AllUnits { units: ["one", "read"].map(String::from).into(), inputs: Vec::new() });
            words(&drive::drive(engine, &["read".to_owned()], 1).unwrap())
        });
        assert_eq!(ends, "read ran");
    }
}

/// Somebody deletes the file and not its directory, or puts something into the directory. It stays, whoever lists the one above it runs each
/// time, and each run says why, until the directory goes too or is declared.
#[test]
fn a_directory_that_a_gone_unit_left_is_named_in_each_run() {
    let end = "the project does not have that unit any more; delete it, or declare it as an input";
    let empty = format!("p/bbb, which a result of old left, stays: it is empty, and {end}");
    let part = format!("p/bbb, which a result of old left, stays: not all that is in it is as it was then, and {end}");
    for (left, does, line) in [
        ("p/bbb/f", "deletes p/bbb/f", &empty),
        ("p/bbb/deep/f", "deletes p/bbb/deep/f", &empty),
        ("p/bbb/: x y", "deletes p/bbb/x p/bbb/y", &empty),
        ("p/bbb/: x deep/y", "deletes p/bbb/x p/bbb/deep/y", &empty),
        ("p/bbb/: x y", "deletes p/bbb/x", &part),
        ("p/bbb/: x y", "writes p/bbb/z", &part),
    ] {
        let scratch = Scratch::new();
        scratch.write("p/own", "somebody's");
        let says = Says { project: Some("here"), ..Says::new(&scratch) };
        let now = [("read", "read 1 lists p")];
        says.drive(&[("old", left)], &[]);
        says.drive(&now, &[]);
        for path in does.split(' ').skip(1) {
            if does.starts_with("deletes") {
                fs::remove_file(scratch.path(path)).unwrap();
            } else {
                scratch.write(path, "somebody's");
            }
        }
        for _ in 0..2 {
            assert_eq!(says.all(&now, &["read"], &[]), ("read ran".to_owned(), vec![line.clone()]), "{left}, {does}");
        }
        assert_eq!(says.all(&now, &["read"], &["p/bbb"]).1, Vec::<String>::new(), "{left}, {does}: it is declared");
        fs::remove_dir_all(scratch.path("p/bbb")).unwrap();
        says.all(&now, &["read"], &[]);
        assert_eq!(says.all(&now, &["read"], &[]), ("read kept".to_owned(), vec![]), "{left}, {does}");
    }
}

/// A plug-in that read a part of the project gets the names of the units that this run did not settle, and says which of them are
/// gone. Of the others nobody says so, and whoever looks at their files is kept. What another project had here is not asked about.
#[test]
fn a_plugin_says_itself_which_units_are_gone() {
    let line = "made/old, which a result of p/old left, stays: the project does not have that unit any more; delete it, or declare it as an input";
    for (gone, declared, end, lines) in [
        (vec![], vec![], "read kept", vec![]),
        (vec!["p/old"], vec![], "read ran", vec![line]),
        (vec!["p/old"], vec!["made/old"], "read kept", vec![]),
        // Nobody asked about these two: one was settled, and nothing is known of the other.
        (vec!["read", "nobody"], vec![], "read kept", vec![]),
    ] {
        let scratch = Scratch::new();
        scratch.write("made/own", "somebody's");
        let mut says = Says { project: Some("there"), ..Says::new(&scratch) };
        says.drive(&[("other", "made/other")], &[]);
        says.project = Some("here");
        let now = [("read", "read 1 lists made")];
        says.drive(&[("p/old", "made/old"), ("p/q/one", "made/one"), now[0]], &[]);
        says.drive(&now, &[]);
        told();
        says.gone = Some(gone.clone());
        let declared: Vec<Below> = declared.into_iter().map(Below::from).collect();
        let run = |engine: &mut Engine| {
            engine.own_first(ours());
            engine.has_inputs(&declared);
        };
        for _ in 0..2 {
            let ends = says.with(&now, |engine| {
                run(engine);
                words(&drive::drive(engine, &[], 1).unwrap())
            });
            assert_eq!(
                (ends.as_str(), told()),
                (end, lines.iter().map(|line| (*line).to_owned()).collect()),
                "{gone:?}"
            );
        }
        let status = says.with(&now, |engine| {
            run(engine);
            drive::status(engine, &[]).unwrap()
        });
        assert_eq!(matches!(status["read"], Now::Runs(_)), end == "read ran", "{gone:?}: {status:?}");
        let asked = says.asked_gone.borrow();
        // A status settles nobody who would run.
        let [runs @ .., last] = &asked[..] else { panic!("nobody was asked") };
        assert!(runs.len() >= 2 && runs.iter().all(|units| units == &["p/old", "p/q/one"]), "{asked:?}");
        assert!(last.starts_with(&["p/old".to_owned(), "p/q/one".to_owned()]), "{asked:?}");
        assert!(last[2..].iter().all(|unit| unit == "read"), "{asked:?}");
    }
}

/// The unit is dropped, and another one reads its file or its directory and declares that, or a directory above it: it is somebody's
/// now. That holds for what an older result of a unit left too that the project has.
#[test]
fn what_a_unit_declares_that_none_makes_is_left_by_nobody() {
    for (left, looks, input) in [
        ("p/bbb/f", "reads p/bbb/f", "p/bbb/f"),
        ("p/bbb/f", "lists p/bbb", "p/bbb"),
        ("p/bbb/f", "reads p/bbb/f", "way/bbb"),
        ("p/bbb/: x deep/y", "reads p/bbb/deep/y", "p/bbb"),
    ] {
        let scratch = Scratch::new();
        scratch.write("p/own", "somebody's");
        symlink("p", scratch.path("way")).unwrap();
        let says = Says { project: Some("here"), ..Says::new(&scratch) };
        let read = format!("read 1 {looks}");
        says.drive(&[("old", left)], &[]);
        says.drive(&[("read", &read)], &[]);
        let all = |inputs: &[&str]| says.all(&[("read", &read)], &["read"], inputs);
        assert_eq!(all(&[input]), ("read kept".to_owned(), vec![]), "{left}, {input}");
        assert_eq!(all(&["p/other"]).0, "read ran", "{left}: another one is declared");

        // `two` is put back, and had the same once.
        let scratch = Scratch::new();
        scratch.write("p/own", "somebody's");
        symlink("p", scratch.path("way")).unwrap();
        let says = Says { project: Some("here"), needs: [("read", "two")].into(), ..Says::new(&scratch) };
        for (inputs, stays) in [(&[input][..], true), (&[], false)] {
            for two in ["far/2", left] {
                says.drive(&[("two", two), ("read", &read)], &[]);
            }
            fs::remove_file(scratch.path("far/2")).unwrap();
            let (ends, _) = says.all(&[("two", "far/2"), ("read", &read)], &["two", "read"], inputs);
            assert!(ends.ends_with("two restored"), "{left}, {inputs:?}: {ends}");
            let file = if left.contains("/f") { "p/bbb/f" } else { "p/bbb/deep/y" };
            assert_eq!(scratch.path(file).exists(), stays, "{left}, {inputs:?}");
        }
    }
}

/// Somebody changed the file that a unit left which is gone. It is his, so whoever reads it is kept, and a line says all the same that it
/// is there: a tool can find it. No line comes where it is as one of the results of the unit had it, or where another unit can have it.
#[test]
fn a_line_names_what_somebody_changed_where_a_gone_unit_had_it() {
    let line = |at: &str| format!("{at}, which a result of old left, stays: somebody changed it");
    for (left, writes, at) in [("p/f", "p/f", "p/f"), ("p/d/: x", "p/d/x", "p/d"), ("p/f", "p/f/g", "p/f")] {
        for way in ["the list", "the names of those that are gone"] {
            let scratch = Scratch::new();
            scratch.write("p/own", "somebody's");
            let says = Says { project: Some("here"), ..Says::new(&scratch) };
            says.drive(&[("old", left)], &[]);
            let _ = fs::remove_file(scratch.path(at));
            scratch.write(writes, "changed");
            let read = format!("read 1 reads {writes}");
            let now = [("read", &*read)];
            says.drive(&now, &[]);
            for _ in 0..2 {
                let (ends, told) = if way == "the list" {
                    says.all(&now, &["read"], &[])
                } else {
                    told();
                    let ends = says.with(&now, |engine| {
                        engine.own_first(ours());
                        assert_eq!(engine.clear_gone(&["old".to_owned()].into()).unwrap(), 0, "{left}");
                        words(&drive::drive(engine, &[], 1).unwrap())
                    });
                    (ends, told())
                };
                assert_eq!((ends, told), ("read kept".to_owned(), vec![line(at)]), "{left}, {way}");
                assert_eq!(scratch.read(writes), "changed");
            }
            if way == "the list" {
                assert_eq!(
                    says.all(&now, &["read"], &[at]),
                    ("read kept".to_owned(), vec![]),
                    "{left}: it is declared"
                );
                let other = [("two", "p/two"), ("read", &*read)];
                says.drive(&other, &[]);
                assert_eq!(
                    says.all(&other, &["two", "read"], &[]).1,
                    [line(at)],
                    "{left}: another unit has another file"
                );
            }
        }
    }
    // Two results of the unit had two texts there, and it is as the older one had it.
    let scratch = Scratch::new();
    let says = Says { project: Some("here"), ..Says::new(&scratch) };
    for text in ["a", "b"] {
        says.drive(&[("old", &format!("p/f = {text}"))], &[]);
    }
    scratch.write("p/f", "a");
    let (_, told) = says.all(&[("beside", "far/1")], &["beside"], &[]);
    assert_eq!(told.len(), 1, "{told:?}");
    assert!(told[0].contains("the project does not have that unit any more"), "{told:?}");
    // It is another unit's now, by a result of now or by one to which this run does not come.
    says.drive(&[("two", "p/f = c")], &[]);
    assert_eq!(says.all(&[("two", "p/f = c")], &["beside", "two"], &[]), ("two kept".to_owned(), vec![]));
    assert_eq!(says.all(&[("beside", "far/1")], &["beside", "two"], &[]), ("beside kept".to_owned(), vec![]));
}

/// Another project has the same store, or the result does not say which project made it: then it says nothing of what is here.
#[test]
fn a_result_of_another_project_left_nothing_here() {
    for project in [Some("there"), None] {
        let scratch = Scratch::new();
        scratch.write("p/own", "somebody's");
        let before = Says { project, ..Says::new(&scratch) };
        before.drive(&[("old", "p/bbb")], &[]);
        let says = Says { project: Some("here"), ..Says::new(&scratch) };
        let now = [("read", "read 1 lists p")];
        says.drive(&now, &[]);
        assert_eq!(says.all(&now, &["read"], &[]), ("read kept".to_owned(), vec![]), "{project:?}");
        assert_eq!(scratch.read("p/bbb"), "the same");
        // What is there is another one than that result had: nobody knows here that a unit of that name ever had something there.
        scratch.write("p/bbb", "somebody's");
        says.drive(&now, &[]);
        assert_eq!(says.all(&now, &["read"], &[]), ("read kept".to_owned(), vec![]), "{project:?}");
        told();
        says.with(&now, |engine| {
            engine.own_first(ours());
            assert_eq!(engine.clear_gone(&["old".to_owned()].into()).unwrap(), 0);
            assert_eq!(words(&drive::drive(engine, &[], 1).unwrap()), "read kept", "{project:?}");
        });
        assert_eq!((told(), scratch.read("p/bbb")), (vec![], "somebody's".to_owned()), "{project:?}");
    }
}

/// Who made a result says whose a left file can be, and nothing else: one of another checkout is kept and put back as one of this.
#[test]
fn a_result_of_another_project_holds_here_as_ever() {
    let scratch = Scratch::new();
    let there = Says { project: Some("there"), ..Says::new(&scratch) };
    let here = Says { project: Some("here"), ..Says::new(&scratch) };
    let now = [("one", "p/one"), ("read", "read 1 reads p/one")];
    assert_eq!(words(&there.drive(&now, &[])), "one ran, read ran");
    assert_eq!(here.all(&now, &["one", "read"], &[]), ("one kept, read kept".to_owned(), vec![]));
    fs::remove_file(scratch.path("p/one")).unwrap();
    assert_eq!(here.all(&now, &["one", "read"], &[]), ("one restored, read kept".to_owned(), vec![]));
    assert_eq!(words(&there.drive(&now, &[])), "one kept, read kept");
}

/// The project was deleted and is made anew at the same place, and names itself as before. So a file of a person's counts as what a unit
/// left that only the old one had, where it is at the same path: with another text a line names it, and with the same text it stays too, and
/// whoever reads it runs each time until it is declared. What the caller has taken away goes only with the same text.
#[test]
fn a_new_checkout_at_the_same_place_is_taken_for_the_old_one() {
    for (text, line, ends) in [
        ("a person's", "somebody changed it", "read kept"),
        ("the same", "the project does not have that unit any more; delete it, or declare it as an input", "read ran"),
    ] {
        let scratch = Scratch::new();
        let says = Says { project: Some("here"), ..Says::new(&scratch) };
        says.drive(&[("old", "p/f")], &[]);
        fs::remove_dir_all(scratch.path("p")).unwrap();
        scratch.write("p/f", text);
        let now = [("read", "read 1 reads p/f")];
        says.drive(&now, &[]);
        let line = format!("p/f, which a result of old left, stays: {line}");
        for _ in 0..2 {
            assert_eq!(says.all(&now, &["read"], &[]), (ends.to_owned(), vec![line.clone()]), "{text}");
        }
        assert_eq!(says.all(&now, &["read"], &["p/f"]).1, Vec::<String>::new(), "{text}: it is declared");
        assert_eq!(scratch.read("p/f"), text);
        let went = says.with(&now, |engine| {
            engine.own_first(ours());
            engine.clear_gone(&["old".to_owned()].into()).unwrap()
        });
        assert_eq!(
            (went, scratch.path("p/f").exists()),
            if text == "the same" { (1, false) } else { (0, true) },
            "{text}"
        );
    }
}

/// `new` has the file now that `old` left. That is so also where the run does not come to `new`, but the plug-in names it: then nobody can
/// tell from the results alone, and nothing is said.
#[test]
fn a_file_that_moved_to_another_unit_is_not_what_a_gone_one_left() {
    let scratch = Scratch::new();
    let says = Says { project: Some("here"), ..Says::new(&scratch) };
    says.drive(&[("old", "p/f")], &[]);
    let now = [("new", "p/f"), ("read", "read 1 reads p/f")];
    says.drive(&now, &[]);
    assert_eq!(says.all(&now, &["new", "read"], &[]), ("new kept, read kept".to_owned(), vec![]));
    assert_eq!(says.all(&now[1..], &["new", "read"], &[]), ("read kept".to_owned(), vec![]));
    // The other way round it is one that is gone.
    assert_eq!(says.all(&now[1..], &["read"], &[]).0, "read ran");
}

/// By another path the file that `one` left is an output that `two` has now. Whoever reads that rests on `two`, and is kept.
#[test]
fn what_rests_on_an_output_is_kept_though_another_result_left_it_by_another_path() {
    for (left, two) in [("out/b", "way/b"), ("out/d/b", "waits, way/d/: b"), ("out/b", "way/b, two 1 lists out")] {
        let scratch = Scratch::new();
        fs::create_dir_all(scratch.path("out")).unwrap();
        symlink("out", scratch.path("way")).unwrap();
        let says = Says { needs: [("read", "two"), ("one", "two")].into(), ..Says::new(&scratch) };
        let read = format!("read 1 reads {left}");
        let read = ("read", &*read);
        says.drive(&[("one", left), ("two", "far/2"), read], &[]);
        let now = [("one", "far/1"), ("two", two), read];
        says.drive(&now, &[]);
        fs::remove_file(scratch.path("far/1")).unwrap();
        let ends = says.drive(&now, &[]);
        assert_eq!(words(&ends), "one restored, read kept, two kept", "{two}: {ends:?}");
        assert_eq!(words(&says.drive(&now, &[])), "one kept, read kept, two kept", "{two}");
    }
}

/// The directory that a result left stays, whole or with nothing in it. Whoever opens a file above it by a path that goes into the
/// directory and up again finds nothing without it, so he is not kept, also where a link is on the way or the path goes up twice.
#[test]
fn nothing_is_kept_that_went_up_out_of_a_directory_that_was_left() {
    for (left, up) in [
        ("way/l/: x", "out/l/../own"),
        ("out/l/x", "out/l/../own"),
        ("way/l/: x", "way/l/../own"),
        ("out/l/x", "way/l/../own"),
        ("way/l/: deep/x", "out/l/deep/../../own"),
        ("out/l/deep/x", "out/l/deep/../../own"),
        ("out/l/deep/x", "way/l/deep/../../own"),
        ("out/l/x", "far/k/../own"),
    ] {
        let scratch = Scratch::new();
        scratch.write("out/own", "somebody's");
        symlink("out", scratch.path("way")).unwrap();
        fs::create_dir_all(scratch.path("far")).unwrap();
        symlink("../out/l", scratch.path("far/k")).unwrap();
        let says = Says { needs: [("read", "two")].into(), ..Says::new(&scratch) };
        let read = [1, 2].map(|turn| format!("read {turn} reads {up}"));
        let beside = ("beside", "beside 1 reads out/l/none");
        says.drive(&[("two", "far/2"), ("read", &read[0]), beside], &[]);
        says.drive(&[("two", left), ("read", &read[0]), beside], &[]);
        fs::remove_file(scratch.path("far/2")).unwrap();
        let now = [("two", "far/2"), ("read", &*read[1]), beside];
        let case = format!("{left}, {up}");
        for two in ["restored", "kept", "kept"] {
            let ends = says.drive(&now, &[]);
            assert_eq!(words(&ends), format!("beside kept, read ran, two {two}"), "{case}: {ends:?}");
            assert_eq!(scratch.read("found"), "there", "{case}");
        }
        fs::remove_dir_all(scratch.path("out/l")).unwrap();
        for read in ["ran", "kept"] {
            assert_eq!(words(&says.drive(&now, &[])), format!("beside kept, read {read}, two kept"), "{case}");
            assert_eq!(scratch.read("found"), "nothing", "{case}");
        }
    }
}

/// `one` had `a` once and has `b` later. As that is put back, `a` stays: a link is on the way to it, or the run does not come to
/// `two`, which had it too. So the first result is whole again: once that is wanted, `one` is kept, and nothing takes `b` away,
/// though it is nobody's. From nothing it would not be there, so whoever looks for it is not kept with what he found.
#[test]
fn nothing_is_kept_that_rests_on_an_older_file_of_a_unit_that_is_kept_since_another_one_stayed() {
    for (first, of_two) in [("way/a", "far/3"), ("out/a", "out/a")] {
        let scratch = Scratch::new();
        fs::create_dir_all(scratch.path("out")).unwrap();
        symlink("out", scratch.path("way")).unwrap();
        let says = Says { needs: [("read", "one")].into(), ..Says::new(&scratch) };
        let run = |one: &str, two: &str, turn, asked: &[&str]| {
            words(&says.drive(&[("one", one), ("two", two), ("read", &format!("read {turn} reads out/b"))], asked))
        };
        run("far/0", of_two, 1, &[]);
        run(first, "far/2", 1, &[]);
        run("out/b, far/1", "far/2", 1, &[]);
        fs::remove_file(scratch.path("far/1")).unwrap();
        assert_eq!(run("out/b, far/1", "far/2", 1, &["one", "read"]), "one restored, read kept", "{first}");
        assert_eq!(there(&scratch), ["a", "b"], "{first}");
        let again = || [run(first, "far/2", 2, &[]), run(first, "far/2", 2, &[])];
        assert_eq!(again(), ["one kept, read ran, two kept"; 2], "{first}");
        fs::remove_file(scratch.path("out/b")).unwrap();
        assert_eq!(again(), ["one kept, read ran, two kept", "one kept, read kept, two kept"], "{first}");
    }
}

/// What `two` had is put back from the store, and what it had since then is a whole directory of which nobody can tell whose it is, or
/// a file or a directory alone in another one: that directory stays, and it would not be there from nothing. So whoever looks at it, for it or in it is
/// not kept, with a reason that names it and who left it, and not in a later run either. Once somebody deletes it, `read` runs once
/// more by itself, and then it is kept with what it finds from nothing.
#[test]
fn nothing_is_kept_that_rests_on_a_directory_that_a_result_left() {
    let up = ["reads out/l/../own", "reads way/l/../own"];
    let whole = ["reads out/l/x", "reads way/l/x", "reads out/l", "lists out", "lists way", "lists out/l", "names out"];
    let around = ["reads out/l", "reads way/l", "lists out", "lists out/l", "names out", "sees out/l"];
    let above = ["reads out/m", "lists out", "lists out/m", "reads out/m/../own"];
    let (whole, around) = ([&whole[..], &up].concat(), [&around[..], &up].concat());
    for (left, top, looks) in [
        ("way/l/: x", "out/l", &whole[..]),
        ("way/l/: x deep/y", "out/l", &whole),
        ("way/l/: x deep/y", "out/l", &["reads out/l/deep/../../own"]),
        // The file goes, and its directory is empty then.
        ("out/l/x", "out/l", &around),
        ("out/m/l/x", "out/m", &above),
        // The directory goes that was the output, and not the one in which it was.
        ("out/m/l/: x", "out/m", &above),
    ] {
        for looks in looks {
            for needs in [vec![("read", "two")], vec![]] {
                let (scratch, nothing) = (Scratch::new(), Scratch::new());
                for scratch in [&scratch, &nothing] {
                    scratch.write("out/own", "somebody's");
                    scratch.write("src/own", "somebody's");
                    symlink("out", scratch.path("way")).unwrap();
                }
                // It is another one on the way back, so no older result of it holds.
                let read = [1, 2].map(|turn| format!("read {turn} {looks}"));
                let of =
                    |two, turn: usize| [("beside", "beside 1 reads src/own"), ("read", &*read[turn]), ("two", two)];
                let (says, new) = [&scratch, &nothing]
                    .map(|scratch| Says { needs: needs.iter().copied().collect(), ..Says::new(scratch) })
                    .into();
                says.drive(&of("far/2", 0), &[]);
                says.drive(&of(left, 0), &[]);
                fs::remove_file(scratch.path("far/2")).unwrap();
                let case = format!("{left}, {looks}, {needs:?}");
                let now = of("far/2", 1);
                for (turn, two) in ["restored", "kept", "kept"].into_iter().enumerate() {
                    let foreseen = says.status(&now);
                    let ends = says.drive(&now, &[]);
                    assert_eq!(words(&ends), format!("beside kept, read ran, two {two}"), "{case}: {ends:?}");
                    if turn > 0 {
                        let End::Ran(why, _) = &ends["read"] else { panic!("{case}: {ends:?}") };
                        let why = format!("{why:?}");
                        let is_named =
                            why.contains(&format!("it looked where {top}")) && why.contains("a result of two left");
                        assert!(is_named, "{case}: {why}");
                        assert!(matches!(foreseen["read"], Now::Runs(_)), "{case}: {foreseen:?}");
                        assert!(matches!(foreseen["beside"], Now::Holds(_)), "{case}: {foreseen:?}");
                    }
                }
                fs::remove_dir_all(scratch.path(top)).unwrap();
                new.drive(&now, &[]);
                for read in ["ran", "kept"] {
                    assert_eq!(words(&says.drive(&now, &[])), format!("beside kept, read {read}, two kept"), "{case}");
                    let found = |scratch: &Scratch| fs::read_to_string(scratch.path("found")).ok();
                    assert_eq!(found(&scratch), found(&nothing), "{case}");
                }
            }
        }
    }
}

/// One unit has `out` as a whole directory, first at one place, then at another one, then at the first one again, and a file that is
/// always the same. `read` needs only that file, opens what is in the second place and lists the directory above, and tells nobody.
/// This is how a pipeline had it whose stage got its directory from its code. The second place is empty again once the first is back.
#[test]
fn whoever_looks_into_a_directory_that_moved_and_came_back_finds_nothing() {
    for looks in [&["reads data/b/x"][..], &["lists data"], &["reads data/b/x", "lists data"]] {
        let scratch = Scratch::new();
        let says = Says { needs: [("read", "makes")].into(), ..Says::new(&scratch) };
        let run = |at: &str, turn| {
            let read = looks.iter().map(|look| format!("read {turn} {look}")).collect::<Vec<_>>().join(", ");
            words(&says.drive(&[("makes", &format!("data/{at}/: x deep/y, far/done")), ("read", &read)], &[]))
        };
        assert_eq!([run("a", 1), run("b", 1)], ["makes ran, read ran"; 2]);
        fs::remove_dir_all(scratch.path("data/a")).unwrap();
        assert_eq!([run("a", 2), run("a", 2)], ["makes restored, read ran", "makes kept, read kept"], "{looks:?}");
        assert_eq!(names(&scratch.path("data")), ["a"], "{looks:?}");
        let last = scratch.read("found");
        assert_eq!(last, if looks[looks.len() - 1].starts_with("lists") { "a" } else { "nothing" });
    }
}

/// Whoever asks for something that is not there, in a directory that was left or beside it, finds the same from nothing, and is kept.
/// So is whoever looks at a file that somebody put into the directory, or at a directory in which nothing is but one of somebody's:
/// nobody left these.
#[test]
fn what_would_be_the_same_without_a_directory_that_was_left_is_kept() {
    for (left, looks) in [
        ("out/l/x", "reads out/l/x"),
        ("out/l/x", "reads out/l/none"),
        ("out/l/: x", "reads out/l/none"),
        ("out/l/: x", "reads out/ll"),
        ("out/l/: x", "reads out/l/mine"),
        ("out/l/x", "lists out/l"),
        ("out/l/x", "reads out/l"),
    ] {
        let scratch = Scratch::new();
        scratch.write("out/own", "somebody's");
        let says = Says { needs: [("read", "two")].into(), ..Says::new(&scratch) };
        let run = |two, turn| words(&says.drive(&[("two", two), ("read", &format!("read {turn} {looks}"))], &[]));
        run("far/2", 1);
        run(left, 1);
        fs::remove_file(scratch.path("far/2")).unwrap();
        match looks {
            "reads out/l/mine" => scratch.write("out/l/mine", "somebody's"),
            "lists out/l" | "reads out/l" => fs::create_dir(scratch.path("out/l/mine")).unwrap(),
            _ => {}
        }
        assert_eq!(run("far/2", 2), "read ran, two restored", "{left}, {looks}");
        assert_eq!(run("far/2", 2), "read kept, two kept", "{left}, {looks}");
    }
}

/// `one` had `out/l` once and has the directory `way/d` later. As the first result comes back, that stays, since a link leads there.
/// So the second result is still there as a whole once it is wanted: `one` is kept and not put back, and nothing takes `out/l` away.
/// From nothing it would not be there, so whoever looks for it is not kept with what he found.
#[test]
fn nothing_is_kept_that_rests_on_an_older_file_of_a_unit_that_is_kept_since_its_directory_stayed() {
    let scratch = Scratch::new();
    scratch.write("out/own", "somebody's");
    symlink("out", scratch.path("way")).unwrap();
    let says = Says { needs: [("read", "one")].into(), ..Says::new(&scratch) };
    let run = |one: &str, turn| words(&says.drive(&[("one", one), ("read", &format!("read {turn} reads out/l"))], &[]));
    run("out/l", 1);
    run("way/d/: x", 1);
    fs::remove_file(scratch.path("out/l")).unwrap();
    assert_eq!(run("out/l", 1), "one restored, read kept");
    assert_eq!([run("way/d/: x", 2), run("way/d/: x", 2)], ["one kept, read ran"; 2]);
    fs::remove_file(scratch.path("out/l")).unwrap();
    assert_eq!([run("way/d/: x", 2), run("way/d/: x", 2)], ["one kept, read ran", "one kept, read kept"]);
}

/// An older result had a file in the directory in which the one of now has its own. All is deleted but the directory itself. Once the
/// own file is back, the directory is as from nothing, and a status knows that before.
#[test]
fn a_directory_into_which_an_output_comes_back_is_none_that_was_left() {
    for looks in ["reads out/l", "lists out"] {
        let scratch = Scratch::new();
        scratch.write("out/own", "somebody's");
        let says = Says { needs: [("read", "two")].into(), ..Says::new(&scratch) };
        let read = format!("read 1 {looks}");
        let of = |two| [("read", &*read), ("two", two)];
        for two in ["out/l/x", "out/l/y"] {
            says.drive(&of(two), &[]);
            fs::remove_file(scratch.path(two)).unwrap();
        }
        told();
        let foreseen = says.status(&of("out/l/y"));
        assert!(matches!(foreseen["read"], Now::Holds(_)), "{looks}: {foreseen:?}");
        assert_eq!(words(&says.drive(&of("out/l/y"), &[])), "read kept, two restored", "{looks}");
        assert_eq!(told(), Vec::<String>::new(), "{looks}");
    }
}

/// The words with which a unit can't be put back, or none.
fn in_the_way(end: &End) -> &str {
    if let End::Unplaced(unplaced) = end { &unplaced.error } else { "" }
}

/// `one` has this at `out/l` in the result that is to come back, and `two` a file of its own. Then `one` has `had` and `two` has
/// `left`, and the own file of `two` is gone, so that both are to be put back.
fn left_by_two<'s>(scratch: &'s Scratch, back: &str, had: &str, left: &str) -> Says<'s> {
    scratch.write("keep/k", "somebody's");
    scratch.write("out/own", "somebody's");
    symlink("out", scratch.path("way")).unwrap();
    let says = Says::new(scratch);
    assert_eq!(words(&says.drive(&[("one", back), ("two", "far/2")], &[])), "one ran, two ran");
    fs::remove_file(scratch.path("out/l")).unwrap();
    assert_eq!(words(&says.drive(&[("one", had), ("two", left)], &[])), "one ran, two ran");
    fs::remove_file(scratch.path("far/2")).unwrap();
    told();
    says
}

/// What another unit left at the place of an output is a whole directory. It goes as a file does that was left there, whatever the
/// unit of the output had itself once: nothing, a directory with another file, or one with the same file at another place. A status
/// says so.
#[test]
fn a_directory_that_was_left_is_not_in_the_way_of_another_unit() {
    for back in ["out/l -> ../keep/k", "out/l"] {
        for had in ["far/1", "out/m/: y", "out/m/: x"] {
            for left in ["out/l/: x", "out/l/: x deep/y k>../../keep/k"] {
                let scratch = Scratch::new();
                let says = left_by_two(&scratch, back, had, left);
                let (case, now) = (format!("{back}, after {had} and {left}"), [("one", back), ("two", "far/2")]);
                let foreseen = says.status(&now);
                assert!(foreseen.values().all(|now| matches!(now, Now::Restores(..))), "{case}: {foreseen:?}");
                assert_eq!(words(&says.drive(&now, &[])), "one restored, two restored", "{case}");
                assert_eq!((told(), scratch.path("out/l").is_dir()), (Vec::new(), false), "{case}");
                assert_eq!(words(&says.drive(&now, &[])), "one kept, two kept", "{case}");
                assert_eq!(scratch.read("keep/k"), "somebody's", "{case}");
            }
        }
    }
}

/// Where a link is in the path of such a directory, nobody can tell whose it is. It stays, and a line says so. The unit of the output
/// can't be put back, and the words for that name whose result left the directory, in each run until somebody deletes it.
#[test]
fn a_directory_that_was_left_in_the_way_of_an_output_is_named() {
    let scratch = Scratch::new();
    let says = left_by_two(&scratch, "out/l", "far/1", "way/l/: x");
    let now = [("one", "out/l"), ("two", "far/2")];
    for two in ["restored", "kept"] {
        let foreseen = says.status(&now);
        let ends = says.drive(&now, &[]);
        assert_eq!(words(&ends), format!("one failed, two {two}"));
        let why = "Is a directory; a result of two left it as way/l, and it can be deleted if no unit makes it now";
        assert_eq!(in_the_way(&ends["one"]), why);
        assert!(matches!(foreseen["one"], Now::Unplaced(_)), "{foreseen:?}");
    }
    let line = "way/l, which a result of two left, stays: way is a symbolic link";
    assert_eq!(told(), [line; 2], "a status says it, and the run that puts `two` back");
    fs::remove_dir_all(scratch.path("out/l")).unwrap();
    assert_eq!(words(&says.drive(&now, &[])), "one restored, two kept");
}

/// Whoever looks where a directory went finds nothing there, as from nothing, and is kept then: also where it was empty, or had an empty
/// one in it.
#[test]
fn a_directory_that_was_left_goes_with_all_that_is_in_it() {
    for (what, looks) in
        ["file", "nothing", "empty one"].into_iter().flat_map(|what| ["out/l", "out"].map(|at| (what, at)))
    {
        let scratch = Scratch::new();
        scratch.write("out/own", "somebody's");
        let run = |which: &str, turn: &str| {
            ["which", "turn"].into_iter().zip([which, turn]).for_each(|(at, text)| scratch.write(at, text));
            let does = |name: &str| {
                if name == "read" {
                    let is_there = scratch.path("out/l").exists();
                    let (found, asked) = match looks {
                        "out" => (names(&scratch.path("out")).join(" "), Question::Dir("out".to_owned())),
                        _ => (is_there.to_string(), file("out/l")),
                    };
                    scratch.write("found", &found);
                    return with_path(
                        done(name, vec![Asked::Alone(file("turn")), Asked::Alone(asked)]),
                        "found",
                        "found",
                    );
                }
                let which = scratch.read("which");
                match (which.as_str(), what) {
                    ("far/2", _) => scratch.write("far/2", "the same"),
                    (_, "nothing") => fs::create_dir_all(scratch.path("out/l")).unwrap(),
                    (_, "file") => scratch.write("out/l/x", "the same"),
                    _ => fs::create_dir_all(scratch.path("out/l/deep/deeper")).unwrap(),
                }
                with_path(done(name, vec![Asked::Alone(file("which"))]), "it", &which)
            };
            words(&drive_units(&scratch, vec![unit("two"), needs("read", &["two"])], does, &[]))
        };
        run("far/2", "1");
        assert_eq!(run("out/l", "1"), "read ran, two ran", "{what}, {looks}");
        fs::remove_file(scratch.path("far/2")).unwrap();
        assert_eq!(
            [run("far/2", "2"), run("far/2", "2")],
            ["read ran, two restored", "read kept, two kept"],
            "{what}, {looks}"
        );
        assert_eq!(scratch.read("found"), if looks == "out" { "own" } else { "false" }, "{what}");
    }
}

/// `two` left the directory `out/l`. Another unit has something in it now, or has it as a whole, or an empty directory that is in it,
/// or a link that leads to it or into it; or the unit itself has a file of it. Then all of it stays.
#[test]
fn a_directory_that_was_left_stays_where_a_unit_has_something_of_it() {
    let has = "out/l, which a result of two left, stays: a unit has something in it now";
    for (three, of_two, line) in [
        ("out/l/x", "far/2", Some(has)),
        ("out/l/: x deep/y", "far/2", None),
        ("out/l/deep/: y", "far/2", Some(has)),
        (
            "out/to -> l",
            "far/2",
            Some("out/l, which a result of two left, stays: out/to of three may be the same file by another path"),
        ),
        (
            "out/to -> l/deep",
            "far/2",
            Some("out/l, which a result of two left, stays: out/to of three may be the same file by another path"),
        ),
        ("far/3", "far/2, out/l/x", Some(has)),
    ] {
        let scratch = Scratch::new();
        scratch.write("out/own", "somebody's");
        let says = Says { needs: [("two", "three")].into(), ..Says::new(&scratch) };
        says.drive(&[("two", of_two), ("three", "far/3")], &[]);
        says.drive(&[("two", "out/l/: x deep/y"), ("three", "far/3")], &[]);
        let now = [("two", of_two), ("three", three)];
        says.drive(&[("two", "out/l/: x deep/y"), ("three", three)], &["three"]);
        fs::remove_file(scratch.path("far/2")).unwrap();
        told();
        let ends = says.drive(&now, &[]);
        assert_eq!(words(&ends), "three kept, two restored", "{three}, {of_two}");
        assert_eq!(tree(&scratch.path("out/l")), ["deep/y", "x"], "{three}, {of_two}");
        assert_eq!(told(), line.into_iter().map(str::to_owned).collect::<Vec<_>>(), "{three}, {of_two}");
        assert_eq!(words(&says.drive(&now, &[])), "three kept, two kept", "{three}, {of_two}");
    }
}

/// The run comes to `three` only after `two`. So the whole directory that `two` left goes, and `three` gets back from the store what it
/// has in there, as after a run from nothing.
#[test]
fn who_comes_later_gets_back_what_he_has_in_a_directory_that_went() {
    for (three, is) in [("out/l/x", "x"), ("out/l/deep/: y", "deep/y")] {
        let scratch = Scratch::new();
        scratch.write("out/own", "somebody's");
        let says = Says { needs: [("three", "two")].into(), ..Says::new(&scratch) };
        for (two, three) in
            [("far/2", "far/3"), ("out/l/: x deep/y", "far/3"), ("far/2", three), ("out/l/: x deep/y", "far/3")]
        {
            says.drive(&[("two", two), ("three", three)], &[]);
        }
        assert_eq!(tree(&scratch.path("out/l")), ["deep/y", "x"], "{three}");
        fs::remove_file(scratch.path("far/2")).unwrap();
        told();
        let now = [("two", "far/2"), ("three", three)];
        assert_eq!(words(&says.drive(&now, &[])), "three restored, two restored", "{three}");
        assert_eq!((tree(&scratch.path("out/l")), told()), (vec![is.to_owned()], vec![]), "{three}");
        assert_eq!(words(&says.drive(&now, &[])), "three kept, two kept", "{three}");
    }
}

/// Somebody puts something into the directory, or changes a file in it, while the plug-in is asked about the unit, right before it
/// would go. It is his from then on: nothing of it goes, and the unit is put back.
#[test]
fn a_directory_stays_into_which_somebody_wrote_right_before_it_would_go() {
    for (at, text) in [("out/l/mine", "mine"), ("out/l/deep/mine", "mine"), ("out/l/x", "mine")] {
        let scratch = Scratch::new();
        let mut says = Says::new(&scratch);
        says.drive(&[("two", "far/2")], &[]);
        says.drive(&[("two", "out/l/: x deep/y")], &[]);
        fs::remove_file(scratch.path("far/2")).unwrap();
        let does = || scratch.write(at, text);
        says.before_put = Some(("two", &does));
        assert_eq!(words(&says.drive(&[("two", "far/2")], &[])), "two restored", "{at}");
        assert_eq!((scratch.read(at), scratch.read("out/l/deep/y")), (text.to_owned(), "the same".to_owned()), "{at}");
    }
}

/// The system refuses to take away a file in the directory, or the directory itself, as it does where somebody just put something into
/// it. The rest stays, a line says why, and the unit is put back. Nobody is kept who looks at what stayed.
#[test]
fn what_can_not_be_taken_away_of_a_directory_stays_with_a_line() {
    for (error, stays) in [(libc::EACCES, "x y"), (libc::ENOTEMPTY, "")] {
        let does = move || {
            let scratch = Scratch::new();
            scratch.write("out/own", "somebody's");
            let says = Says { needs: [("read", "two")].into(), ..Says::new(&scratch) };
            let of = |two| [("two", two), ("read", "read 1 lists out/l")];
            says.drive(&of("far/2"), &[]);
            says.drive(&of("out/l/: x y"), &[]);
            fs::remove_file(scratch.path("far/2")).unwrap();
            told();
            // The engine itself takes files of the store away, so only the directory says no to the first one.
            let mode = |mode| fs::set_permissions(scratch.path("out/l"), fs::Permissions::from_mode(mode)).unwrap();
            if stays.is_empty() {
                refuse(libc::SYS_rmdir, error)
            } else {
                mode(0o555)
            }
            let ends = [(); 3].map(|()| words(&says.drive(&of("far/2"), &[])));
            assert_eq!(ends, ["read ran, two restored", "read ran, two kept", "read ran, two kept"], "{stays:?}");
            assert_eq!(names(&scratch.path("out/l")).join(" "), stays);
            let lines: Vec<_> = told().into_iter().filter(|line| line.starts_with("out/l, which")).collect();
            mode(0o755);
            let why = std::io::Error::from_raw_os_error(error);
            assert_eq!(lines[0], format!("out/l, which a result of two left, stays: {why}"), "{lines:?}");
        };
        std::thread::spawn(does).join().unwrap();
    }
}

/// As soon as something in the directory is not as the result had it, it is not said that it can be deleted: something of somebody's
/// is in it. It stays with all that is in it.
#[test]
fn a_directory_that_was_left_stays_with_what_somebody_put_in_it() {
    for case in ["a file more", "a hidden file more", "an empty directory more", "a link more", "a program now"] {
        let scratch = Scratch::new();
        let says = left_by_two(&scratch, "out/l -> ../keep/k", "far/1", "out/l/: x y");
        match case {
            "a file more" => scratch.write("out/l/mine", "mine"),
            "a hidden file more" => scratch.write("out/l/.mine", "mine"),
            "an empty directory more" => fs::create_dir(scratch.path("out/l/mine")).unwrap(),
            "a link more" => symlink("../../keep/k", scratch.path("out/l/mine")).unwrap(),
            _ => fs::set_permissions(scratch.path("out/l/x"), fs::Permissions::from_mode(0o755)).unwrap(),
        }
        let is = || (names(&scratch.path("out/l")), scratch.read("out/l/x"));
        let (was, now) = (is(), [("one", "out/l -> ../keep/k"), ("two", "far/2")]);
        for two in ["restored", "kept"] {
            let ends = says.drive(&now, &[]);
            assert_eq!(words(&ends), format!("one failed, two {two}"), "{case}");
            assert_eq!(is(), was, "{case}");
            let why = in_the_way(&ends["one"]);
            assert!(
                why.starts_with("Is a directory") && why.contains("a result of two left it as out/l"),
                "{case}: {why}"
            );
            assert!(!why.contains("can be deleted"), "{case}: {why}");
        }
        assert_eq!(
            told(),
            ["out/l, which a result of two left, stays: not all that is in it is as it was then"],
            "{case}"
        );
    }
}

/// That a directory has the same names and bytes as one that the unit had at another place says nothing of whose it is. It stays where
/// another unit has it now, or a file in it, and where somebody made it at a place where no result had a directory.
#[test]
fn a_directory_is_not_the_own_one_because_its_content_is_the_same() {
    for (case, two) in [
        ("another unit has it", "out/l/: x"),
        ("another unit has a file in it", "out/l/x"),
        ("somebody made it", "far/2"),
    ] {
        let scratch = Scratch::new();
        let is_somebodys = case == "somebody made it";
        let says = left_by_two(&scratch, "out/l -> ../keep/k", "out/m/: x", if is_somebodys { "far/3" } else { two });
        if is_somebodys {
            scratch.write("out/l/x", "the same");
        }
        let now = [("one", "out/l -> ../keep/k"), ("two", two)];
        for of_two in [if is_somebodys { "restored" } else { "kept" }, "kept"] {
            let ends = says.drive(&now, &[]);
            assert_eq!(words(&ends), format!("one failed, two {of_two}"), "{case}");
            assert_eq!(scratch.read("out/l/x"), "the same", "{case}");
            let why = in_the_way(&ends["one"]);
            assert!(!why.contains("can be deleted") || why.ends_with("if no unit makes it now"), "{case}: {why}");
        }
    }
}

/// What is a doubt for a file that was left is one for a directory too, and its line says that: the run does not come to a unit that
/// had it too, or a link is in its path.
#[test]
fn the_line_of_a_directory_that_was_left_says_who_can_have_it() {
    let line = |at: &str, why: &str| vec![format!("{at}, which a result of two left, stays: {why}")];
    for (left, is_threes, lines) in [
        ("out/l/: x y", true, line("out/l", "a result of three had it too, and this run does not come to that unit")),
        ("way/l/: x y", false, line("way/l", "way is a symbolic link")),
    ] {
        let scratch = Scratch::new();
        let says = left_by_two(&scratch, "out/l -> ../keep/k", "far/1", "far/3");
        if is_threes {
            says.drive(&[("one", "far/1"), ("two", "far/3"), ("three", left)], &[]);
            fs::remove_dir_all(scratch.path("out/l")).unwrap();
        }
        says.drive(&[("one", "far/1"), ("two", left)], &[]);
        let mut now = vec![("one", "far/1"), ("two", "far/2")];
        now.extend(is_threes.then_some(("three", "far/4")));
        told();
        assert_eq!(word(&says.drive(&now, &["two"])["two"]), "restored", "{left}");
        assert_eq!(told(), lines, "{left}");
        assert_eq!(names(&scratch.path("out/l")), ["x", "y"], "{left}");
    }
}

/// A file goes, and its directory is empty then. That stays, and the line names it by the first one of those in which nothing else is.
#[test]
fn a_line_names_a_directory_that_is_empty_once_a_file_went() {
    for (left, top) in [("out/l/x", Some("out/l")), ("out/m/l/x", Some("out/m")), ("out/x", None)] {
        let scratch = Scratch::new();
        scratch.write("out/own", "somebody's");
        let says = Says::new(&scratch);
        says.drive(&[("two", "far/2")], &[]);
        says.drive(&[("two", left)], &[]);
        fs::remove_file(scratch.path("far/2")).unwrap();
        told();
        assert_eq!(words(&says.drive(&[("two", "far/2")], &[])), "two restored", "{left}");
        let why = "stays: it is empty, and nobody can tell who made it";
        let lines: Vec<_> = top.iter().map(|top| format!("{top}, which a result of two left, {why}")).collect();
        assert_eq!(told(), lines, "{left}");
        assert_eq!(
            (words(&says.drive(&[("two", "far/2")], &[])), told()),
            ("two kept".to_owned(), Vec::new()),
            "{left}"
        );
        // The same once the project does not have a unit any more whose file is there.
        let scratch = Scratch::new();
        scratch.write("out/own", "somebody's");
        let says = Says::new(&scratch);
        says.drive(&[("two", "far/2"), ("old", left)], &[]);
        for lines in [lines.iter().map(|line| line.replace("two", "old")).collect(), Vec::new()] {
            told();
            let ends = says.with(&[("two", "far/2")], |engine| {
                engine.clear_gone(&["old".to_owned()].into()).unwrap();
                words(&drive::drive(engine, &[], 1).unwrap())
            });
            assert_eq!((ends, told()), ("two kept".to_owned(), lines), "{left}");
        }
    }
}

/// `two` gives a whole directory in which a file lies that `one` left and that nobody takes away, and does not empty it. So its
/// result has that file, which it would not have from nothing: it is not kept, as nothing would show that once the directory was
/// put back. What `two` wrote itself is its own, though it is the same, and so is what a whole result of it had there.
#[test]
fn a_directory_is_not_kept_with_a_file_that_another_unit_left() {
    let cases = [
        ("out/d/: x y", None, false),
        ("waits, out/d/: x y z", None, true),
        ("out/d/: x y", Some("waits, out/d/: x y z, far/2"), true),
    ];
    for (two, first, is_kept) in cases {
        let scratch = Scratch::new();
        fs::create_dir_all(scratch.path("out")).unwrap();
        symlink("out", scratch.path("way")).unwrap();
        let says = Says { needs: [("two", "one")].into(), ..Says::new(&scratch) };
        let drive = |one: &str, two: &str| says.drive(&[("one", one), ("two", two)], &[]);
        if let Some(first) = first {
            assert_eq!(words(&drive("far/1", first)), "one ran, two ran");
            fs::remove_dir_all(scratch.path("out/d")).unwrap();
        }
        drive("way/d/z", "far/2");
        drive("far/1", "far/2");
        fs::remove_file(scratch.path("far/1")).unwrap();
        assert_eq!(words(&drive("far/1", two)), "one restored, two ran");
        assert_eq!(tree(&scratch.path("out/d")), ["x", "y", "z"]);
        let ends = drive("far/1", two);
        assert_eq!(words(&ends), format!("one kept, two {}", if is_kept { "kept" } else { "ran" }), "{two}: {ends:?}");
        if !is_kept {
            let End::Ran(why, _) = &ends["two"] else { panic!("{ends:?}") };
            let why = format!("{why:?}");
            assert!(why.contains("out/d/z, which it did not write and a result of one left"), "{why}");
        }
        fs::remove_dir_all(scratch.path("out/d")).unwrap();
        assert_eq!(words(&drive("far/1", two)), format!("one kept, two {}", if is_kept { "restored" } else { "ran" }));
        assert_eq!(tree(&scratch.path("out/d")), if is_kept { &["x", "y", "z"][..] } else { &["x", "y"] }, "{two}");
        assert_eq!(words(&drive("far/1", two)), "one kept, two kept", "{two}");
    }
    // What a tool leaves for itself in its own directory is no file of another unit.
    let scratch = Scratch::new();
    let says = Says::new(&scratch);
    let ends = ["out/d/z", "out/d/: x y", "out/d/: x y"].map(|two| words(&says.drive(&[("two", two)], &[])));
    assert_eq!(ends, ["two ran", "two ran", "two kept"]);
    assert_eq!(tree(&scratch.path("out/d")), ["x", "y", "z"]);
}

/// The place of the file had a directory with one file once, and then a whole one, which is there now. That goes as a whole where the
/// file comes back, and not first without the file that the second result left, as then it is not known as the unit's own.
#[test]
fn a_directory_in_the_place_of_a_file_goes_as_a_whole() {
    for dir in ["out/l/: x", "out/l/: x y"] {
        let scratch = Scratch::new();
        let says = Says::new(&scratch);
        let drive = |one: &str| words(&says.drive(&[("one", one)], &[]));
        drive("out/l");
        fs::remove_file(scratch.path("out/l")).unwrap();
        drive("out/l/x");
        drive(dir);
        let Now::Restores(..) = &says.status(&[("one", "out/l")])["one"] else { panic!("{dir}") };
        assert_eq!([(); 2].map(|()| drive("out/l")), ["one restored", "one kept"], "{dir}");
        assert_eq!(scratch.read("out/l"), "the same");
    }
}

/// `a` can't be put back, as what `b` left is in the way: `b` is kept with its own, or can't be put back itself. So nothing of `a`
/// changes, and what another result of it left stays.
#[test]
fn a_unit_that_can_not_be_put_back_loses_no_file() {
    for (left, ends) in [("far/2", "a failed, b kept"), ("out/u", "a failed, b failed")] {
        let scratch = Scratch::new();
        let says = Says::new(&scratch);
        let first = [("a", "out/d/x"), ("b", left)];
        says.drive(&first, &[]);
        fs::remove_dir_all(scratch.path("out/d")).unwrap();
        says.drive(&[("a", "out/v"), ("b", "out/d")], &[]);
        if left == "out/u" {
            fs::remove_file(scratch.path(left)).unwrap();
            scratch.write("out/u/own", "somebody's");
        }
        let was = there(&scratch);
        let runs = [(); 2].map(|()| (words(&says.drive(&first, &[])), there(&scratch)));
        assert_eq!(runs, [(); 2].map(|()| (ends.to_owned(), was.clone())));
    }
}

/// One result of a unit has a link, and another one a file below the path of that. It is not put back through the link, over what
/// somebody has where that leads: the unit fails, and the words name the link and whose result left it. A status says so too, and so
/// it is where the link is of another version, and where the plug-in says that the output may be put back. A link that somebody made
/// himself after the run leads to what can be his: where the plug-in has no word for the output, nothing is put over what no result
/// had there, and where it says that the output may be put back, that is for it to judge.
#[test]
fn nothing_is_put_back_through_a_link_that_another_result_left() {
    for (link, file) in [("out/d", "out/d/x"), ("out/d", "out/d/in/x"), ("way/d", "out/d/x")] {
        // The version of which the result with the link is, if there is one, and whether that link is still there.
        for (version, is_left) in [(Some("1"), true), (Some("2"), true), (Some("1"), false), (None, false)] {
            let scratch = Scratch::new();
            ["out", "other"].iter().for_each(|dir| fs::create_dir_all(scratch.path(dir)).unwrap());
            symlink("out", scratch.path("way")).unwrap();
            let mut says = Says::new(&scratch);
            says.drive(&[("one", file)], &[]);
            fs::remove_dir_all(scratch.path("out/d")).unwrap();
            let to = file.replace("out/d", "src");
            scratch.write(&to, "somebody's");
            if let Some(version) = version {
                says.version = version;
                let to = if is_left { "../src" } else { "../other" };
                assert_eq!(words(&says.drive(&[("one", &format!("{link} -> {to}"))], &[])), "one ran");
                says.version = "1";
            }
            if !is_left {
                let _ = fs::remove_file(scratch.path(link));
                symlink("../src", scratch.path(link)).unwrap();
            }
            let case = format!("{link} of version {version:?}, then {file}, still there: {is_left}");
            let foreseen = says.status(&[("one", file)]);
            let ends = says.drive(&[("one", file)], &[]);
            if is_left {
                assert_eq!((words(&ends).as_str(), scratch.read(&to).as_str()), ("one failed", "somebody's"), "{case}");
                let said = format!("{:?}", ends["one"]);
                assert!(said.contains(&format!("a result of one left it as {link}")), "{case}: {said}");
                assert!(matches!(foreseen["one"], Now::Unplaced(_)), "{case}: {foreseen:?}");
                says.says = Some(("one", PutAnswer::Put));
                let ends = says.drive(&[("one", file)], &[]);
                assert_eq!((words(&ends).as_str(), scratch.read(&to).as_str()), ("one failed", "somebody's"), "{case}");
            } else {
                assert_eq!((words(&ends).as_str(), scratch.read(&to).as_str()), ("one failed", "somebody's"), "{case}");
                let why = why_not(&ends["one"]);
                assert!(why.contains("leads there, to ../src, and no result had what is there now"), "{case}: {why}");
                assert!(matches!(foreseen["one"], Now::Unplaced(_)), "{case}: {foreseen:?}");
                says.says = Some(("one", PutAnswer::Put));
                let ends = says.drive(&[("one", file)], &[]);
                assert_eq!((words(&ends).as_str(), scratch.read(&to).as_str()), ("one restored", "the same"), "{case}");
            }
        }
    }
}

/// Where the plug-in says that an output may be put back through a link that somebody made after the run, what is at its end is for it
/// to judge, and the output is put back. A link that comes after the plug-in said so is one that it did not see: nothing is put over
/// what no result had at its end, and that stays.
#[test]
fn a_link_that_comes_after_the_plug_in_said_that_an_output_may_be_put_back_leads_to_what_stays() {
    for when in ["after it says", "before it says"] {
        let scratch = Scratch::new();
        fs::create_dir_all(scratch.path("keep")).unwrap();
        let mut says = Says::new(&scratch);
        says.says = Some(("one", PutAnswer::Put));
        assert_eq!(words(&says.drive(&[("one", "out/d/x")], &[])), "one ran", "{when}");
        fs::remove_dir_all(scratch.path("out/d")).unwrap();
        scratch.write("keep/x", "somebody's");
        let link = || symlink("../keep", scratch.path("out/d")).unwrap();
        match when {
            "before it says" => says.before_put = Some(("one", &link)),
            _ => says.comes_back = Some(("one", &link)),
        }
        let ends = says.drive(&[("one", "out/d/x")], &[]);
        let is = (words(&ends), scratch.read("keep/x"));
        assert!(scratch.path("out/d").is_symlink(), "{when}");
        if when == "before it says" {
            assert_eq!((is.0.as_str(), is.1.as_str()), ("one restored", "the same"), "{when}");
        } else {
            assert_eq!((is.0.as_str(), is.1.as_str()), ("one failed", "somebody's"), "{when}");
            let why = why_not(&ends["one"]);
            let said = "the link out/d leads there, to ../keep, and no result had what is there now";
            assert!(why.contains(said), "{when}: {why}");
        }
    }
}

/// A file that stays is where another unit has a directory. That unit can't be put back, and the words for that name the file and
/// whose result left it, in each run until somebody takes the file away.
#[test]
fn what_is_in_the_way_of_an_output_is_named() {
    for [one, two] in [["one", "two"], ["two", "one"]] {
        let scratch = Scratch::new();
        fs::create_dir_all(scratch.path("out")).unwrap();
        symlink("out", scratch.path("way")).unwrap();
        let says = Says::new(&scratch);
        says.drive(&[(one, "way/d"), (two, "far/2")], &[]);
        fs::remove_file(scratch.path("out/d")).unwrap();
        let now = [(one, "far/1"), (two, "out/d/x")];
        says.drive(&now, &[]);
        fs::remove_dir_all(scratch.path("out/d")).unwrap();
        fs::remove_file(scratch.path("far/1")).unwrap();
        scratch.write("out/d", "the same");
        let words = format!("; a result of {one} left it as way/d, and it can be deleted if no unit makes it now");
        for does in ["restored", "kept"] {
            let Now::Unplaced(foreseen) = &says.status(&now)[two] else { panic!("the status says another thing") };
            let ends = says.drive(&now, &[]);
            let End::Unplaced(unplaced) = &ends[two] else { panic!("{ends:?}") };
            assert_eq!((word(&ends[one]), foreseen), (does, unplaced));
            assert!(unplaced.path.ends_with("out/d") && unplaced.error.ends_with(&words), "{unplaced}");
        }
        fs::remove_file(scratch.path("out/d")).unwrap();
        let ends = says.drive(&now, &[]);
        assert_eq!([one, two].map(|unit| word(&ends[unit])), ["kept", "restored"]);
    }
}

/// Two units had the same file at different times. It goes with the one that is put back, also where the other one is not.
#[test]
fn a_file_that_two_units_left_goes_with_either() {
    for refused in ["one", "two"] {
        let scratch = Scratch::new();
        let mut says = Says::new(&scratch);
        let now = [("one", "out/1"), ("two", "out/2")];
        for units in [[("one", "out/b"), ("two", "far/2")], [("one", "far/1"), ("two", "out/b")], now] {
            says.drive(&units, &[]);
        }
        now.iter().for_each(|(_, path)| fs::remove_file(scratch.path(path)).unwrap());
        says.says = Some((refused, PutAnswer::Refuse("it is somebody's".to_owned())));
        let [first, second] = if refused == "one" { ["failed", "restored"] } else { ["restored", "failed"] };
        assert_eq!(words(&says.drive(&now, &[])), format!("one {first}, two {second}"));
        assert_eq!(there(&scratch), [if refused == "one" { "2" } else { "1" }], "{refused}");
    }
}

/// An output of the unit is in its place, and is put there anew with the directory in which it lies. That is no change after the
/// fact, and no reason to run the unit.
#[test]
fn a_unit_is_put_back_where_one_output_lies_in_another_and_a_file_was_left() {
    let scratch = Scratch::new();
    let says = Says::new(&scratch);
    says.drive(&[("make", "out/old")], &[]);
    let now = [("make", "out/d/: x y, out/d/x")];
    says.drive(&now, &[]);
    fs::remove_file(scratch.path("out/d/y")).unwrap();
    assert_eq!(words(&says.drive(&now, &[])), "make restored");
    assert_eq!(tree(&scratch.path("out")), ["d/x", "d/y"]);
}

/// Somebody puts a link in the place of a directory while the plug-in is asked, so that the file of `two` is the one that `one`
/// left. Whose it is is asked once more as it goes: it stays, and a line says why. Nobody reads while it is gone, and `two` keeps it.
#[test]
fn an_output_that_a_link_makes_of_a_left_file_while_the_plug_in_is_asked_stays() {
    let scratch = Scratch::new();
    let links = || {
        fs::remove_dir_all(scratch.path("way")).unwrap();
        symlink("out", scratch.path("way")).unwrap();
    };
    let mut says = Says { needs: [("one", "two"), ("read", "one"), ("late", "read")].into(), ..Says::new(&scratch) };
    let now = |one, late, read| [("one", one), ("two", "way/b"), ("late", late), ("read", read)];
    says.drive(&now("out/b", "out/l", "read 1 reads way/b"), &[]);
    says.drive(&now("out/a", "out/m", "read 1 reads way/b"), &[]);
    ["out/a", "out/m"].iter().for_each(|path| fs::remove_file(scratch.path(path)).unwrap());
    says.found.borrow_mut().clear();
    says.before_put = Some(("one", &links));
    let now = now("out/a", "out/m", "read 2 reads way/b");
    assert_eq!(words(&says.drive(&now, &[])), "late restored, one restored, read ran, two kept");
    let line = "out/b, which a result of one left, stays: way/b of two may be the same file by another path";
    assert_eq!(told(), [line]);
    assert_eq!(*says.found.borrow(), ["read 2: there"]);
    assert_eq!(there(&scratch), ["a", "b", "m"]);
    says.before_put = None;
    // The record of `read` can say that the file changed while it ran, and then it runs once more.
    says.drive(&now, &[]);
    let ends = says.drive(&now, &[]);
    assert_eq!(words(&ends), "late kept, one kept, read kept, two kept", "{ends:?}");
    assert!(says.found.borrow().iter().all(|found| found == "read 2: there"));
}

/// Somebody takes the output of `one` away right after it was put back, while the plug-in is asked about `two`. Nobody says then
/// that `one` has it: `one` runs.
#[test]
fn a_unit_runs_of_which_an_output_went_right_after_it_was_put_back() {
    let scratch = Scratch::new();
    let goes = || fs::remove_file(scratch.path("out/a")).unwrap();
    let mut says = Says::new(&scratch);
    let now = [("one", "out/a"), ("two", "far/b")];
    says.drive(&now, &[]);
    fs::remove_file(scratch.path("out/a")).unwrap();
    // As something lies there, `two` comes back alone, after `one`. `together.rs` has the same for units that come side by side.
    scratch.write("far/b", "else");
    says.before_put = Some(("two", &goes));
    let ends = says.drive(&now, &[]);
    assert_eq!((words(&ends).as_str(), scratch.read("out/a").as_str()), ("one ran, two restored", "the same"));
}

/// A status says what the run does, and writes nothing: that the unit is put back, also where what was left is in the way, and which
/// file stays, with what leads to it.
#[test]
fn a_status_says_what_the_run_does_with_what_was_left() {
    for (before, now, two, says_it) in [
        ("out/b", "far/a", "out/c", None),
        ("out/b", "far/a, out/b/x", "out/c", None),
        ("way/b", "far/a", "out/c", Some("way is a symbolic link")),
        ("out/l -> ../far/own", "far/a", "out/c", None),
        ("out/l -> ../far", "far/a", "out/c", Some("out/l is a symbolic link")),
        ("out/b", "far/a", "out/t -> b", Some("out/t of two may be the same file by another path")),
        ("out/b", "far/a", "way/b", Some("way/b of two may be the same file by another path")),
        ("out/d/x", "far/a", "waits, way/d/: x y", Some("way/d of two may be the same file by another path")),
        ("out/b", "far/a", "last -> way", Some("last of two may be the same file by another path")),
    ] {
        let scratch = Scratch::new();
        fs::create_dir_all(scratch.path("out")).unwrap();
        symlink("out", scratch.path("way")).unwrap();
        // A link that leads nowhere is no output.
        scratch.write("far/own", "somebody's");
        // Who has a link to what `one` left comes after it, if nothing says otherwise.
        let needs = two.contains("->").then_some(("one", "two")).into_iter().collect();
        let says = Says { needs, ..Says::new(&scratch) };
        says.drive(&[("one", before), ("two", "far/two")], &[]);
        if now.contains("out/b/x") {
            fs::remove_file(scratch.path("out/b")).unwrap();
        }
        let now = [("one", now), ("two", two)];
        says.drive(&now, &[]);
        let _ = fs::remove_file(scratch.path("far/a"));
        if now[0].1.contains("out/b/x") {
            fs::remove_dir_all(scratch.path("out/b")).unwrap();
            scratch.write("out/b", "the same");
        }
        let files = || ["out", "far"].map(|dir| tree(&scratch.path(dir)));
        let (case, was) = (format!("{before}, then {now:?}"), files());
        let (left, _) = before.split_once(" -> ").unwrap_or((before, ""));
        let lines: Vec<_> =
            says_it.iter().map(|why| format!("{left}, which a result of one left, stays: {why}")).collect();
        told();
        let foreseen = &says.status(&now)["one"];
        assert!(matches!(foreseen, Now::Restores(..)), "{case}: {foreseen:?}");
        assert_eq!((files(), told()), (was, lines.clone()), "{case}: a status writes nothing");
        assert_eq!((word(&says.drive(&now, &[])["one"]), told()), ("restored", lines), "{case}");
    }
}

/// Runs this test again where it can mount directories, and says whether it is there already.
fn can_mount(test: &str) -> bool {
    if std::env::var_os("CAN_MOUNT").is_some() {
        return true;
    }
    let mut again = Command::new("/usr/bin/unshare");
    again.args(["--user", "--map-root-user", "--mount"]).arg(std::env::current_exe().unwrap());
    let done = again.args(["--exact", &test_named(test), "--ignored", "--nocapture"]).env("CAN_MOUNT", "1").status();
    assert!(done.is_ok_and(|done| done.success()), "it failed there, or nothing can be mounted here");
    false
}

/// Gives this directory another path.
fn mount(scratch: &Scratch, from: &str, to: &str) {
    [from, to].iter().for_each(|dir| fs::create_dir_all(scratch.path(dir)).unwrap());
    let done = Command::new("mount").arg("--bind").args([scratch.path(from), scratch.path(to)]).status();
    assert!(done.is_ok_and(|done| done.success()), "UNKNOWN: nothing can be mounted here");
}

/// A mount gives a directory a second path, and no text says so. What `b` left by the one is what `a` has by the other, or what it
/// has itself now. It stays.
#[test]
#[ignore = "it mounts directories, which few machines allow"]
fn a_file_that_somebody_has_over_a_mount_stays() {
    if !can_mount("a_file_that_somebody_has_over_a_mount_stays") {
        return;
    }
    for [out, mnt] in [["out", "mnt"], ["mnt", "out"]] {
        for (of_a, waits) in [("d/: x", "waits, "), ("d/x", "")] {
            let scratch = Scratch::new();
            mount(&scratch, "out", "mnt");
            let says = Says { needs: [("read", "a")].into(), ..Says::new(&scratch) };
            let (was_b, now_a) = (format!("{out}/d/x"), format!("{waits}{mnt}/{of_a}"));
            let read = |turn: u32| format!("read {turn} reads {mnt}/d/x");
            says.drive(&[("a", "far/c"), ("b", &was_b), ("free", "far/f1"), ("read", &read(1))], &[]);
            says.drive(&[("a", &now_a), ("b", "far/b"), ("free", "far/f1"), ("read", &read(1))], &[]);
            fs::remove_file(scratch.path("far/b")).unwrap();
            // `free` runs in the same round, so nobody looks at the kept ones once more.
            let ends = says.drive(&[("a", &now_a), ("b", "far/b"), ("free", "far/f2"), ("read", &read(2))], &[]);
            assert_eq!(words(&ends), "a kept, b restored, free ran, read ran", "{out} {of_a}");
            assert_eq!(scratch.read("found"), "there", "{out} {of_a}");
        }
        for [before, now, gone] in [["a", "a, c", "c"], ["d/x", "d/: x, c", "c"], ["d/sub/x", "d/: sub/x, c", "d"]] {
            let scratch = Scratch::new();
            mount(&scratch, "out", "mnt");
            let says = Says::new(&scratch);
            let drive = |dir: &str, make: &str| {
                let make: Vec<String> = make.split(", ").map(|one| format!("{dir}/{one}")).collect();
                words(&says.drive(&[("make", &make.join(", "))], &[]))
            };
            drive(out, before);
            drive(mnt, now);
            let (at, was) = (scratch.path("out").join(gone), tree(&scratch.path("out")));
            if at.is_dir() {
                fs::remove_dir_all(at).unwrap()
            } else {
                fs::remove_file(at).unwrap()
            }
            let ends = [drive(mnt, now), drive(mnt, now)];
            assert_eq!(ends, ["make restored", "make kept"], "{out}/{before}, then {mnt}/{now}");
            assert_eq!(tree(&scratch.path("out")), was, "{out}/{before}, then {mnt}/{now}");
        }
    }
    // The mounted directory lies in the one that is an output.
    let scratch = Scratch::new();
    mount(&scratch, "real/out", "mnt");
    let says = Says { needs: [("read", "a")].into(), ..Says::new(&scratch) };
    says.drive(&[("a", "far/c"), ("b", "mnt/x"), ("free", "far/f1"), ("read", "read 1 reads real/out/x")], &[]);
    let now = |b, free, read| [("a", "waits, real/: out/x"), ("b", b), ("free", free), ("read", read)];
    says.drive(&now("far/b", "far/f1", "read 1 reads real/out/x"), &[]);
    fs::remove_file(scratch.path("far/b")).unwrap();
    let ends = says.drive(&now("far/b", "far/f2", "read 2 reads real/out/x"), &[]);
    assert_eq!(
        (words(&ends).as_str(), scratch.read("found").as_str()),
        ("a kept, b restored, free ran, read ran", "there")
    );
    // Nobody is known to have it by the other path. The name is one that the kernel's list has in another way.
    let scratch = Scratch::new();
    mount(&scratch, "real", "m n");
    let says = Says::new(&scratch);
    says.drive(&[("one", "m n/b")], &[]);
    says.drive(&[("one", "far/a")], &[]);
    fs::remove_file(scratch.path("far/a")).unwrap();
    told();
    assert_eq!(words(&says.drive(&[("one", "far/a")], &[])), "one restored");
    let line = "m n/b, which a result of one left, stays: something is mounted at m n";
    assert_eq!((told(), scratch.path("real/b").exists()), (vec![line.to_owned()], true));
}

/// Where the list of what is mounted can't be read, nobody can tell whether something is on the way.
#[test]
#[ignore = "it mounts directories, which few machines allow"]
fn a_file_stays_where_nobody_can_tell_what_is_mounted() {
    if !can_mount("a_file_stays_where_nobody_can_tell_what_is_mounted") {
        return;
    }
    let scratch = Scratch::new();
    let says = Says::new(&scratch);
    says.drive(&[("one", "out/b")], &[]);
    says.drive(&[("one", "out/a")], &[]);
    fs::remove_file(scratch.path("out/a")).unwrap();
    let done = Command::new("mount").args(["-t", "tmpfs", "none", "/proc"]).status();
    assert!(done.is_ok_and(|done| done.success()), "UNKNOWN: nothing can be mounted here");
    told();
    let ends = words(&says.drive(&[("one", "out/a")], &[]));
    let (line, there) = (told().join(" "), there(&scratch).join(" "));
    assert_eq!((ends.as_str(), there.as_str()), ("one restored", "a b"), "{line}");
    let says =
        "out/b, which a result of one left, stays: nobody can tell whether something is mounted on the way to it";
    assert!(line.starts_with(says), "{line}");
}

/// Two units that name one place are refused, in the same words over a mount as through a link. What a unit makes is found by
/// whoever reads it by the other path, and what is put back stays.
#[test]
#[ignore = "it mounts directories, which few machines allow"]
fn a_place_over_a_mount_is_one_place() {
    if !can_mount("a_place_over_a_mount_is_one_place") {
        return;
    }
    let mut wrong = Vec::new();
    for paths in [["out/a", "way/a"], ["way/a", "out/a"], ["out/d/: a b", "way/d/a"], ["way/d/a", "out/d/: a b"]] {
        let [by_link, by_mount] = [false, true].map(|mounts| {
            let scratch = Scratch::new();
            fs::create_dir_all(scratch.path("out")).unwrap();
            if mounts {
                mount(&scratch, "out", "way")
            } else {
                symlink("out", scratch.path("way")).unwrap()
            }
            let says = Says::new(&scratch);
            let ends = [(); 2].map(|()| says.drive(&[("one", paths[0]), ("two", paths[1])], &[]));
            ends.map(|ends| format!("{ends:?}"))
        });
        if by_link != by_mount || !by_mount[0].contains("Failed") {
            wrong.push(format!("{paths:?}: {by_link:#?} {by_mount:#?}"));
        }
    }
    assert!(wrong.is_empty(), "{}", wrong.join("\n"));
    for paths in [["out/a", "way/a"], ["way/a", "out/a"]] {
        let scratch = Scratch::new();
        mount(&scratch, "out", "way");
        let says = Says { needs: [("read", "make")].into(), ..Says::new(&scratch) };
        let drive = |read: &str| {
            let read = format!("{read} reads {}", paths[1]);
            words(&says.drive(&[("make", paths[0]), ("read", &read)], &[]))
        };
        drive("read 1");
        fs::remove_file(scratch.path("out/a")).unwrap();
        let ends = [drive("read 2"), drive("read 2")];
        assert_eq!(ends, ["make restored, read ran", "make kept, read kept"], "{paths:?}");
        assert_eq!(scratch.read("found"), "there", "{paths:?}");
    }
}

/// `copy` has a result from when the file of `make` was not there, though it belongs there. That result does not hold once the
/// file is put back.
#[test]
fn a_result_from_when_the_file_was_gone_does_not_stay() {
    let scratch = Scratch::new();
    drive_at(&scratch, "out/a", "1");
    fs::remove_file(scratch.path("out/a")).unwrap();
    for turn in ["1", "2"] {
        drive_of(&scratch, vec![unit("copy")], "out/a", turn);
        assert_eq!(scratch.read("copied"), format!("nothing, {turn}"));
    }
    for ends in [["restored", "ran"], ["kept", "kept"]] {
        let now = drive_at(&scratch, "out/a", "2");
        assert_eq!(["make", "copy"].map(|unit| word(&now[unit])), ends, "{now:?}");
        assert_eq!(scratch.read("copied"), "the same, 2", "{now:?}");
    }
}

/// Somebody gave an output another name and left a link to it at the old place, for whoever still asks there. An earlier result
/// had a file there with the same text, but the link is somebody's own. One that the unit made itself stays too.
#[test]
fn a_link_from_the_old_place_to_the_new_one_stays() {
    for before in ["out/a", "link out/a"] {
        let scratch = Scratch::new();
        // A link that leads nowhere is no output.
        scratch.write("out/b", "the same");
        drive_at(&scratch, before, "1");
        fs::remove_file(scratch.path("out/a")).unwrap();
        drive_at(&scratch, "out/b", "1");
        fs::remove_file(scratch.path("out/b")).unwrap();
        symlink("b", scratch.path("out/a")).unwrap();
        let ends = drive_at(&scratch, "out/b", "2");
        assert_eq!(word(&ends["make"]), "restored", "{before}: {ends:?}");
        assert_eq!(scratch.read("copied"), "the same, 2", "{before}: {ends:?}");
        assert_eq!(there(&scratch), ["a", "b"], "{before}: {ends:?}");
        assert_eq!(fs::read_link(scratch.path("out/a")).unwrap(), Path::new("b"), "{before}: {ends:?}");
    }
}

/// What a result left is a link to a directory. It stays, as somebody can have a path through it.
#[test]
fn a_link_that_was_left_stays_and_what_it_leads_to() {
    let scratch = Scratch::new();
    scratch.write("far/own", "somebody's");
    scratch.write("out/a", "");
    let drive = |one| words(&Says::new(&scratch).drive(&[("one", one)], &[]));
    drive("out/way -> ../far");
    drive("out/a");
    fs::remove_file(scratch.path("out/a")).unwrap();
    assert_eq!([drive("out/a"), drive("out/a")], ["one restored", "one kept"]);
    assert_eq!((there(&scratch).join(" "), scratch.read("far/own")), ("a way".to_owned(), "somebody's".to_owned()));
}

/// Two names of one file are two places. One of them is an output of the wanted result, and an older result had the other one:
/// that goes, and the output stays. Where the two differ in upper and lower case alone, or one of them has a letter that is not
/// ASCII, the file system can take both for one name, and it stays, also where the output has another text.
#[test]
fn another_name_of_the_own_file_goes_and_the_file_stays() {
    for (older, own, stays) in [
        ("out/a", "out/b, out/c", false),
        ("out/B", "out/b, out/c", true),
        ("out/\u{fc}", "out/b, out/c", true),
        ("out/a", "out/b, out/c, out/\u{fc}", true),
        ("out/B", "out/b = another, out/c", true),
        ("out/\u{fc}", "out/b = another, out/c = another", true),
        ("out/a", "out/b = another, out/c, out/\u{fc} = another", true),
    ] {
        let scratch = Scratch::new();
        let says = Says::new(&scratch);
        says.drive(&[("make", older)], &[]);
        fs::remove_file(scratch.path(older)).unwrap();
        says.drive(&[("make", own)], &[]);
        let text = scratch.read("out/b");
        match text.as_str() {
            "the same" => fs::hard_link(scratch.path("out/b"), scratch.path(older)).unwrap(),
            _ => scratch.write(older, "the same"),
        }
        fs::remove_file(scratch.path("out/c")).unwrap();
        told();
        assert_eq!(words(&says.drive(&[("make", own)], &[])), "make restored", "{older}, then {own}");
        assert_eq!((scratch.path(older).exists(), told().len()), (stays, usize::from(stays)), "{older}, then {own}");
        assert_eq!(scratch.read("out/b"), text, "{older}, then {own}");
    }
}

/// `one` and `two` each write the same text to the file in `out` that their part of `which` names, such as `b c`, and take away
/// the one that they wrote before. Only these are asked for.
fn drive_two(scratch: &Scratch, which: &str, wanted: &[&str]) -> BTreeMap<String, End> {
    let run = |name: &str| {
        let (own, was) = (scratch.read(&format!("which-{name}")), scratch.path(&format!("was-{name}")));
        let is_now = |own: &String| ["one", "two"].iter().any(|name| scratch.read(&format!("which-{name}")) == *own);
        if let Some(was) = fs::read_to_string(&was).ok().filter(|was| !is_now(was)) {
            fs::remove_file(scratch.path("out").join(was)).unwrap();
        }
        fs::write(was, &own).unwrap();
        scratch.write(&format!("out/{own}"), "the same");
        with_path(done(name, vec![Asked::Alone(file(&format!("which-{name}")))]), "it", &format!("out/{own}"))
    };
    for (name, own) in ["one", "two"].into_iter().zip(which.split(' ')) {
        scratch.write(&format!("which-{name}"), own);
    }
    drive_units(scratch, vec![unit("one"), needs("two", &["one"])], run, wanted)
}

/// What one result left can be what another unit makes now, with the same text. It is no longer the first one's to take away,
/// also where the run does not ask for the other unit, so that nothing would put it back. Where the other one is decided after it,
/// nobody knows yet that it makes the file: it goes, and is put back in the same run.
#[test]
fn a_file_that_another_unit_makes_now_stays() {
    let one_to_two = ["b c", "a b", "one", "two"];
    let two_to_one = ["c b", "b a", "two", "one"];
    for ([before, now, from, to], wanted) in [(one_to_two, &["one"][..]), (one_to_two, &[]), (two_to_one, &[])] {
        let scratch = Scratch::new();
        drive_two(&scratch, before, &[]);
        drive_two(&scratch, now, &[]);
        assert_eq!(there(&scratch), ["a", "b"]);
        let of_other = || fs::metadata(scratch.path("out/b")).unwrap().ino();
        let was = of_other();
        fs::remove_file(scratch.path("out/a")).unwrap();
        let ends = drive_two(&scratch, now, wanted);
        let case = format!("from {from} to {to}, {wanted:?}: {ends:?}");
        let is_later = from == "one" && wanted.is_empty();
        assert_eq!(word(&ends[from]), "restored", "{case}");
        assert_eq!(there(&scratch), ["a", "b"], "{case}");
        assert_eq!(of_other() != was, is_later, "{case}: whether it was taken away and put back");
        let does = if is_later { "restored" } else { "kept" };
        assert!(ends.get(to).is_none_or(|end| word(end) == does), "{case}");
        let line = "out/b, which a result of one left, stays: a result of two had it too, and this run does not come to that unit";
        assert_eq!(told(), vec![line; wanted.len()], "{case}");
    }
}

/// Both had the file once, and nobody has it now: `two` has again what it had first, and its newest result is the one with the file.
/// `two` is decided after `one`. The file goes, so whoever reads after `one` does not find it. Where the run does not come to
/// `two`, nobody can tell, and the file stays.
#[test]
fn a_file_goes_that_a_later_unit_had_once() {
    for (wanted, first, next, left) in [
        (&[][..], "one restored, read ran, two kept", "one kept, read kept, two kept", &[][..]),
        (&["one", "read"], "one restored, read ran", "one kept, read ran", &["b"]),
    ] {
        let scratch = Scratch::new();
        fs::create_dir_all(scratch.path("out")).unwrap();
        let says = Says { needs: [("two", "one"), ("read", "one")].into(), ..Says::new(&scratch) };
        let drive = |one: &str, two: &str, turn: u32, wanted: &[&str]| {
            words(&says.drive(&[("one", one), ("two", two), ("read", &format!("read {turn} reads out/b"))], wanted))
        };
        drive("out/b", "far/c", 1, &[]);
        drive("far/a", "out/b", 1, &[]);
        drive("far/a", "far/c", 1, &[]);
        fs::remove_file(scratch.path("far/a")).unwrap();
        says.found.borrow_mut().clear();
        told();
        // A status asks for all.
        assert!(matches!(says.status(&[("one", "far/a"), ("two", "far/c")])["one"], Now::Restores(..)));
        assert_eq!(told(), [""; 0]);
        assert_eq!([(); 2].map(|()| drive("far/a", "far/c", 2, wanted)), [first, next], "{wanted:?}");
        assert_eq!(there(&scratch), left, "{wanted:?}");
        let found: &[&str] = if left.is_empty() { &["read 2: nothing"] } else { &["read 2: there"; 2] };
        assert_eq!(*says.found.borrow(), found, "{wanted:?}");
    }
}

/// `one` left a link that leads to a file of somebody, and `two` has its output at that place, or in it: the link goes, and nothing
/// is written through it, whether `two` is put back or runs after that, or is `one` itself. A link that leads to a
/// directory goes only where an output comes in its place.
#[test]
fn nothing_is_written_through_a_link_that_a_result_left() {
    for (case, link, two, had, does) in [
        ("it has a file there", "../keep/k", "out/l", true, "restored"),
        ("it has a directory there", "../keep/k", "out/l/: x y", true, "restored"),
        ("it has a file there, and the link leads to a directory", "../keep", "out/l", true, "restored"),
        ("it has a directory there, and the link leads to one", "../keep", "out/l/: x y", true, "restored"),
        ("it has a file there, and the link leads nowhere", "../keep/gone", "out/l", true, "restored"),
        ("it has a file there by another path", "../keep/k", "way/l", true, "restored"),
        ("it has no result yet", "../keep/k", "out/l", false, "ran"),
    ] {
        for [one, other] in [["a", "b"], ["b", "a"]] {
            let scratch = Scratch::new();
            fs::create_dir_all(scratch.path("out")).unwrap();
            symlink("out", scratch.path("way")).unwrap();
            ["k", "gone"].iter().for_each(|name| scratch.write(&format!("keep/{name}"), "somebody's"));
            // A unit without a result that waits for nobody starts before anything is put back.
            let needs = (!had).then_some((other, one)).into_iter().collect();
            let says = Says { needs, ..Says::new(&scratch) };
            let drive = |of_one: &str, of_other: &str| says.drive(&[(one, of_one), (other, of_other)], &[]);
            if had {
                drive("far/1", two);
                let at = scratch.path("out/l");
                if at.is_dir() { fs::remove_dir_all(at) } else { fs::remove_file(at) }.unwrap();
            }
            drive(&format!("out/l -> {link}"), "far/2");
            let _ = fs::remove_file(scratch.path("far/1"));
            if !had {
                drive("far/1", "far/2");
                fs::remove_file(scratch.path("far/1")).unwrap();
            }
            fs::remove_file(scratch.path("keep/gone")).unwrap();
            told();
            let ends = drive("far/1", two);
            assert_eq!([&ends[one], &ends[other]].map(word), ["restored", does], "{case}");
            assert_eq!(
                (tree(&scratch.path("keep")), scratch.read("keep/k")),
                (vec!["k".to_owned()], "somebody's".to_owned())
            );
            assert!(!scratch.path("out/l").is_symlink(), "{case}, {one}");
            assert_eq!(told(), [""; 0], "{case}, {one}");
            assert_eq!(words(&drive("far/1", two)), "a kept, b kept", "{case}, {one}");
        }
    }
    let scratch = Scratch::new();
    scratch.write("keep/k", "somebody's");
    let says = Says::new(&scratch);
    says.drive(&[("one", "out/l")], &[]);
    fs::remove_file(scratch.path("out/l")).unwrap();
    says.drive(&[("one", "out/l -> ../keep/k")], &[]);
    assert_eq!(words(&says.drive(&[("one", "out/l")], &[])), "one restored", "its own link");
    assert_eq!((scratch.read("out/l"), scratch.read("keep/k")), ("the same".to_owned(), "somebody's".to_owned()));
}

/// `one` and `two` each had a link once that leads to a file of somebody. The run that puts `one` back does not come to `two`, and
/// the link goes all the same: else `three`, which has a file there and runs later, would write through it.
#[test]
fn a_link_goes_though_a_unit_had_it_to_which_the_run_does_not_come() {
    let link = "out/l -> ../keep/k";
    for of_two in [link, "way/l -> ../keep/k"] {
        let scratch = Scratch::new();
        scratch.write("out/own", "somebody's");
        symlink("out", scratch.path("way")).unwrap();
        scratch.write("keep/k", "somebody's");
        let says = Says::new(&scratch);
        says.drive(&[("one", link), ("two", "far/2")], &[]);
        says.drive(&[("one", "far/1"), ("two", of_two)], &[]);
        fs::remove_file(scratch.path("far/1")).unwrap();
        told();
        let now = [("one", "far/1"), ("two", "far/2"), ("three", "out/l")];
        let restored = words(&says.drive(&now, &["one"]));
        let ends = words(&says.drive(&now, &[]));
        assert_eq!(scratch.read("keep/k"), "somebody's", "{of_two}");
        assert_eq!((&*restored, &*ends), ("one restored", "one kept, three ran, two kept"), "{of_two}");
        assert_eq!((told(), scratch.read("out/l")), (vec![], "the same".to_owned()), "{of_two}");
    }

    // What `two` has now it gets back.
    let scratch = Scratch::new();
    fs::create_dir_all(scratch.path("out")).unwrap();
    scratch.write("keep/k", "somebody's");
    let says = Says::new(&scratch);
    says.drive(&[("one", link), ("two", "far/2")], &[]);
    let now = [("one", "far/1"), ("two", link)];
    says.drive(&now, &[]);
    fs::remove_file(scratch.path("far/1")).unwrap();
    assert_eq!(words(&says.drive(&now, &["one"])), "one restored");
    let ends = [(); 2].map(|()| words(&says.drive(&now, &[])));
    assert_eq!(ends, ["one kept, two restored", "one kept, two kept"]);
    assert_eq!(scratch.read("out/l"), "somebody's");
    // But not in each run: the files of a unit that is gone are asked for each time.
    let went = says.with(&now, |engine| engine.clear_gone(&["one".to_owned()].into()).unwrap());
    assert_eq!((went, scratch.path("out/l").is_symlink()), (1, true));
}

/// The link that `one` left leads to a file, and one that `two` has leads to that link. It stays, or that of `two` would lead nowhere.
#[test]
fn a_link_stays_to_which_a_link_of_a_unit_leads() {
    let scratch = Scratch::new();
    fs::create_dir_all(scratch.path("out")).unwrap();
    scratch.write("keep/k", "somebody's");
    let says = Says { needs: [("one", "two")].into(), ..Says::new(&scratch) };
    says.drive(&[("one", "out/l -> ../keep/k"), ("two", "far/2")], &[]);
    let now = [("one", "far/1"), ("two", "out/t -> l")];
    says.drive(&now, &[]);
    fs::remove_file(scratch.path("far/1")).unwrap();
    told();
    assert_eq!(words(&says.drive(&now, &[])), "one restored, two kept");
    let line = "out/l, which a result of one left, stays: out/t of two may be the same file by another path";
    assert_eq!((told(), scratch.read("out/t")), (vec![line.to_owned()], "somebody's".to_owned()));
}

/// Another unit had a file there once, with the same text, and has another one now. So what lies there is what this unit left.
#[test]
fn a_file_that_another_unit_made_once_goes() {
    let scratch = Scratch::new();
    drive_two(&scratch, "b c", &[]);
    drive_two(&scratch, "a b", &[]);
    assert_eq!(there(&scratch), ["a", "b"]);
    let ends = drive_two(&scratch, "a c", &[]);
    assert_eq!(["one", "two"].map(|unit| word(&ends[unit])), ["kept", "restored"], "{ends:?}");
    assert_eq!(there(&scratch), ["a", "c"], "{ends:?}");
}

/// The project has no unit `old` any more, and what it left goes. What another unit has at that place stays: it names it by another
/// path, or has the whole directory as its output, or had it in a result from long ago, which can be wanted again.
#[test]
fn what_a_unit_left_that_is_gone_stays_where_another_one_has_it() {
    let later: Vec<String> = (0..=LOOKED_AT).map(|number| format!("out/b {number}")).collect();
    let from_long_ago: Vec<&str> = ["out/a"].into_iter().chain(later.iter().map(String::as_str)).collect();
    for (own, results, stays) in [
        ("way/a", &["out/a"][..], true),
        ("out/a", &["way/a"], true),
        ("real/in/a", &["linked/a"], true),
        ("linked/a", &["real/in/a"], true),
        ("out/a", &["out"], true),
        ("way/a", &["out"], true),
        ("out/sub/a", &["out"], true),
        ("way/sub/a", &["out"], true),
        ("out", &["out/a"], true),
        ("linked/a", &["real"], true),
        ("out/a", &from_long_ago, true),
        ("out/a", &["out/b"], false),
    ] {
        let scratch = Scratch::new();
        for (link, to) in [("way", "out"), ("linked", "real/in")] {
            fs::create_dir_all(scratch.path(to)).unwrap();
            symlink(to, scratch.path(link)).unwrap();
        }
        // `which` says the path and maybe a text. A directory has a file `a` in it, and one deeper.
        let run = |name: &str| {
            let which = scratch.read(name);
            let (path, text) = which.split_once(' ').unwrap_or((&which, "the same"));
            let files = match path {
                "out" => vec!["out/a", "out/sub/a"],
                "real" => vec!["real/in/a", "real/b"],
                _ => vec![path],
            };
            files.into_iter().for_each(|file| scratch.write(file, text));
            with_path(done(name, vec![Asked::Alone(file(name))]), "it", path)
        };
        for which in results {
            scratch.write("make", which);
            drive_units(&scratch, vec![unit("make")], run, &[]);
        }
        scratch.write("old", own);
        drive_units(&scratch, vec![unit("old")], run, &[]);

        let mut plugin = Closures::new(vec![unit("make")], |_, asked| yes(asked), run);
        plugin.root = Some(scratch.path(""));
        let world = World::new(scratch.path(""));
        let mut engine = Engine::new(world, scratch.store(), Some(&mut plugin), Maker::default()).unwrap();
        let went = engine.clear_gone(&["old".to_owned()].into()).unwrap();
        let case = format!("{own} of the one that is gone, and {} and {} more", results[0], results.len() - 1);
        assert_eq!((went, scratch.path(own).exists()), (usize::from(!stays), stays), "{case}");
    }
}

/// Two units have one place as their output, by one path or by two that lead there. Each writes its own text. Both ways the engine
/// says the same of each run: that the place is an output of the other one too, wherever it knows of both.
#[test]
fn two_units_have_no_place_together_by_whichever_path() {
    let told = |link: Option<(&str, &str)>, paths: [&str; 2]| {
        let scratch = Scratch::new();
        if let Some((link, to)) = link {
            fs::create_dir_all(scratch.path(to)).unwrap();
            symlink(to, scratch.path(link)).unwrap();
        }
        let mut told = Vec::new();
        let steps: [(&str, bool, &[&str]); 7] = [
            ("both run", false, &[]),
            ("nothing changed", false, &[]),
            ("the file is gone", true, &[]),
            ("one alone", false, &["one"]),
            ("two alone", false, &["two"]),
            ("one alone, and the file is gone", true, &["one"]),
            ("both again", false, &[]),
        ];
        for (step, is_gone, wanted) in steps {
            if is_gone {
                fs::remove_file(scratch.path(paths[0])).unwrap();
            }
            let run = |name: &str| {
                let own = paths[usize::from(name == "two")];
                scratch.write(own, name);
                with_path(done(name, Vec::new()), "it", own)
            };
            let ends = drive_units(&scratch, vec![unit("one"), unit("two")], run, wanted);
            let ends: Vec<String> = ends.iter().map(|(unit, end)| format!("{unit} {}", word(end))).collect();
            told.push(format!("{step}: {}, there {}", ends.join(", "), scratch.read(paths[0])));
        }
        told
    };
    let by_one_path = told(None, ["out/a", "out/a"]);
    for (link, paths) in [(("way", "out"), ["way/a", "out/a"]), (("out", "real/out"), ["real/out/a", "out/a"])] {
        assert_eq!(told(Some(link), paths), by_one_path, "{paths:?}");
    }
}

/// A unit ran and left a file in this run. Then another one wrote what the first one reads, and an earlier result of the first one
/// is the right one again. The file goes, though the run began before there was a result that had it.
#[test]
fn what_a_unit_left_earlier_in_the_same_run_goes() {
    let scratch = Scratch::new();
    let says = Says::new(&scratch);
    says.drive(&[("one", "out/a"), ("other", "out/o")], &[]);
    fs::remove_file(scratch.path("out/a")).unwrap();
    let ends = says.drive(&[("one", "out/b"), ("other", "says/one = out/a")], &[]);
    assert_eq!(
        (words(&ends).as_str(), names(&scratch.path("out")).join(" ")),
        ("one restored, other ran", "a o".to_owned())
    );
}

/// An output that was a file is a short text in the newest result. That one has the file nowhere, so it goes, though the newest
/// result itself left nothing that the older one does not have.
#[test]
fn a_file_goes_where_the_newest_result_has_a_text() {
    let scratch = Scratch::new();
    let says = Says::new(&scratch);
    says.drive(&[("one", "out/x, out/a")], &[]);
    says.drive(&[("one", "out/x, a text")], &[]);
    fs::remove_file(scratch.path("out/x")).unwrap();
    let ends = says.drive(&[("one", "out/x, a text")], &[]);
    assert_eq!((words(&ends).as_str(), names(&scratch.path("out"))), ("one restored", vec!["x".to_owned()]));
}

/// Each file and each link in this directory, however deep, with what is in it.
fn all_in(dir: &Path) -> BTreeMap<String, String> {
    let of = |name: &String| match dir.join(name) {
        at if at.is_symlink() => format!("-> {}", fs::read_link(at).unwrap().display()),
        at => fs::read_to_string(at).unwrap(),
    };
    tree(dir).into_iter().map(|name| (name.clone(), of(&name))).collect()
}

/// Makes the clock of this store go ahead: each link that is there by now is older than all runs from now on.
fn runs_are_later(scratch: &Scratch) {
    drop(scratch.store());
    let now = SystemTime::now().duration_since(SystemTime::UNIX_EPOCH).unwrap().as_millis();
    let later = u64::try_from(now).unwrap() + 1_000_000;
    fs::write(scratch.store_dir().join("last-time"), later.to_le_bytes()).unwrap();
}

/// Takes away what is at this path.
fn remove(at: &Path) {
    if at.is_dir() && !at.is_symlink() { fs::remove_dir_all(at) } else { fs::remove_file(at) }.unwrap();
}

/// Why a unit gets nothing back.
fn why_not(end: &End) -> String {
    let End::Unplaced(why) = end else { panic!("{end:?}") };
    why.to_string()
}

#[test]
fn nothing_is_put_back_through_a_link_that_a_result_left() {
    for (case, link, left, file) in [
        ("above it", "out/d -> ../keep", "out/d", "out/d/x"),
        ("above it, by another path", "way/d -> ../keep", "way/d", "out/d/x"),
        ("above it, which has another path", "out/d -> ../keep", "out/d", "way/d/x"),
        ("above a whole directory", "out/d -> ../keep", "out/d", "out/d/in/: x"),
        ("behind a link that somebody made", "out/d -> ../keep", "out/d", "by/x"),
        ("in a whole directory", "out/d/: l>../../keep y", "out/d/l", "out/d/l/x"),
    ] {
        for how in ["kept", "restored", "ran", "not asked", "its own"] {
            for ([one, two], is_theirs) in [(["a", "b"], true), (["b", "a"], true), (["a", "b"], false)] {
                let case = format!("{case}, its unit is {how}, {one} left it, somebody has files: {is_theirs}");
                let scratch = Scratch::new();
                ["out/d", "keep"].iter().for_each(|dir| fs::create_dir_all(scratch.path(dir)).unwrap());
                symlink("out", scratch.path("way")).unwrap();
                symlink("out/d", scratch.path("by")).unwrap();
                if is_theirs {
                    let write = |name: &str| scratch.write(&format!("keep/{name}"), "somebody's");
                    ["x", "in/x", "in/mine"].into_iter().for_each(write);
                }
                let before = all_in(&scratch.path("keep"));
                let says = Says::new(&scratch);
                let is_own = how == "its own";
                let both = |of_one: &str, of_two: &str| match is_own {
                    true => says.drive(&[(two, if of_two == "far/2" { of_one } else { of_two })], &[]),
                    false => says.drive(&[(one, of_one), (two, of_two)], &[]),
                };
                both("far/1", file);
                remove(&scratch.path("out/d"));
                both(link, "far/2");
                match how {
                    "its own" => {}
                    "restored" => fs::remove_file(scratch.path("far/1")).unwrap(),
                    _ => drop(both("far/1", "far/2")),
                }
                let mut now = vec![(one, if how == "ran" { "far/9" } else { "far/1" }), (two, file)];
                if is_own {
                    now.remove(0);
                }
                // Nor is the directory at its end made writable.
                let is_file = is_theirs && !file.contains("/: ");
                let at_end = ["keep", "keep/in"].map(|dir| scratch.path(dir)).into_iter().filter(|_| is_file);
                let at_end: Vec<_> = at_end.collect();
                let make = |mode| {
                    at_end.iter().for_each(|dir| fs::set_permissions(dir, fs::Permissions::from_mode(mode)).unwrap());
                };
                make(0o555);
                let foreseen = says.status(&now);
                let ends = says.drive(&now, if how == "not asked" { std::slice::from_ref(&two) } else { &[] });
                for dir in &at_end {
                    let mode = fs::metadata(dir).unwrap().permissions().mode() & 0o777;
                    assert_eq!(mode, 0o555, "{case}: {mode:o}");
                }
                make(0o755);
                // The one that left it is decided after the other one, and what lies there says that it has the link. So what somebody has
                // at its end stays, and that is all.
                let is_open = how == "restored";
                if is_theirs || !is_open {
                    assert!(matches!(foreseen[two], Now::Unplaced(_)), "{case}: {:?}", foreseen[two]);
                    let (why, by) = (why_not(&ends[two]), if is_own { two } else { one });
                    let is_left =
                        ["this link leads to ", "/keep, and", &format!("a result of {by} left it as {left}, and")];
                    let is_his = ["the link ", " leads there, to ", "no result had what is there now"];
                    let says = |parts: &[&str]| parts.iter().all(|part| why.contains(part));
                    assert!(says(&is_left) || is_open && says(&is_his), "{case}: {why}");
                    assert_eq!(all_in(&scratch.path("keep")), before, "{case}");
                }
                let before = all_in(&scratch.path("keep"));
                // Whoever deletes the link gets the output back.
                remove(&scratch.path("out/d"));
                fs::create_dir_all(scratch.path("out/d")).unwrap();
                assert_eq!(word(&says.drive(&now, &[two])[two]), "restored", "{case}");
                assert_eq!(all_in(&scratch.path("keep")), before, "{case}");
            }
        }
    }
}

#[test]
fn an_output_is_put_back_through_a_link_that_somebody_made_as_without_one() {
    for (link, to, first, file, at) in [
        ("out", "big", "", "out/d/x", "big/d/x"),
        ("out/d", "../big", "", "out/d/x", "big/x"),
        ("out", "big", "", "out/d/: x y", "big/d/x"),
        // A unit names the link itself first: the record has it as an output, and nobody made it.
        ("out", "big", "out as it is", "out/d/x", "big/d/x"),
    ] {
        for is_old in [true, false].into_iter().take(if first.is_empty() { 2 } else { 1 }) {
            let case = format!("{link} -> {to}, {first}, {file}, the link is older than the run: {is_old}");
            let scratch = Scratch::new();
            scratch.write("big/mine", "somebody's");
            fs::create_dir_all(scratch.path(link).parent().unwrap()).unwrap();
            symlink(to, scratch.path(link)).unwrap();
            if is_old {
                runs_are_later(&scratch);
            }
            let says = Says::new(&scratch);
            let drive = |file: &str| words(&says.drive(&[("one", file)], &[]));
            if !first.is_empty() {
                assert_eq!(drive(first), "one ran", "{case}");
            }
            told();
            assert_eq!([drive(file), drive(file)], ["one ran", "one kept"], "{case}");
            // It is gone, as after somebody took it away.
            fs::remove_file(scratch.path(at)).unwrap();
            assert!(matches!(says.status(&[("one", file)])["one"], Now::Restores(..)), "{case}");
            assert_eq!([drive(file), drive(file)], ["one restored", "one kept"], "{case}");
            assert_eq!(scratch.read(at), "the same", "{case}");
            // It is what an older result of the unit had there.
            if file == "out/d/x" {
                assert_eq!(drive("out/d/x = older"), "one ran", "{case}");
                assert_eq!((drive(file).as_str(), scratch.read(at).as_str()), ("one restored", "the same"), "{case}");
            }
            // It is half a file, as after a run that somebody killed, or one that somebody changed.
            scratch.write(at, "the sa");
            let ends = says.drive(&[("one", file)], &[]);
            if is_old {
                assert_eq!((words(&ends).as_str(), scratch.read(at).as_str()), ("one restored", "the same"), "{case}");
            } else {
                let why = why_not(&ends["one"]);
                let said = format!("the link {link} leads there, to {to}, and no result had what is there now");
                assert!(why.contains(&said) && why.contains(at), "{case}: {why}");
                assert_eq!(scratch.read(at), "the sa", "{case}");
                fs::remove_file(scratch.path(at)).unwrap();
                assert_eq!((drive(file).as_str(), scratch.read(at).as_str()), ("one restored", "the same"), "{case}");
            }
            assert_eq!(
                (scratch.read("big/mine"), scratch.path(link).is_symlink()),
                ("somebody's".into(), true),
                "{case}"
            );
            if first.is_empty() {
                assert_eq!(told(), [""; 0], "{case}");
            }
        }
    }
}

#[test]
fn a_file_of_somebody_at_the_end_of_a_newer_link_stays() {
    for (case, older, file, theirs, stays) in [
        ("a file of his", "", "out/d/x", &[("x", "somebody's")][..], "keep/x: "),
        ("nothing", "", "out/d/x", &[], ""),
        ("what an older result had there", "out/d/x = older", "out/d/x", &[("x", "older")], ""),
        ("what a result had elsewhere", "out/d/y = older", "out/d/x", &[("x", "older")], "keep/x: "),
        ("what a result had by that name elsewhere", "far/x = older", "out/d/x", &[("x", "older")], "keep/x: "),
        ("what an older directory had there", "out/d/: x y", "out/d/x = newer", &[("x", "the same")], ""),
        ("a file beside it", "", "out/d/x", &[("y", "somebody's")], ""),
        ("his file in a directory", "", "out/d/in/: x", &[("in/x", "the same"), ("in/z", "his")], "keep/in/z: "),
        ("a changed file in a directory", "", "out/d/in/: x", &[("in/x", "somebody's")], "keep/in/x: "),
        ("a link of his in a directory", "", "out/d/in/: x", &[("in/l", "-> x")], "keep/in/l: "),
        ("a part of a directory", "", "out/d/in/: x y", &[("in/x", "the same")], ""),
        ("what an older directory had", "out/d/in/: x y z", "out/d/in/: x", &[("in/y", "the same")], ""),
        ("a directory of his where a file was", "", "out/d/x", &[("x/z", "somebody's")], "out/d/x: "),
    ] {
        let scratch = Scratch::new();
        let says = Says::new(&scratch);
        if !older.is_empty() {
            says.drive(&[("one", older)], &[]);
        }
        says.drive(&[("one", file)], &[]);
        fs::remove_dir_all(scratch.path("out/d")).unwrap();
        fs::create_dir_all(scratch.path("keep/in")).unwrap();
        for (name, text) in theirs {
            match text.strip_prefix("-> ") {
                Some(to) => symlink(to, scratch.path(&format!("keep/{name}"))).unwrap(),
                None => scratch.write(&format!("keep/{name}"), text),
            }
        }
        symlink("../keep", scratch.path("out/d")).unwrap();
        let before = all_in(&scratch.path("keep"));
        let foreseen = says.status(&[("one", file)]);
        let ends = says.drive(&[("one", file)], &[]);
        if stays.is_empty() {
            assert_eq!(words(&ends), "one restored", "{case}: {foreseen:?}");
            let now = all_in(&scratch.path("keep"));
            assert!(
                before.iter().filter(|(_, text)| *text == "somebody's").all(|(name, text)| now[name] == *text),
                "{case}"
            );
        } else {
            assert!(matches!(foreseen["one"], Now::Unplaced(_)), "{case}: {foreseen:?}");
            assert!(why_not(&ends["one"]).contains(stays), "{case}: {:?}", ends["one"]);
            assert_eq!(all_in(&scratch.path("keep")), before, "{case}");
        }
    }
}

#[test]
fn a_link_that_a_unit_has_now_leads_on() {
    let scratch = Scratch::new();
    fs::create_dir_all(scratch.path("out/v5")).unwrap();
    // By this path nobody says that both units have one place.
    symlink("out/cur", scratch.path("by")).unwrap();
    let says = Says { needs: [("b", "a")].into(), ..Says::new(&scratch) };
    let drive = || word(&says.drive(&[("a", "out/cur -> v5"), ("b", "by/x")], &[])["b"]);
    assert_eq!([drive(), drive()], ["ran", "kept"]);
    let (link, file) = (scratch.path("out/cur"), scratch.path("out/v5/x"));
    fs::remove_file(&file).unwrap();
    assert_eq!([drive(), drive()], ["restored", "kept"]);
    [&link, &file].into_iter().for_each(|at| fs::remove_file(at).unwrap());
    assert_eq!([drive(), drive()], ["restored", "kept"]);
    // What somebody has at its end stays all the same.
    fs::write(&file, "somebody's").unwrap();
    assert_eq!((drive(), scratch.read("out/v5/x").as_str()), ("failed", "somebody's"));
    // So it is where the link comes back just before what is below it.
    let scratch = Scratch::new();
    fs::create_dir_all(scratch.path("keep")).unwrap();
    let says = Says::new(&scratch);
    let drive = || word(&says.drive(&[("one", "out/t/: l>../../keep y, out/t/l/x")], &[])["one"]);
    assert_eq!([drive(), drive()], ["ran", "kept"]);
    let gone = || [scratch.path("out/t"), scratch.path("keep/x")].map(|at| remove(&at));
    gone();
    assert_eq!([drive(), drive()], ["restored", "kept"]);
    gone();
    scratch.write("keep/x", "somebody's");
    assert_eq!((drive(), scratch.read("keep/x").as_str()), ("failed", "somebody's"));
}

/// A copy has only new links, so nobody can say of one that it was there before a run.
#[test]
fn a_copied_project_goes_on_and_stops_only_where_something_would_be_lost() {
    let copy = |of: &Scratch| {
        let to = Scratch::new();
        let did = Command::new("cp").arg("-a").arg(of.path("../.")).arg(to.path("..")).status();
        assert!(did.unwrap().success());
        to
    };
    let drive = |scratch: &Scratch, files: &[(&'static str, String)]| {
        let files: Vec<(&str, &str)> = files.iter().map(|(unit, file)| (*unit, file.as_str())).collect();
        Says::new(scratch).drive(&files, &[])
    };
    let count = |ends: &BTreeMap<String, End>| {
        ["kept", "restored", "ran", "failed"].map(|is| ends.values().filter(|end| word(end) == is).count())
    };
    let first = Scratch::new();
    fs::create_dir_all(first.path("../disk/out")).unwrap();
    symlink("../disk/out", first.path("out")).unwrap();
    let files = |text: &str| ["u0", "u1", "u2", "u3", "u4", "u5"].map(|unit| (unit, format!("out/{unit}/x = {text}")));
    assert_eq!(count(&drive(&first, &files("one"))), [0, 0, 6, 0]);
    assert_eq!(count(&drive(&first, &files("two"))), [0, 0, 6, 0]);
    let second = copy(&first);
    assert_eq!(count(&drive(&second, &files("two"))), [6, 0, 0, 0]);
    // What is there is what an older result had, so all come back.
    assert_eq!(count(&drive(&second, &files("one"))), [0, 6, 0, 0]);
    // One is gone, and somebody changed one.
    fs::remove_file(second.path("out/u0/x")).unwrap();
    second.write("out/u1/x", "somebody's");
    assert_eq!(count(&drive(&second, &files("one"))), [4, 1, 0, 1]);
    assert_eq!((second.read("out/u0/x"), second.read("out/u1/x")), ("one".to_owned(), "somebody's".to_owned()));
    // A link that a unit left stops only the unit below it, in the copy too.
    let first = Scratch::new();
    first.write("keep/x", "somebody's");
    let said = |of_a: &str, of_b: &str| {
        let others = files("one").into_iter().skip(2);
        others.chain([("a", of_a.to_owned()), ("b", of_b.to_owned())]).collect::<Vec<_>>()
    };
    drive(&first, &said("far/1", "far/d/x"));
    fs::remove_dir_all(first.path("far/d")).unwrap();
    drive(&first, &said("far/d -> ../keep", "far/2"));
    fs::remove_dir_all(first.path("out")).unwrap();
    let second = copy(&first);
    for one in [&first, &second] {
        assert_eq!(count(&drive(one, &said("far/1", "far/d/x"))), [1, 4, 0, 1]);
        assert_eq!(all_in(&one.path("keep")), BTreeMap::from([("x".to_owned(), "somebody's".to_owned())]));
    }
}

/// Two versions of the plug-in take turns on one store, in every order: `one` writes `out/b` or elsewhere, and a run comes to all units, to
/// the reader alone, or to it and a unit beside it. While `out/b` is there and the last run of `one`, by whichever version, wrote elsewhere,
/// the reader of `out/b` is never kept.
#[test]
fn no_unit_is_kept_with_what_was_left_whatever_two_versions_did_before() {
    let mut steps: Vec<(&str, &str, &[&str])> = Vec::new();
    for version in ["1", "2"] {
        for place in ["out/b", "far/1"] {
            steps.extend([[].as_slice(), &["read"], &["read", "two"]].map(|wanted| (version, place, wanted)));
        }
    }
    let count = steps.len();
    let one_order = |no: usize| {
        let scratch = Scratch::new();
        let mut says = Says::new(&scratch);
        let (mut has, mut left, mut kept) = ("", 0, 0);
        let mut went = vec![("1", "out/b", [].as_slice())];
        went.extend([no / count / count, no / count % count, no % count].map(|step| steps[step]));
        for (at, (version, place, wanted)) in went.iter().enumerate() {
            says.version = version;
            let units = [("one", *place), ("two", "far/2"), ("read", "read 1 reads out/b")];
            let ends = says.drive(&units, wanted);
            if wanted.is_empty() {
                has = place;
            }
            let is_left = has != "out/b" && scratch.path("out/b").exists();
            let ran = word(&ends["read"]) == "ran";
            assert!(ran || !is_left, "{:?}: {ends:?}", &went[..=at]);
            (left, kept) = (left + usize::from(is_left), kept + usize::from(!ran));
        }
        (left, kept)
    };
    let part =
        |first: usize| (first..count.pow(3)).step_by(8).map(one_order).fold((0, 0), |a, b| (a.0 + b.0, a.1 + b.1));
    let found: Vec<(usize, usize)> = std::thread::scope(|scope| {
        let parts: Vec<_> = (0..8).map(|first| scope.spawn(move || part(first))).collect();
        parts.into_iter().map(|part| part.join().unwrap()).collect()
    });
    let (left, kept) = found.iter().fold((0, 0), |a, b| (a.0 + b.0, a.1 + b.1));
    assert!(left > 1000 && kept > 1000, "{left} times it was left, {kept} times the reader was kept");
}

/// Asks for the reader of `out/b` beside each of these stores, by each of two versions. `one` has `out/a` alone, and it left `out/b`.
fn runs_beside_each(project: &Path, stores: &[PathBuf], case: &str) {
    for store in stores {
        for asker in ["1", "2"] {
            let trial = Scratch::new();
            copy(project, &trial.store_dir().with_file_name("project"));
            copy(store, &trial.store_dir());
            let mut says = Says::new(&trial);
            says.version = asker;
            let ends = says.drive(&[("one", "out/a"), ("read", "read 1 reads out/b")], &["read"]);
            assert_eq!(word(&ends["read"]), "ran", "{case}, {} for {asker}", store.display());
        }
    }
}

/// Runs of `one` by these versions with these outputs, and then of the reader of `out/b` by both versions, while `one` has `out/a`
/// alone and `out/b` is there. Gives the project and the store.
fn left_beside(scratch: &Scratch, runs: &[(&'static str, String)]) -> (PathBuf, PathBuf) {
    let mut says = Says::new(scratch);
    let read = ("read", "read 1 reads out/b");
    for (version, place) in runs {
        says.version = version;
        says.drive(&[("one", place.as_str()), read], &["one"]);
    }
    scratch.write("out/a", "the same");
    scratch.write("out/b", "the same");
    for version in ["1", "2"] {
        says.version = version;
        assert_eq!(word(&says.drive(&[("one", "out/a"), read], &["read"])["read"]), "ran");
    }
    let beside = |name: &str| scratch.store_dir().with_file_name(name);
    copy(&beside("project"), &beside("then"));
    copy(&scratch.store_dir(), &beside("whole"));
    (beside("then"), beside("whole"))
}

/// Says that these files of records were used last so many days ago.
fn used_days_ago(store: &Path, files: &[String], days: u64) {
    let then = SystemTime::now() - Duration::from_secs(days * 24 * 60 * 60);
    for name in files {
        let file = fs::File::options().append(true).open(store.join("records").join(name)).unwrap();
        file.set_modified(then).unwrap();
    }
}

fn files_of(store: &Path, unit: &str) -> Vec<String> {
    let store = Store::open(store).unwrap();
    let of = |record: &std::rc::Rc<incremental::store::Record>| record.id.split(':').next().unwrap().to_owned();
    store.records(unit).iter().chain(store.older(unit)).map(of).collect()
}

/// Nobody used the store for long, so all results go, one file after the other, and a collection can be stopped in between. The first
/// one to go says alone that `one` does not have `out/b`, which was left in this project. The results of the reader go last, and it
/// is not kept in any state on the way: not where one of the two results of `one` may miss something, and not where they are of two
/// versions.
#[cfg(target_os = "linux")]
#[test]
fn what_a_unit_has_does_not_go_by_which_result_went_first() {
    for version in ["1", "2"] {
        for (without, with_it) in [("", ""), ("", ", may miss something"), (", may miss something", "")] {
            let scratch = Scratch::new();
            let runs = [("1", format!("out/a{without}")), (version, format!("out/a, out/b{with_it}"))];
            let (project, whole) = left_beside(&scratch, &runs);
            let store = scratch.store_dir();
            used_days_ago(&store, &names(&store.join("records")), 40);
            let mut states = states_of_a_collection(&store, &store.with_file_name("states"));
            assert!(names(&store.join("records")).is_empty() && states.len() > 3, "all go, one after the other");
            states.push(whole);
            runs_beside_each(&project, &states, &format!("{version}{without}{with_it}"));
        }
    }
}

/// Nobody used `one` for long, and somebody used its reader. Then all results of `one` go, and what they had stays: `one` left `out/b`.
/// Where all its results have the same files, they go too.
#[test]
fn what_a_unit_left_is_known_after_it_went_by_its_age() {
    let age = Duration::from_secs(30 * 24 * 60 * 60);
    let scratch = Scratch::new();
    let (project, _) = left_beside(&scratch, &["out/a", "out/a, out/b"].map(|place| ("1", place.to_owned())));
    let store = scratch.store_dir();
    used_days_ago(&store, &files_of(&store, "one"), 40);
    scratch.store().collect(age, 16).unwrap();
    assert!(files_of(&store, "one").is_empty() && !files_of(&store, "read").is_empty());
    runs_beside_each(&project, &[store], "used by nobody");

    let scratch = Scratch::new();
    left_beside(&scratch, &["out/a = 1", "out/a"].map(|place| ("1", place.to_owned())));
    let store = scratch.store_dir();
    used_days_ago(&store, &files_of(&store, "one"), 40);
    scratch.store().collect(age, 16).unwrap();
    assert!(files_of(&store, "one").is_empty() && !files_of(&store, "read").is_empty());
}

/// Two results of `one` go together, and what stays of it has another text in `out/a`, with `out/b` and without. The one that goes and has
/// `out/b` would say alone that the unit has it, once the other one is gone. The two are of two versions, and either can go first.
#[cfg(target_os = "linux")]
#[test]
fn of_two_results_that_go_together_neither_says_what_the_unit_has() {
    let scratch = Scratch::new();
    let mut runs = vec![("1", "out/a".to_owned()), ("2", "out/a, out/b".to_owned())];
    for number in 0..LOOKED_AT {
        runs.push(("1", format!("out/a = {number}")));
        runs.push(("2", format!("out/a = {number}, out/b")));
    }
    let (project, whole) = left_beside(&scratch, &runs);
    let store = scratch.store_dir();
    let mut states = states_of_a_collection(&store, &store.with_file_name("states"));
    let stay = names(&store.join("records"));
    assert_eq!(files_of(&store, "one").len(), 2 * LOOKED_AT, "two went");
    let both = states.iter().rfind(|state| names(&state.join("records")).len() == stay.len() + 2).unwrap().clone();
    for name in names(&both.join("records")).iter().filter(|name| !stay.contains(name)) {
        let without = store.with_file_name(format!("without {name}"));
        copy(&both, &without);
        fs::remove_file(without.join("records").join(name)).unwrap();
        states.push(without);
    }
    states.push(whole);
    runs_beside_each(&project, &states, "two versions");
}

/// The newest result of `one` has `out/b`, and only an older one says that `one` can be whole without it. A collection that keeps one result
/// of each unit takes that older one, and what it had stays: whoever looks for the `out/b` that was left beside it is not kept.
#[test]
fn a_collection_leaves_what_says_what_a_unit_has_not() {
    let read = ("read", "read 1 reads out/b");
    let scratch = Scratch::new();
    let says = Says::new(&scratch);
    for place in ["out/a = another", "out/a", "out/a, out/b", "out/a"] {
        says.drive(&[("one", place), read], &[]);
    }
    scratch.write("out/b", "the same");
    let of_one = || scratch.store().records("one").len();
    assert_eq!(of_one(), 3);
    scratch.store().collect(Duration::from_secs(24 * 60 * 60), 1).unwrap();
    assert_eq!(of_one(), 1);
    let ends = says.drive(&[("one", "out/a"), read], &["read"]);
    assert_eq!(word(&ends["read"]), "ran");
}

/// All results of `one` that are among the newest have `out/b`, and one of them is whole beside the file that was left there. An older one
/// than those says that `one` can be whole without it, so whoever looks for it is not kept.
#[test]
fn what_a_unit_has_goes_by_its_older_results_too() {
    let read = ("read", "read 1 reads out/b");
    let scratch = Scratch::new();
    let says = Says::new(&scratch);
    let others = (1..LOOKED_AT).map(|number| format!("out/a = {number}, out/b"));
    for place in ["out/a".to_owned()].into_iter().chain(others).chain(["out/a, out/b", "out/a"].map(str::to_owned)) {
        says.drive(&[("one", &place), read], &[]);
    }
    scratch.write("out/b", "the same");
    let store = scratch.store();
    assert!(store.records("one").iter().all(|record| record.outputs.len() == 2) && store.older("one").len() == 1);
    let ends = says.drive(&[("one", "out/a"), read], &["read"]);
    assert_eq!(word(&ends["read"]), "ran");
}

/// Two versions of the plug-in by turns. The one has `one` write `far/1` alone, the other one also what somebody else reads. As the
/// result of the first comes back, what the other one left goes, and who was decided before that and kept is decided again: no
/// result of this version says that `one` makes anything there.
#[test]
fn who_was_kept_on_what_goes_later_in_the_run_is_decided_again() {
    let own = |scratch: &Scratch| scratch.write("out/d/own", "of a person");
    let readers = [
        ("read 1 reads out/b", "far/1, out/b", "nothing"),
        ("read 1 lists out/d", "far/1, out/d/: x z", "nothing"),
        ("read 1 names out/d", "far/1, out/d/x", "own"),
        ("read 1 guesses out/d", "far/1, out/d/x", "own"),
    ];
    for (reader, left, so) in readers {
        for reader_is_first in [true, false] {
            let scratch = Scratch::new();
            if so == "own" {
                own(&scratch);
            }
            let mut says = Says::new(&scratch);
            let units = |one: &'static str| {
                let mut units = vec![("one", one), ("read", reader)];
                units.rotate_left(usize::from(reader_is_first));
                units
            };
            let turn = |says: &mut Says, version, one, wanted: &[&str]| {
                says.version = version;
                words(&says.drive(&units(one), wanted))
            };
            let first = "far/1 = 2";
            assert_eq!(turn(&mut says, "1", first, &[]), "one ran, read ran", "{reader}");
            assert_eq!(turn(&mut says, "2", left, &[]), "one ran, read ran", "{reader}");
            // It is there still, and nobody asked for `one`.
            turn(&mut says, "1", first, &["read"]);
            assert_ne!(scratch.read("found"), so, "{reader}");
            assert!(turn(&mut says, "1", first, &[]).starts_with("one restored, read "), "{reader}");
            assert_eq!(scratch.read("found"), so, "{reader}, {reader_is_first}");
            assert_eq!(turn(&mut says, "1", first, &[]), "one kept, read kept", "{reader}");
        }
    }
}

/// The same where the reader ran in this run, before that file went. It does not start twice in one run for that, as for any path
/// that nobody declared: the run says so, and the next one starts it.
#[test]
fn who_ran_on_what_goes_later_in_the_run_is_said() {
    let scratch = Scratch::new();
    let mut says = Says::new(&scratch);
    let read = ("read", "read 1 reads out/b");
    let mut turn = |version, one: &str| {
        says.version = version;
        told();
        (words(&says.drive(&[("one", one), read], &[])), scratch.read("found"), told().join("\n"))
    };
    turn("1", "far/1 = 2");
    turn("2", "far/1, out/b");
    let (ends, found, lines) = turn("1", "far/1 = 2");
    assert_eq!((&*ends, &*found), ("one restored, read ran", "there"));
    assert!(lines.contains("read: out/b changed after it had run"), "{lines}");
    let (ends, found, lines) = turn("1", "far/1 = 2");
    assert_eq!((&*ends, &*found), ("one kept, read ran", "nothing"));
    assert!(!lines.contains("out/b"), "{lines}");
    assert_eq!(turn("1", "far/1 = 2").0, "one kept, read kept");
}

/// Two units that both had read what the other one left, and both come back: what each left goes from under the other. The run ends,
/// each starts once more at most, and each says what is so.
#[test]
fn two_that_take_away_what_the_other_read_come_to_an_end() {
    let scratch = Scratch::new();
    let mut says = Says::new(&scratch);
    let mut turn = |version, read: &str, look: &str| {
        says.version = version;
        let ran = says.found.borrow().len();
        let ends = words(&says.drive(&[("read", read), ("look", look)], &[]));
        (ends, [scratch.read("found"), scratch.read("found.beside")], says.found.borrow().len() - ran)
    };
    let first = ("far/r = 2, read 1 reads out/l", "far/l = 2, look 1 reads out/r");
    let second = ("far/r, out/r, read 2 reads out/l", "far/l, out/l, look 2 reads out/r");
    turn("1", first.0, first.1);
    turn("2", second.0, second.1);
    // Each has a result of this version now that says "there" of what the other one left.
    turn("1", first.0, first.1);
    turn("2", second.0, second.1);
    let mut last = None;
    for _ in 0..3 {
        let (ends, found, ran) = turn("1", first.0, first.1);
        assert!(ran <= 4, "{ends}: {ran} starts");
        last = Some((ends, found));
    }
    let nothing = || "nothing".to_owned();
    assert_eq!(last, Some(("look kept, read kept".to_owned(), [nothing(), nothing()])));
}

/// Nobody used `one` for 40 days, and somebody used its reader. A collection takes the results of `one`. Then `one` writes to another
/// place, and the reader of what it left has to run, as without the collection. The file is of its only result, or of the older one of
/// two that have other texts at the same place: that was put back after the newer one was made.
#[test]
fn who_reads_what_an_unused_unit_left_runs_after_a_collection_too() {
    let read = ("read", "read 1 reads out/b");
    let mut wrong = Vec::new();
    for is_collected in [false, true] {
        for texts in [&["out/b"][..], &["out/b", "out/b = 2"], &["out/b", "out/b = 2", "out/b"]] {
            let scratch = Scratch::new();
            let says = Says::new(&scratch);
            // Each in a run of its own, so in a file of records of its own.
            for text in texts {
                says.drive(&[("one", text), read], &["one"]);
                says.drive(&[("one", text), read], &["read"]);
            }
            let store = scratch.store_dir();
            used_days_ago(&store, &files_of(&store, "one"), 40);
            if is_collected {
                scratch.store().collect(Duration::from_secs(30 * 24 * 60 * 60), LOOKED_AT).unwrap();
            }
            let ends = words(&says.drive(&[("one", "far/1"), read], &[]));
            assert!(scratch.path("out/b").exists(), "`one` does not take it away itself");
            if ends != "one ran, read ran" {
                wrong.push(format!("collected: {is_collected}, {texts:?}: {ends}"));
            }
        }
    }
    assert!(wrong.is_empty(), "{wrong:#?}");
}

/// The last result of `one` may miss something, so a collection takes it. The one before stays, with another text at the same place, and
/// is of the same version or of another one, which this engine doesn't take in. It is still known from that one where the result was
/// that went: `one` writes elsewhere now, or it is gone. After the collection nobody knows what the result had there, so the file of
/// one that is gone stays.
#[test]
fn what_a_result_left_is_known_from_whichever_stay() {
    let read = ("read", "read 1 reads out/b");
    let mut wrong = Vec::new();
    for case in 0..8 {
        let (before, is_collected, is_gone) = (if case < 4 { "1" } else { "2" }, case & 2 > 0, case & 1 > 0);
        let scratch = Scratch::new();
        let mut says = Says::new(&scratch);
        for (version, text) in [(before, "out/b = 2"), ("1", "out/b, may miss something")] {
            says.version = version;
            says.drive(&[("one", text), read], &["one"]);
            says.drive(&[("one", text), read], &["read"]);
        }
        if is_collected {
            scratch.store().collect(Duration::from_secs(30 * 24 * 60 * 60), LOOKED_AT).unwrap();
            let store = Store::open(&scratch.store_dir()).unwrap();
            let stay: Vec<_> = store.records("one").iter().map(|record| record.maker.version.as_str()).collect();
            assert_eq!(stay, [before], "the last one went, and the one before stays");
        }
        let all = [("one", "far/1"), read];
        let (now, gone) = if is_gone { (&all[1..], vec!["one".to_owned()]) } else { (&all[..], vec![]) };
        let ends = [0, 1].map(|_| {
            says.with(now, |engine| {
                engine.clear_gone(&gone.iter().cloned().collect()).unwrap();
                words(&drive::drive(engine, &[], 1).unwrap())
            })
        });
        let wanted = match (is_collected, is_gone) {
            (_, false) => (["one ran, read ran", "one kept, read ran"], true),
            (false, true) => (["read ran", "read kept"], false),
            (true, true) => (["read ran", "read ran"], true),
        };
        let found = (ends.each_ref().map(String::as_str), scratch.path("out/b").exists());
        if found != wanted {
            wrong.push(format!("before it version {before}, collected: {is_collected}, gone: {is_gone}: {found:?}"));
        }
    }
    assert!(wrong.is_empty(), "{wrong:#?}");
}

/// A collection takes results, and in each state on the way the store still knows what each of them had: by its record, by what stays of
/// it, or, where there are many with the same places, at least where it had something. `one` had files in many places, and `two` always in
/// the same one.
#[cfg(target_os = "linux")]
#[test]
fn what_a_unit_had_is_known_in_each_state_of_a_collection() {
    let scratch = Scratch::new();
    let mut says = Says::new(&scratch);
    let of_places = |outputs: &BTreeMap<String, Kept>| -> Vec<String> {
        outputs
            .values()
            .map(|kept| if let Kept::Path(path, _) = kept { path.path.clone() } else { unreachable!() })
            .collect()
    };
    let known = |store: &Path, unit: &str| -> Vec<BTreeMap<String, Kept>> {
        let store = Store::open(store).unwrap();
        let records = store.records(unit).iter().chain(store.older(unit)).map(|record| record.outputs.clone());
        records.chain(store.waiting(unit)).collect()
    };
    let (mut all, mut only_by_place) = ([Vec::new(), Vec::new()], [0, 0]);
    for number in 0..150 {
        let places = ["out/a", "out/a, out/b", "out/d/: x", "out/l -> a", "out/b", "far/1"][number * 7 % 6];
        let one = places.replace("out/a", &format!("out/a = {}", number / 6)).replace(": x", &format!(": x{number}"));
        says.version = if number % 5 == 0 { "2" } else { "1" };
        says.drive(&[("one", &one), ("two", &format!("out/two = {number}"))], &[]);
        if number % 6 != 5 {
            continue;
        }
        for (all, unit) in all.iter_mut().zip(["one", "two"]) {
            for outputs in known(&scratch.store_dir(), unit) {
                if !all.contains(&outputs)
                    && !outputs.values().any(|kept| matches!(kept, Kept::Path(_, is) if incremental::world::is_any(is)))
                {
                    all.push(outputs);
                }
            }
        }
        let store = scratch.store_dir();
        let old = names(&store.join("records"));
        used_days_ago(&store, &old, if number % 12 == 5 { 40 } else { 3 });
        let states = if number % 12 == 5 {
            states_of_a_collection(&store, &store.with_file_name("states"))
        } else {
            scratch.store().collect(Duration::from_secs(30 * 24 * 60 * 60), 1).unwrap();
            vec![store]
        };
        assert!(!states.is_empty());
        for (place, state) in states.iter().enumerate() {
            for (no, unit) in ["one", "two"].into_iter().enumerate() {
                let now = known(state, unit);
                for outputs in &all[no] {
                    if now.contains(outputs) {
                        continue;
                    }
                    only_by_place[no] += 1;
                    let is_there = now.iter().any(|now| {
                        let is_any = |kept: &Kept| matches!(kept, Kept::Path(_, is) if incremental::world::is_any(is));
                        now.values().all(is_any) && of_places(now) == of_places(outputs)
                    });
                    assert!(
                        is_there,
                        "{unit} after run {number}, state {place} of {}: {outputs:?} is not in {now:?}",
                        states.len()
                    );
                }
            }
        }
    }
    assert!(all[0].len() > 40 && only_by_place.iter().all(|count| *count > 0), "{} {only_by_place:?}", all[0].len());
    scratch.store().collect(Duration::ZERO, 1).unwrap();
    assert!(
        ["one", "two"].iter().all(|unit| known(&scratch.store_dir(), unit).is_empty()),
        "who empties a store means all of it"
    );
}

/// What stays of results that a collection took does not grow with their number, whatever was in the files.
#[test]
fn what_stays_of_results_does_not_grow_with_their_number() {
    let kinds: [fn(usize) -> String; 4] = [
        |number| format!("out/b = {number}"),
        |number| format!("{} = {number}", ["out/b", "far/1"][number % 2]),
        |number| if number % 2 == 0 { format!("out/d/: x{number}") } else { "out/b".to_owned() },
        |number| if number % 2 == 0 { format!("out/l -> to{number:03}") } else { "out/b".to_owned() },
    ];
    for (kind, text) in kinds.iter().enumerate() {
        let scratch = Scratch::new();
        let says = Says::new(&scratch);
        let mut sizes = Vec::new();
        for number in 0..90 {
            let _ = fs::remove_dir_all(scratch.path("out/d"));
            fs::create_dir_all(scratch.path("out")).unwrap();
            says.drive(&[("one", &text(number))], &[]);
            if number % 10 == 9 {
                scratch.store().collect(Duration::from_secs(30 * 24 * 60 * 60), 1).unwrap();
                sizes.push(fs::metadata(scratch.store_dir().join("left")).unwrap().len());
            }
        }
        // At first it grows, until it has the contents of so many. A number has one digit more later.
        let [.., before, last] = sizes[..] else { unreachable!() };
        assert!(last <= before + 16 && last < 8000, "kind {kind}: {sizes:?}");
    }
}

/// `one` had files with many texts in `out/b`, and of the first ones only the place is known after a collection. A person has a file
/// there now that `one` never made. Nobody can tell that, so it counts as left: its reader runs each time, the line names the file and says
/// what to do, and the file stays. Once the person declares it as an input, the reader is kept.
#[test]
fn a_persons_file_where_a_unit_had_too_many_counts_as_left_until_it_is_an_input() {
    let scratch = Scratch::new();
    let says = Says::new(&scratch);
    let read = ("read", "read 1 reads out/b");
    for number in 0..LOOKED_AT + 2 {
        says.drive(&[("one", &format!("out/b = {number}")), read], &[]);
    }
    says.drive(&[("one", "far/1"), read], &[]);
    fs::remove_file(scratch.path("out/b")).unwrap();
    scratch.write("out/b", "of a person");
    let before = says.drive(&[("one", "far/1"), read], &[]);
    assert_eq!(word(&before["read"]), "ran", "the file is new");
    assert_eq!(words(&says.drive(&[("one", "far/1"), read], &[])), "one kept, read kept", "`one` never made it");
    scratch.store().collect(Duration::from_secs(30 * 24 * 60 * 60), 1).unwrap();
    for _ in 0..2 {
        told();
        let ends = says.drive(&[("one", "far/1"), read], &[]);
        assert_eq!(words(&ends), "one kept, read ran");
        // This is what the line of the run says of it.
        let why = format!("{:?}", ends["read"]);
        let words = [
            "out/b is, where one had a file once, and nobody knows any more whether it is this one",
            "deletes that file or declares it as an input",
        ];
        assert!(words.iter().all(|words| why.contains(words)), "{why}");
        assert_eq!(scratch.read("out/b"), "of a person");
    }
    // Another result of `one` is put back, and this file is not taken away for it.
    says.drive(&[("one", "far/2"), read], &[]);
    fs::remove_file(scratch.path("far/1")).unwrap();
    told();
    assert_eq!(word(&says.drive(&[("one", "far/1"), read], &[])["one"]), "restored");
    let lines = told();
    assert!(lines.iter().any(|line| line.contains("out/b") && line.contains("declare it as an input")), "{lines:?}");
    assert_eq!(scratch.read("out/b"), "of a person");
    let declared = |units: &[(&'static str, &str)]| {
        says.with(units, |engine| {
            engine.has_inputs(&[Below::from("out/b")]);
            words(&drive::drive(engine, &[], 1).unwrap())
        })
    };
    declared(&[("one", "far/1"), read]);
    assert_eq!(declared(&[("one", "far/1"), read]), "one kept, read kept");
}

/// Where what stays of results can't be read, nobody can tell whose a file is. So nothing is decided, and the error says what to do.
#[test]
fn a_store_whose_note_of_what_was_left_is_damaged_is_not_used() {
    let scratch = Scratch::new();
    let says = Says::new(&scratch);
    says.drive(&[("one", "out/b")], &[]);
    let store = scratch.store_dir();
    used_days_ago(&store, &names(&store.join("records")), 40);
    scratch.store().collect(Duration::from_secs(30 * 24 * 60 * 60), LOOKED_AT).unwrap();
    let whole = fs::read(store.join("left")).unwrap();
    let mut other = whole.clone();
    *other.last_mut().unwrap() ^= 1;
    for damaged in [&whole[..whole.len() - 1], &other, b""] {
        fs::write(store.join("left"), damaged).unwrap();
        let error = Store::open(&store).err().expect("it is damaged").to_string();
        assert!(error.contains("left") && error.contains("remove the whole store"), "{error}");
    }
    fs::write(store.join("left"), whole).unwrap();
    assert!(Store::open(&store).unwrap().is_waiting("one"));
}

/// Once a store is empty nobody knows any more that a unit made a file: it counts as somebody's own, and who reads it is kept on it.
/// As long as a result of the unit is there, or what it left, nobody is.
#[test]
fn who_reads_what_was_left_before_its_store_was_emptied_is_kept() {
    for days in [None, Some(30), Some(0)] {
        let scratch = Scratch::new();
        let says = Says::new(&scratch);
        let read = ("read", "read 1 reads out/b");
        assert_eq!(words(&says.drive(&[("one", "out/b"), read], &[])), "one ran, read ran");
        if let Some(days) = days {
            let store = scratch.store_dir();
            used_days_ago(&store, &names(&store.join("records")), 40);
            let gone = scratch.store().collect(Duration::from_secs(days * 24 * 60 * 60), LOOKED_AT).unwrap();
            assert_eq!(gone.records, 2);
        }
        assert_eq!(words(&says.drive(&[("one", "far/1"), read], &[])), "one ran, read ran");
        let is = if days == Some(0) { "kept" } else { "ran" };
        assert_eq!(words(&says.drive(&[("one", "far/1"), read], &[])), format!("one kept, read {is}"), "{days:?}");
        assert!(scratch.path("out/b").exists());
    }
}

/// `one` made `out/b`, by itself or with other bytes on the way, and nobody used it for long. Now it writes elsewhere.
#[cfg(target_os = "linux")]
fn left_and_unused(texts: &[&str]) -> Scratch {
    let (scratch, read) = (Scratch::new(), ("read", "read 1 reads out/b"));
    let says = Says::new(&scratch);
    for text in texts {
        says.drive(&[("one", text), read], &["one"]);
        says.drive(&[("one", text), read], &["read"]);
    }
    let store = scratch.store_dir();
    used_days_ago(&store, &files_of(&store, "one"), 40);
    scratch
}

/// A run decides in the middle of a collection, at each of its steps: a whole run while it is stopped there, or one that has read the
/// store at that step and decides when the collection is over. And the collection waits for no run, nor a run for it.
#[cfg(target_os = "linux")]
#[test]
fn who_decides_in_the_middle_of_a_collection_keeps_no_reader_of_what_goes() {
    let units = [("one", "far/1"), ("read", "read 1 reads out/b")];
    let mut count = 0;
    for texts in [&["out/b"][..], &["out/b", "out/b = 2", "out/b"], &["out/b, far/2", "out/b = 2", "far/1", "out/b"]] {
        for step in 0.. {
            let case = |what: &str| format!("{texts:?}, step {step}, {what}");
            let to_the_step = |scratch: &Scratch| {
                let mut collecting = Collecting::start(&scratch.store_dir());
                let is_there = (0..step).all(|_| collecting.goes_on());
                is_there.then_some(collecting)
            };
            let scratch = left_and_unused(texts);
            let Some(collecting) = to_the_step(&scratch) else { break };
            let says = Says::new(&scratch);
            assert_eq!(word(&says.drive(&units, &[])["read"]), "ran", "{}", case("a whole run"));
            collecting.ends();
            assert_eq!(word(&says.drive(&units, &[])["read"]), "ran", "{}", case("the run after it"));

            let scratch = left_and_unused(texts);
            let mut collecting = to_the_step(&scratch);
            let says = Says::new(&scratch);
            let ends = says.with(&units, |engine| {
                collecting.take().unwrap().ends();
                drive::drive(engine, &[], 1).unwrap()
            });
            assert_eq!(word(&ends["read"]), "ran", "{}", case("read before and decided after"));
            assert_eq!(word(&says.drive(&units, &[])["read"]), "ran", "{}", case("the run after that"));
            count += 1;
        }
    }
    assert!(count > 12, "{count} steps show little");
}

/// A whole collection comes in the middle of a decision: before `one` or its reader is claimed, as the plug-in hears that a result of
/// `one` comes back, which that collection takes, or once it is back, while `look` runs, before the reader is decided.
#[test]
fn a_whole_collection_in_the_middle_of_a_decision_keeps_no_reader_of_what_goes() {
    let read = ("read", "read 1 reads out/b");
    for (place, is_back) in [("one", false), ("read", false), ("one", true), ("look", true), ("put back", true)] {
        for newest in [1, LOOKED_AT] {
            let case = format!("{place}, {is_back}, {newest}");
            let scratch = Scratch::new();
            let mut says = Says::new(&scratch);
            for text in ["far/1", "out/b = 2", "out/b"] {
                says.drive(&[("one", text), read], &["one"]);
                says.drive(&[("one", text), read], &["read"]);
            }
            if is_back {
                fs::remove_file(scratch.path("far/1")).unwrap();
            }
            let store = scratch.store_dir();
            let count = std::cell::Cell::new(0);
            let does = || {
                used_days_ago(&store, &files_of(&store, "one"), 40);
                Store::open(&store).unwrap().collect(Duration::from_secs(30 * 24 * 60 * 60), newest).unwrap();
                assert!(files_of(&store, "one").is_empty(), "{case}");
                count.set(count.get() + 1);
            };
            match place {
                "put back" => says.before_put = Some(("one", &does)),
                "look" => {
                    says.as_it_runs = Some(("look", &does));
                    says.needs.insert("read", "look");
                }
                _ => says.meanwhile = Some((place, &does)),
            }
            let units = [("one", if is_back { "far/1" } else { "far/2" }), ("look", "look 1 lists out/d"), read];
            let first = says.drive(&units, &[]);
            (says.meanwhile, says.before_put, says.as_it_runs) = (None, None, None);
            assert_eq!(count.get(), 1, "{case}: {}", words(&first));
            for (run, ends) in [first, says.drive(&units, &[]), says.drive(&units, &[])].iter().enumerate() {
                // Where `out/b` went with a put-back, the reader says that nothing is there, and may be kept.
                let is_right = !scratch.path("out/b").exists() && scratch.read("found") == "nothing";
                assert!(word(&ends["read"]) == "ran" || is_right, "{case}, run {run}: {}", words(ends));
            }
        }
    }
}

/// One process has the store open and has read it, another one collects, and then the first one decides.
#[test]
fn who_opened_a_store_before_a_collection_knows_what_went() {
    let read = ("read", "read 1 reads out/b");
    for texts in [&["out/b"][..], &["out/b", "out/b = 2", "out/b"]] {
        let scratch = Scratch::new();
        let says = Says::new(&scratch);
        for text in texts {
            says.drive(&[("one", text), read], &["one"]);
            says.drive(&[("one", text), read], &["read"]);
        }
        let store = scratch.store_dir();
        let ends = says.with(&[("one", "far/1"), read], |engine| {
            used_days_ago(&store, &files_of(&store, "one"), 40);
            let mut other = Store::open(&store).unwrap();
            other.collect(Duration::from_secs(30 * 24 * 60 * 60), LOOKED_AT).unwrap();
            assert!(files_of(&store, "one").is_empty());
            words(&drive::drive(engine, &[], 1).unwrap())
        });
        assert_eq!(ends, "one ran, read ran", "{texts:?}");
        assert_eq!(words(&says.drive(&[("one", "far/1"), read], &[])), "one kept, read ran", "{texts:?}");
    }
}

/// A run's end prunes `one` to its newest record ([`Store::prune`]) each time it ran. Then `one` writes to another place, and the file
/// that it left at `out/b` still lies there: whoever reads it runs, as without the prune. The file is of the only result of `one` there,
/// of the newer of two with other texts there, or of the older one, which was put back after the newer one was made.
///
/// And where a person put the text of the older one back by hand after the prune had taken that record: what the record had there
/// stays in `left`, as after a collection that took it (`Store::leave_what_they_had`), so the reader runs, as without the prune.
#[test]
fn who_reads_what_a_unit_left_runs_after_a_prune_too() {
    let read = ("read", "read 1 reads out/b");
    let ends = |texts: &[&'static str], by_hand: bool, is_pruned: bool| {
        let scratch = Scratch::new();
        let says = Says::new(&scratch);
        let prune = || {
            if is_pruned {
                scratch.store().prune(&["one".to_owned()].into(), 1, None, &InUse::new()).unwrap();
            }
        };
        for text in texts {
            says.drive(&[("one", text), read], &["one"]);
            prune();
            says.drive(&[("one", text), read], &["read"]);
        }
        if by_hand {
            scratch.write("out/b", "the same");
        }
        says.drive(&[("one", "far/1"), read], &["one"]);
        prune();
        let ends = words(&says.drive(&[("one", "far/1"), read], &[]));
        assert!(scratch.path("out/b").exists(), "`one` does not take it away itself");
        ends
    };
    let mut wrong = Vec::new();
    let scenes = [(&["out/b"][..], false), (&["out/b", "out/b = 2"], false), (&["out/b", "out/b = 2", "out/b"], false)];
    for (texts, by_hand) in scenes.into_iter().chain([(&["out/b", "out/b = 2"][..], true)]) {
        let (without, with) = (ends(texts, by_hand, false), ends(texts, by_hand, true));
        if with != without {
            wrong.push(format!("{texts:?}, by hand: {by_hand}: without the prune {without}, with it {with}"));
        }
    }
    assert!(wrong.is_empty(), "{wrong:#?}");
    assert_eq!(ends(&["out/b", "out/b = 2"], true, true), "one kept, read ran");
}

/// The seam of a prune: a store that is read where what the records that go had is in `left` and none of them went yet
/// ([`Store::prune_with`]), and the store after the prune, each make whoever reads the file that `one` left at `out/b` run. Were the
/// records taken out first, a store read at the seam would know of the file from neither, and the reader would be kept.
#[test]
fn who_reads_what_a_unit_left_runs_at_each_step_of_a_prune() {
    let read = ("read", "read 1 reads out/b");
    let mut wrong = Vec::new();
    for is_at_the_seam in [true, false] {
        let scratch = Scratch::new();
        let says = Says::new(&scratch);
        for text in ["out/b", "out/b = 2"] {
            says.drive(&[("one", text), read], &["one"]);
            says.drive(&[("one", text), read], &["read"]);
        }
        says.drive(&[("one", "far/1"), read], &["one"]);
        let store = scratch.store_dir();
        let seam = store.with_file_name("store at the seam");
        let of_one = || {
            let store = scratch.store();
            store.records("one").len() + store.older("one").len()
        };
        let before = of_one();
        scratch.store().prune_with(&["one".to_owned()].into(), 1, None, &InUse::new(), |dir| copy(dir, &seam)).unwrap();
        assert!(of_one() < before, "the prune takes the records of `one` with `out/b`");
        if is_at_the_seam {
            fs::remove_dir_all(&store).unwrap();
            fs::rename(&seam, &store).unwrap();
        }
        let ends = words(&says.drive(&[("one", "far/1"), read], &[]));
        assert!(scratch.path("out/b").exists(), "`one` does not take it away itself");
        if ends != "one kept, read ran" {
            wrong.push(format!("at the seam: {is_at_the_seam}: {ends}"));
        }
    }
    assert!(wrong.is_empty(), "{wrong:#?}");
}
