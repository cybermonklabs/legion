//! Where the engine puts a result back, it takes away what other results of the unit left. What it takes away has to be that and
//! nothing else: one place can have two paths, a file can have moved to another unit, and somebody can have left a link where an
//! output was.
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::drive::{self, End};
use incremental::engine::Engine;
use incremental::message::{Asked, Output, Question, Ran, Unit};
use incremental::place::Below;
use incremental::store::{LOOKED_AT, Maker};
use incremental::world::World;
use std::collections::BTreeMap;
use std::fs;
use std::os::unix::fs::{MetadataExt, symlink};
use std::path::Path;

/// One run that asks for these units, or for all where it is none.
fn drive_units(
    scratch: &Scratch,
    units: Vec<Unit>,
    run: impl FnMut(&str) -> Ran,
    wanted: &[&str],
) -> BTreeMap<String, End> {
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

/// Units that say themselves what they make: `path` is a file with one text, the same for each, `path/: a b` a directory with
/// files of that text, and `path -> to` a link. More than one are separated by `, `. `place|path` is in the place of that name.
struct Says<'s> {
    scratch: &'s Scratch,
    version: &'static str,
    places: BTreeMap<String, String>,
    /// What a unit needs. The others need nothing.
    needs: BTreeMap<&'static str, &'static str>,
    /// The units that no list of the project names, but only that of another unit.
    made: Vec<&'static str>,
}

impl<'s> Says<'s> {
    fn new(scratch: &'s Scratch) -> Self {
        Self { scratch, version: "1", places: BTreeMap::new(), needs: BTreeMap::new(), made: Vec::new() }
    }

    /// One run in which the units say this, that asks for these, or for all where it is none.
    fn drive(&self, says: &[(&'static str, &str)], wanted: &[&str]) -> BTreeMap<String, End> {
        let scratch = self.scratch;
        says.iter().for_each(|(name, says)| scratch.write(&format!("says/{name}"), says));
        let of = |name: &&'static str| {
            needs(name, self.needs.get(name).as_slice().iter().map(|need| **need).collect::<Vec<_>>().as_slice())
        };
        let all = says.iter().map(|(name, _)| *name);
        let (made, named): (Vec<_>, Vec<_>) = all.partition(|name| self.made.contains(name));
        let mut units: Vec<Unit> = named.iter().map(of).collect();
        if !made.is_empty() {
            units.push(Unit { makes: true, ..unit("maker") });
        }
        let made = serde_json::json!(made.iter().map(of).collect::<Vec<_>>());
        let run = |name: &str| if name == "maker" { done(name, Vec::new()) } else { self.run(name) };
        let answer = |_: Option<&str>, asked: &Question| match asked {
            Question::Units(Some(_)) => value(made.clone()),
            _ => yes(asked),
        };
        let mut plugin = Closures::new(units, answer, run);
        plugin.root = Some(scratch.path(""));
        plugin.version = self.version;
        plugin.places = self.places.clone();
        let world = World::new(scratch.path(""));
        let mut engine = Engine::new(world, scratch.store(), Some(&mut plugin), Maker::default()).unwrap();
        let wanted: Vec<String> = wanted.iter().map(|one| (*one).to_owned()).collect();
        drive::drive(&mut engine, &wanted, 1).unwrap()
    }

    fn run(&self, name: &str) -> Ran {
        let scratch = self.scratch;
        let mut ran = done(name, vec![Asked::Alone(file(&format!("says/{name}")))]);
        for (number, one) in scratch.read(&format!("says/{name}")).split(", ").enumerate() {
            let (place, one) = one.split_once('|').unwrap_or(("", one));
            let at = |path: &str| self.places.get(place).map_or(path.to_owned(), |place| format!("{place}/{path}"));
            let path = if let Some((path, to)) = one.split_once(" -> ") {
                let _ = fs::remove_file(scratch.path(&at(path)));
                symlink(to, scratch.path(&at(path))).unwrap();
                path
            } else if let Some((dir, files)) = one.split_once("/: ") {
                files.split(' ').for_each(|one| scratch.write(&at(&format!("{dir}/{one}")), "the same"));
                dir
            } else if let Some((path, read)) = one.split_once(" reads ") {
                scratch.write(path, if scratch.path(read).exists() { "there" } else { "nothing" });
                ran.asked.push(Asked::Alone(file(read)));
                path
            } else {
                scratch.write(&at(one), "the same");
                one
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
/// only the other one has by itself goes. A directory of the other one stays, and so does a file of somebody's.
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
            let stays = |one: &&str| own(one) || !is_all_gone && has_in_dir(before, one, true);
            let there: Vec<&str> = IN_DIR.into_iter().filter(stays).collect();
            let run = || (drive_dir(&scratch, now, "2"), scratch.read("copied"), in_dir(&scratch));
            let is_there = |ends| (ends, format!("{}, 2", there.join(" ")), there.clone());
            let runs = [run(), run()];
            let case = format!("{before:?}, then {now:?}, all gone: {is_all_gone}");
            assert_eq!(runs, [is_there(["restored", "ran"]), is_there(["kept", "kept"])], "{case}");
            assert_eq!(scratch.path("out/d/mine").exists(), has_mine, "{case}");
        }
    }
}

/// A link leads deeper into the directory than to where that lies: nothing above the older path is that directory. And two
/// places of different names can be one directory. What the unit has stays, for whoever reads it then.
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
    ] {
        let scratch = Scratch::new();
        let dir = scratch.path(link).parent().unwrap().to_owned();
        fs::create_dir_all(&dir).unwrap();
        fs::create_dir_all(dir.join(to)).unwrap();
        symlink(to, scratch.path(link)).unwrap();
        let says = Says { places: places.clone().into(), needs: [("read", "make")].into(), ..Says::new(&scratch) };
        // `read` has another output in the run after the loss, so it runs there.
        let drive = |make: &str, read: &str| {
            let ends = says.drive(&[("make", make), ("read", &format!("{read} reads {own}"))], &[]);
            (words(&ends), scratch.read(read), scratch.path(own).exists())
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

/// One earlier result named the file that it left by one path, and the next one by another. It goes once, and that nothing is at
/// the second path then is no fault.
#[test]
fn a_file_that_was_left_by_two_names_goes_once() {
    let scratch = Scratch::new();
    fs::create_dir_all(scratch.path("out")).unwrap();
    symlink("out", scratch.path("way")).unwrap();
    let says = Says { needs: [("read", "make")].into(), ..Says::new(&scratch) };
    let drive = |make: &str| says.drive(&[("make", make), ("read", "read")], &[]);
    for one in ["out/b", "way/b", "out/a"] {
        drive(one);
    }
    fs::remove_file(scratch.path("out/a")).unwrap();
    assert_eq!(
        (words(&drive("out/a")), there(&scratch)),
        ("make restored, read kept".to_owned(), vec!["a".to_owned()])
    );

    // The same for a unit that the project does not have any more.
    for old in ["out/c", "way/c"] {
        says.drive(&[("old", old)], &[]);
    }
    let mut plugin = Closures::new(Vec::new(), |_, asked| yes(asked), |name| done(name, Vec::new()));
    let mut engine = scratch.engine(&mut plugin);
    assert_eq!(engine.clear_gone(&["old".to_owned()].into()).unwrap(), 1);
    assert_eq!(there(&scratch), ["a"]);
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

/// `list` has the link `way` as its output, by which `two` names its file. The link is gone as the run begins and comes back in
/// it. The file is `two`'s all the same.
#[test]
fn the_file_of_another_unit_stays_where_the_link_to_it_comes_back_in_the_same_run() {
    let scratch = Scratch::new();
    fs::create_dir_all(scratch.path("out")).unwrap();
    let says = Says { needs: [("two", "list"), ("one", "list")].into(), ..Says::new(&scratch) };
    says.drive(&[("list", "way -> out"), ("one", "out/b"), ("two", "out/c")], &[]);
    let now = [("list", "way -> out"), ("one", "out/a"), ("two", "way/b")];
    says.drive(&now, &[]);
    ["way", "out/a"].iter().for_each(|path| fs::remove_file(scratch.path(path)).unwrap());
    let ends = says.drive(&now, &["one"]);
    assert_eq!((word(&ends["one"]), there(&scratch).join(" ")), ("restored", "a b c".to_owned()));
}

/// A unit that also gives a link to a directory has the link as its output, and not what is in the directory.
#[test]
fn a_link_to_a_directory_is_no_output_of_what_is_in_it() {
    let scratch = Scratch::new();
    let says = Says::new(&scratch);
    let drive = |make: &str| says.drive(&[("make", make)], &[]);
    drive("out/b, latest -> out");
    drive("far/a, latest -> out");
    fs::remove_file(scratch.path("far/a")).unwrap();
    let ends = drive("far/a, latest -> out");
    assert_eq!((words(&ends), there(&scratch).len()), ("make restored".to_owned(), 0));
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
        [(); 2].map(|()| (words(&says.drive(&now(read[1]), &[])), scratch.read("read 2"), there(&scratch).join(" ")));
    let right = ["early restored, late restored, read ran", "early kept, late kept, read kept"];
    assert_eq!(runs, right.map(|ends| (ends.to_owned(), "there".to_owned(), "a b".to_owned())));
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
/// had a file there with the same text, but the link is somebody's own. One that the unit made itself goes.
#[test]
fn a_link_from_the_old_place_to_the_new_one_stays() {
    for (before, stays) in [("out/a", true), ("link out/a", false)] {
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
        assert_eq!(there(&scratch), if stays { vec!["a", "b"] } else { vec!["b"] }, "{before}: {ends:?}");
        assert!(!stays || fs::read_link(scratch.path("out/a")).unwrap() == Path::new("b"), "{before}: {ends:?}");
    }
}

/// Two names of one file are two places. One of them is an output of the wanted result, and an older result had the other one:
/// that goes, and the output stays. Only where the two differ in upper and lower case alone, nobody can tell: the file system can
/// take both for the same name, and then the output would go.
#[test]
fn another_name_of_the_own_file_goes_and_the_file_stays() {
    for (older, stays) in [("a", false), ("B", true)] {
        let scratch = Scratch::new();
        let drive = |which: &str| {
            let run = |name: &str| {
                let which = scratch.read("which");
                let mut ran = done(name, vec![Asked::Alone(file("which"))]);
                for own in which.split(' ') {
                    scratch.write(&format!("out/{own}"), "the same");
                    ran = with_path(ran, own, &format!("out/{own}"));
                }
                ran
            };
            scratch.write("which", which);
            drive_units(&scratch, vec![unit("make")], run, &[])
        };
        drive(older);
        fs::remove_file(scratch.path("out").join(older)).unwrap();
        drive("b c");
        fs::hard_link(scratch.path("out/b"), scratch.path("out").join(older)).unwrap();
        fs::remove_file(scratch.path("out/c")).unwrap();
        let ends = drive("b c");
        assert_eq!(word(&ends["make"]), "restored", "{older}: {ends:?}");
        assert_eq!(there(&scratch), if stays { vec![older, "b", "c"] } else { vec!["b", "c"] }, "{older}: {ends:?}");
        assert_eq!(scratch.read("out/b"), "the same", "{older}: {ends:?}");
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
/// also where the run does not ask for the other unit, so that nothing would put it back. The other one is decided after it, or
/// before.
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
        assert_eq!(word(&ends[from]), "restored", "{case}");
        assert_eq!(there(&scratch), ["a", "b"], "{case}");
        assert_eq!(of_other(), was, "{case}: it was taken away and put back");
        assert!(ends.get(to).is_none_or(|end| word(end) == "kept"), "{case}");
    }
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
