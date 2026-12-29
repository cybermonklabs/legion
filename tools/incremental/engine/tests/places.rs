//! Work that is done in another place: another checkout, or another directory for its outputs. What does not know where it is
//! is kept, and put where the place is then. What knows it runs again.
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::drive::{End, Rerun, drive};
use incremental::engine::Engine;
use incremental::kit::in_another_place;
use incremental::message::{Answer, Asked, Asks, Complete, Full, Given, Output, Part, Question, Ran, Unit, Why};
use incremental::place::Below;
use incremental::store::{Maker, Store};
use incremental::world::World;
use serde_json::{Value, json};
use std::cell::RefCell;
use std::collections::BTreeMap;
use std::fs;
use std::path::{Path, PathBuf};

fn below(place: &str, path: &str) -> Below {
    Below { place: place.to_owned(), path: path.to_owned() }
}

/// A project whose outputs go into the place `out`, which a setting puts somewhere.
struct Project {
    scratch: Scratch,
    at: RefCell<String>,
}

impl Project {
    fn new() -> Self {
        Self { scratch: Scratch::new(), at: RefCell::new("first".to_owned()) }
    }

    /// Where the place `out` is now.
    fn out(&self) -> String {
        self.at.borrow().clone()
    }

    /// The setting puts the outputs somewhere else.
    fn move_to(&self, at: &str) {
        *self.at.borrow_mut() = at.to_owned();
    }

    /// A unit that writes this text to `text` in the place `out`, and asks these questions.
    fn makes(&self, name: &str, text: &str, asked: Vec<Asked>) -> Ran {
        self.scratch.write(&format!("{}/{name}.text", self.out()), text);
        let mut ran = done(name, asked);
        ran.outputs.insert("text".to_owned(), Output::Path(below("out", &format!("{name}.text"))));
        ran
    }

    /// Settles all units with a new engine.
    fn drive(&self, plugin: &mut Closures) -> BTreeMap<String, End> {
        plugin.places = BTreeMap::from([("out".to_owned(), self.out())]);
        self.scratch.drive(plugin)
    }

    fn has(&self, path: &str) -> Option<String> {
        fs::read_to_string(self.scratch.path(path)).ok()
    }
}

fn place(name: &str) -> Question {
    Question::Place(name.to_owned())
}

#[test]
fn an_output_goes_where_its_place_is() {
    let project = Project::new();
    let run = |name: &str| project.makes(name, "made", Vec::new());
    let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
    assert_eq!(project.drive(&mut plugin)["u"], End::Ran(Why::NoRecord, None));
    assert_eq!(project.drive(&mut plugin)["u"], KEPT);
    project.move_to("second/deep");
    assert_eq!(project.drive(&mut plugin)["u"], RESTORED);
    assert_eq!(project.has("second/deep/u.text").as_deref(), Some("made"));
    assert_eq!(project.drive(&mut plugin)["u"], KEPT);
    fs::write(project.scratch.path("second/deep/u.text"), "by hand").unwrap();
    assert_eq!(project.drive(&mut plugin)["u"], RESTORED, "the place is where it is looked at");
    assert_eq!(project.has("second/deep/u.text").as_deref(), Some("made"));
    project.move_to("first");
    assert_eq!(project.drive(&mut plugin)["u"], KEPT, "it is still there");
}

#[test]
fn an_output_that_holds_its_own_directory_stays_where_it_is() {
    let whole = |project: &Project| project.scratch.path(&project.out()).display().to_string();
    let texts: [&dyn Fn(&Project) -> String; 2] = [&|project| format!("at {}/", project.out()), &whole];
    for text in texts {
        let project = Project::new();
        let run = |name: &str| project.makes(name, &text(&project), Vec::new());
        let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
        project.drive(&mut plugin);
        assert_eq!(project.drive(&mut plugin)["u"], KEPT);
        project.move_to("second");
        let ends = project.drive(&mut plugin);
        assert!(ran_for(&ends["u"], &place("out")), "{ends:?}");
        assert_eq!(project.has("second/u.text"), Some(text(&project)));
        project.move_to("first");
        assert_eq!(project.drive(&mut plugin)["u"], KEPT, "that result was made there");
    }
}

#[test]
fn a_unit_that_looked_at_the_place_stays_where_it_is() {
    let looks: [fn(&str) -> Question; 5] = [
        |at| Question::Dir(at.to_owned()),
        |at| file(&format!("{at}/list")),
        |at| Question::Link(format!("{at}/../{at}/list")),
        |at| Question::Tree(format!("./{at}")),
        |at| Question::OthersIn(at.to_owned(), vec!["list".to_owned()]),
    ];
    for look in looks {
        let project = Project::new();
        for at in ["first", "second"] {
            project.scratch.write(&format!("{at}/list"), "the same");
        }
        // The output is outside the place, so that the unit does not change what it lists.
        let run = |name: &str| {
            project.scratch.write("text", "made");
            with_path(done(name, vec![Asked::Alone(look(&project.out()))]), "text", "text")
        };
        let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
        project.drive(&mut plugin);
        assert_eq!(project.drive(&mut plugin)["u"], KEPT);
        project.move_to("second");
        let ends = project.drive(&mut plugin);
        assert!(ran_for(&ends["u"], &place("out")), "{:?}: {ends:?}", look("first"));
    }
}

#[test]
fn a_file_that_a_unit_used_in_part_does_not_tell_it_the_place() {
    let project = Project::new();
    let word = own("word", "a");
    let answer = |_: Option<&str>, asked: &Question| if *asked == word { found("1") } else { yes(asked) };
    let run = |name: &str| {
        let mut ran = project.makes(name, "made", Vec::new());
        if name == "in part" {
            let files = vec![format!("{}/list", project.out())];
            ran.parts = vec![Part { files, asked: vec![got(word.clone(), "1")], start: false, by: Vec::new() }];
        }
        ran
    };
    let mut plugin = Closures::new(vec![unit("in part"), unit("whole")], answer, run);
    for at in ["first", "second"] {
        project.scratch.write(&format!("{at}/list"), "the same");
        plugin.shared = vec![Asked::Alone(file(&format!("{at}/list")))];
        project.move_to(at);
        let ends = project.drive(&mut plugin);
        if at == "second" {
            assert_eq!(ends["in part"], RESTORED);
            assert!(ran_for(&ends["whole"], &place("out")), "{ends:?}");
        }
    }
}

#[test]
fn what_a_process_shares_can_tell_each_of_its_units_the_place() {
    let project = Project::new();
    let run = |name: &str| project.makes(name, "made", Vec::new());
    let mut plugin = Closures::new(vec![unit("u"), unit("v")], |_, asked| yes(asked), run);
    for at in ["first", "second"] {
        project.scratch.write(&format!("{at}/list"), "the same");
        plugin.shared = vec![Asked::Alone(file(&format!("{at}/list")))];
        project.move_to(at);
        let ends = project.drive(&mut plugin);
        let is_right = |end: &End| {
            if at == "first" { *end == End::Ran(Why::NoRecord, None) } else { ran_for(end, &place("out")) }
        };
        assert!(ends.values().all(is_right), "{ends:?}");
    }
}

#[test]
fn a_place_is_no_question_that_was_forgotten() {
    let project = Project::new();
    let answer = |_: Option<&str>, asked: &Question| match asked {
        Question::Asks(_) => value(json!(Asks { asks: Vec::new(), complete: Complete::Yes })),
        _ => yes(asked),
    };
    let run = |name: &str| project.makes(name, &format!("at {}/", project.out()), Vec::new());
    let mut plugin = Closures::new(vec![unit("u")], answer, run);
    project.drive(&mut plugin);
    assert_eq!(project.drive(&mut plugin)["u"], KEPT, "all that was known before is still all that it asked");
}

#[test]
fn a_place_that_nobody_names() {
    let project = Project::new();
    let run = |name: &str| project.makes(name, "made", Vec::new());
    let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
    project.drive(&mut plugin);
    let ends = project.scratch.drive(&mut {
        let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), |name| done(name, Vec::new()));
        plugin.places.clear();
        plugin
    });
    assert!(ran_without(&ends["u"], "does not say where the place of u.text in out is"), "{ends:?}");
    let mut plugin = Closures::new(vec![unit("v")], |_, asked| yes(asked), run);
    let ends = project.scratch.drive(&mut plugin);
    assert!(matches!(&ends["v"], End::Failed(_, why) if why.contains("does not say where that place is")), "{ends:?}");
}

#[test]
fn a_place_outside_the_project_or_without_a_name() {
    for (name, at) in [("out", "../out"), ("out", "/"), ("out", "a/../../out"), ("out", ""), ("", "a"), ("a\0b", "a")] {
        let scratch = Scratch::new();
        let mut plugin = Closures::new(Vec::new(), |_, asked| yes(asked), |name| done(name, Vec::new()));
        plugin.places = BTreeMap::from([(name.to_owned(), at.to_owned())]);
        let engine = Engine::new(World::new(scratch.path("")), scratch.store(), Some(&mut plugin), Maker::default());
        assert!(engine.is_err(), "{name:?} at {at:?}");
    }
}

/// Two checkouts of a project with one unit, which writes what `text` gives for the root: how it ends in the second.
fn in_a_second_checkout(text: &dyn Fn(&Path) -> String, asked: &dyn Fn(&Path) -> Vec<Asked>) -> End {
    let scratch = Scratch::new();
    let mut end = None;
    for checkout in ["a", "b"] {
        let root = scratch.path(checkout);
        scratch.write(&format!("{checkout}/in"), "the same");
        let run = |name: &str| {
            fs::write(root.join("made"), text(&root)).unwrap();
            with_path(done(name, asked(&root)), "text", "made")
        };
        let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
        let world = World::new(root.canonicalize().unwrap());
        let mut engine = Engine::new(world, scratch.store(), Some(&mut plugin), Maker::default()).unwrap();
        end = drive(&mut engine, &[], 1).unwrap().remove("u");
        assert_eq!(fs::read_to_string(root.join("made")).unwrap(), text(&root));
    }
    end.unwrap()
}

/// A kept answer that rests on a file in the place is asked again where the place moved, though the old file is still there.
#[test]
fn a_layer_over_a_file_in_the_place_is_asked_again_where_it_moved() {
    let project = Project::new();
    project.scratch.write("first/list", "one");
    project.scratch.write("second/list", "two");
    let index = own("index", "words");
    let list = || format!("{}/list", project.out());
    let answer = |_: Option<&str>, asked: &Question| {
        if *asked == index { layer(&project.scratch.read(&list()), &[file(&list())]) } else { yes(asked) }
    };
    let run = |name: &str| {
        let words = project.scratch.read(&list());
        project.makes(name, &words, vec![got(index.clone(), &words)])
    };
    let mut plugin = Closures::new(vec![unit("u")], answer, run);
    project.drive(&mut plugin);
    assert_eq!(project.drive(&mut plugin)["u"], KEPT);
    project.move_to("second");
    let ends = project.drive(&mut plugin);
    assert_eq!(project.has("second/u.text").as_deref(), Some("two"), "{ends:?}");
    assert!(ran_for(&ends["u"], &index), "{ends:?}");
}

/// A kept answer whose text, value or file names the place, and which rests on nothing in it, is asked again where the place
/// moved.
#[test]
fn a_layer_that_holds_the_place_is_asked_again_where_it_moved() {
    type Holds = fn(&Project) -> Full;
    let holds: [(&str, Holds); 3] = [
        ("text", |project| Full { answer: Some(Answer::Found(format!("in {}/", project.out()))), ..full() }),
        ("value", |project| Full { value: Some(json!({"dir": project.out()})), ..full() }),
        ("file", |project| {
            project.scratch.write("index.json", &json!({"dir": project.out()}).to_string());
            Full { file: Some(PathBuf::from("index.json")), ..full() }
        }),
    ];
    let mut wrong = Vec::new();
    for (kind, hold) in holds {
        let project = Project::new();
        project.scratch.write("config", "the same");
        let index = own("index", "words");
        let answer = |_: Option<&str>, asked: &Question| match asked {
            _ if *asked == index => {
                Given::Full(Full { rests_on: vec![file("config")], complete: Complete::Yes, ..hold(&project) })
            }
            Question::Asks(_) => value(json!(Asks { asks: vec![index.clone()], complete: Complete::Unsaid })),
            _ => yes(asked),
        };
        // The output is outside the place, so that the unit does not know the place by it.
        let run = |name: &str| {
            project.scratch.write("made", "made");
            with_path(done(name, Vec::new()), "text", "made")
        };
        let mut plugin = Closures::new(vec![unit("u")], answer, run);
        project.drive(&mut plugin);
        assert_eq!(project.drive(&mut plugin)["u"], KEPT, "{kind}");
        let before = plugin.times(&index);
        project.move_to("second");
        let ends = project.drive(&mut plugin);
        if plugin.times(&index) == before || !ran_for(&ends["u"], &index) {
            wrong.push(format!("{kind}: {ends:?}"));
        }
    }
    assert!(wrong.is_empty(), "nobody asked again: {wrong:#?}");
}

/// A kept answer that rests on a file by its whole path is asked again in another checkout, which has the store in common.
#[test]
fn a_layer_over_a_whole_path_is_asked_again_in_another_checkout() {
    let scratch = Scratch::new();
    let word = own("word", "in");
    let mut end = None;
    for checkout in ["a", "b"] {
        let root = scratch.path(checkout);
        scratch.write(&format!("{checkout}/in"), checkout);
        let whole = root.canonicalize().unwrap().join("in").display().to_string();
        let content = || fs::read_to_string(root.join("in")).unwrap();
        let answer = |_: Option<&str>, asked: &Question| {
            if *asked == word { layer(&content(), &[file(&whole)]) } else { yes(asked) }
        };
        let run = |name: &str| {
            fs::write(root.join("made"), content()).unwrap();
            with_path(done(name, vec![got(word.clone(), &content())]), "text", "made")
        };
        let mut plugin = Closures::new(vec![unit("u")], answer, run);
        // Twice in the first, so that the answer is kept.
        for _ in 0..if checkout == "a" { 2 } else { 1 } {
            let world = World::new(root.canonicalize().unwrap());
            let mut engine = Engine::new(world, scratch.store(), Some(&mut plugin), Maker::default()).unwrap();
            end = drive(&mut engine, &[], 1).unwrap().remove("u");
        }
        if checkout == "a" {
            assert_eq!(end, Some(KEPT));
        }
    }
    assert_eq!(scratch.read("b/made"), "b", "{end:?}");
    assert!(ran_for(&end.unwrap(), &word));
}

#[test]
fn the_root_is_a_place_like_the_others() {
    let same = |_: &Path| "made".to_owned();
    let nothing = |_: &Path| Vec::new();
    assert_eq!(in_a_second_checkout(&same, &nothing), RESTORED);
    let relative = |_: &Path| vec![Asked::Alone(file("in"))];
    assert_eq!(in_a_second_checkout(&same, &relative), RESTORED);
    let own = |root: &Path| format!("made in {}", root.display());
    assert!(ran_for(&in_a_second_checkout(&own, &nothing), &place("")));
    let whole = |root: &Path| vec![Asked::Alone(file(&root.join("in").display().to_string()))];
    assert!(ran_for(&in_a_second_checkout(&same, &whole), &place("")));
}

/// Two checkouts `a` and `b` of a project, each reached by a link `la` or `lb`. In each the unit reads a file whose path it
/// has by the link of its own checkout, as from a file that names it, and it writes what it read. In `b` it reads `lb/…`.
#[test]
fn a_whole_path_by_a_link_names_the_place_where_the_link_leads() {
    for (what, by_link, path) in [
        ("a file by the link", true, "in"),
        ("a file by the link that is not there", true, "no/such"),
        ("control: a file by the real path", false, "in"),
    ] {
        let scratch = Scratch::new();
        let mut end = None;
        for checkout in ["a", "b"] {
            scratch.write(&format!("{checkout}/in"), checkout);
            let real = scratch.path(checkout).canonicalize().unwrap();
            let link = scratch.path(&format!("l{checkout}"));
            std::os::unix::fs::symlink(&real, &link).unwrap();
            let seen = if by_link { link } else { real.clone() }.join(path);
            let run = |name: &str| {
                let question = file(&seen.display().to_string());
                let (text, asked) = match fs::read_to_string(&seen) {
                    Ok(text) => (text, Asked::Alone(question)),
                    Err(_) => (format!("no {}", seen.display()), Asked::Got(question, Answer::Absent)),
                };
                fs::write(real.join("made"), text).unwrap();
                with_path(done(name, vec![asked]), "text", "made")
            };
            let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
            let world = World::new(real.clone());
            let mut engine = Engine::new(world, scratch.store(), Some(&mut plugin), Maker::default()).unwrap();
            end = drive(&mut engine, &[], 1).unwrap().remove("u");
        }
        let end = end.unwrap();
        assert!(ran_for(&end, &place("")), "{what}: {end:?}");
    }
}

/// The engine runs in a checkout that it reached by a link, and `PWD` is the path by the link. The plug-in is not watched and
/// gets the whole environment; its unit says that it is complete and gives `$PWD` as its text.
#[test]
fn a_plug_in_gets_the_real_path_of_the_project_as_its_working_directory() {
    let scratch = Scratch::new();
    let run = |checkout: &str, unit: &str, options: &[&str]| {
        let real = scratch.path(checkout).canonicalize().unwrap();
        let link = scratch.path(&format!("l{checkout}"));
        if !link.exists() {
            std::os::unix::fs::symlink(&real, &link).unwrap();
        }
        let done = engine_program()
            .args(["run", "--root", "."])
            .arg("--store")
            .arg(scratch.store_dir())
            .args(options)
            .args(["--", env!("CARGO_BIN_EXE_marked-plugin"), &format!("{unit}=variable:PWD")])
            .current_dir(&link)
            .env("PWD", &link)
            .output()
            .unwrap();
        let said = String::from_utf8(done.stdout).unwrap();
        assert!(done.status.success(), "{said} {}", String::from_utf8_lossy(&done.stderr));
        let shown = engine_program().args(["show", unit, "--store"]).arg(scratch.store_dir()).output().unwrap();
        let shown = String::from_utf8(shown.stdout).unwrap();
        (said.split_whitespace().next().unwrap_or_default().to_owned(), shown, real, link)
    };
    for checkout in ["a", "b"] {
        scratch.write(&format!("{checkout}/in"), "the same");
    }
    let (said, shown, real, link) = run("a", "claims", &[]);
    assert_eq!(said, "ran");
    let (said, ..) = run("b", "claims", &[]);
    assert_eq!(said, "ran", "the unit knows where the project is: {shown}");
    let path = |path: &Path| format!("{:?}", path.display().to_string());
    assert!(shown.contains(&path(&real)) && !shown.contains(&path(&link)), "{shown}");
    let (said, ..) = run("a", "claims", &[]);
    assert_ne!(said, "ran", "its record of the first checkout holds there");
    // Where `PWD` is a fact of every unit that the engine sees, its answer is the plug-in's.
    if cfg!(all(target_os = "linux", target_arch = "x86_64")) {
        let watched = ["--watch", "--give", "PWD"];
        let (said, ..) = run("a", "seen", &watched);
        assert_eq!(said, "ran");
        let (said, shown, ..) = run("a", "seen", &watched);
        assert_eq!(said, "kept", "{shown}");
    }
}

/// What the kit finds where the outputs of a unit moved: how many units were kept, and which would give something else.
fn kit_finds(text: &dyn Fn(&str) -> String) -> (usize, Vec<Rerun>) {
    let project = Project::new();
    let run = |name: &str| project.makes(name, &text(&project.out()), Vec::new());
    let mut plugin = Closures::new(vec![unit("u"), unit("v")], |_, asked| yes(asked), run);
    project.drive(&mut plugin);
    project.move_to("second");
    let mut again = Closures::new(vec![unit("u"), unit("v")], |_, asked| yes(asked), run);
    for plugin in [&mut plugin, &mut again] {
        plugin.places = BTreeMap::from([("out".to_owned(), "second".to_owned())]);
    }
    let empty = Store::open(&project.scratch.path("../fresh")).unwrap();
    let world = World::new(project.scratch.path(""));
    let mut fresh = Engine::new(world, empty, Some(&mut again), Maker::default()).unwrap();
    in_another_place(&mut project.scratch.engine(&mut plugin), &mut fresh, 1).unwrap()
}

#[test]
fn the_kit_finds_a_place_that_an_output_holds_in_another_form() {
    assert_eq!(kit_finds(&|_| "made".to_owned()), (2, Vec::new()));
    assert_eq!(kit_finds(&|at| format!("at {at}")), (0, Vec::new()), "the engine saw that both know it");
    let (kept, differ) = kit_finds(&|at| at.to_uppercase());
    assert_eq!((kept, differ.len()), (2, 2), "{differ:?}");
}

#[test]
fn the_kit_takes_only_a_new_run_as_the_measure() {
    let project = Project::new();
    let run = |name: &str| project.makes(name, "made", Vec::new());
    let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
    project.drive(&mut plugin);
    let mut again = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
    again.places.clone_from(&plugin.places);
    // Both have the store with the first run, so the second would compare a kept output with itself.
    let done = in_another_place(&mut project.scratch.engine(&mut plugin), &mut project.scratch.engine(&mut again), 1);
    assert!(done.is_err_and(|error| error.to_string().contains("the store has to be empty")));
}

/// Runs `check --elsewhere` with the marked plug-in and these options, and gives its status, its lines and its last word.
/// With `hands_out` the plug-in reads `plan.txt`, which holds the whole path of the checkout it runs in, and hands that to
/// a unit `shout:`. No call of such a unit names the place, so only the kit can find it.
fn check_with(options: &[&str], units: &[&str], hands_out: bool) -> (Option<i32>, Vec<Value>, String) {
    let scratch = Scratch::new();
    for checkout in ["a", "b"] {
        scratch.write(&format!("{checkout}/in.txt"), "the same");
        if hands_out {
            let whole = scratch.path(checkout).canonicalize().unwrap().display().to_string();
            scratch.write(&format!("{checkout}/plan.txt"), &format!("{whole}\n"));
        }
    }
    let engine = |dir: &str| -> PathBuf { scratch.path(dir) };
    let mut command = engine_program();
    command
        .arg("check")
        .arg("--store")
        .arg(scratch.store_dir())
        .arg("--root")
        .arg(engine("a"))
        .arg("--elsewhere")
        .arg(engine("b"))
        .args(options)
        .args(["--", env!("CARGO_BIN_EXE_marked-plugin")])
        .args(units);
    if hands_out {
        command.env("HAND_OUT", "1");
    }
    let done = command.output().unwrap();
    let lines = String::from_utf8(done.stdout).unwrap();
    let lines = lines.lines().filter(|line| line.starts_with('{')).map(|line| serde_json::from_str(line).unwrap());
    (done.status.code(), lines.collect(), String::from_utf8(done.stderr).unwrap())
}

/// The same under the recorder.
fn check_elsewhere(units: &[&str]) -> (Option<i32>, Vec<Value>, String) {
    check_with(&["--watch"], units, false)
}

#[cfg(all(target_os = "linux", target_arch = "x86_64"))]
#[test]
fn the_command_compares_two_checkouts() {
    let (status, differ, said) = check_elsewhere(&["one=read:in.txt", "two=copy:in.txt"]);
    assert_eq!((status, differ.len()), (Some(0), 0), "{differ:?} {said}");
    assert!(said.contains("2 units are kept in the other place, and 0 of them would give something else"), "{said}");
    let (status, differ, said) = check_elsewhere(&["one=read:in.txt", "at=shell:pwd"]);
    assert_eq!((status, differ.len()), (Some(0), 0), "{differ:?} {said}");
    assert!(said.contains("1 units are kept"), "the one that asked the shell where it is ran: {said}");
    // The engine sees itself that the unit asked where it is, so nothing of it is kept and the kit compares nothing.
    let (status, differ, said) = check_elsewhere(&["one=read:in.txt", "at=where:at.txt"]);
    assert_eq!((status, differ.len()), (Some(0), 0), "{differ:?} {said}");
    assert!(said.contains("1 units are kept"), "the one that asked where it is ran: {said}");
    // Where nobody watches, this plug-in says nothing of what a unit used, so nothing of it is kept at all and the kit
    // has nothing to compare.
    let (status, differ, said) = check_with(&[], &["one=read:in.txt", "at=where:at.txt"], false);
    assert_eq!((status, differ.len()), (Some(2), 0), "nothing was compared: {differ:?} {said}");
    let (status, _, said) = check_elsewhere(&["at=shell:pwd"]);
    assert_eq!(status, Some(2), "nothing was compared: {said}");
}

/// The one scene in which the command has a difference to find: the plug-in itself reads `plan.txt`, hands the place in it
/// to a unit, and answers for that read, so no call of the unit names the place and the engine keeps its result. Its
/// output holds the place in letters that say it otherwise, which only the kit can see.
#[cfg(all(target_os = "linux", target_arch = "x86_64"))]
#[test]
fn the_command_finds_a_place_that_only_an_output_holds() {
    let units = ["one=read:in.txt", "at=shout:"];
    let (status, differ, said) = check_with(&["--watch", "--accept", "plug-in"], &units, true);
    assert_eq!((status, differ.len()), (Some(1), 1), "{differ:?} {said}");
    assert_eq!(differ[0]["unit"], "at", "{differ:?}");
}

#[test]
fn a_record_is_read_as_it_was_written() {
    let project = Project::new();
    let run = |name: &str| project.makes(name, &format!("at {}/", project.out()), Vec::new());
    let units: Vec<Unit> = vec![unit("u")];
    let mut plugin = Closures::new(units, |_, asked| -> Given { yes(asked) }, run);
    project.drive(&mut plugin);
    let store = project.scratch.store();
    let record = store.records("u")[0].clone();
    let written = serde_json::to_value(&record.outputs["text"]).unwrap();
    assert_eq!(written["path"][0], json!(["out", "u.text"]));
    let notes = record.notes.iter().flat_map(|list| list.iter()).map(|note| store.facts.notes.get(*note));
    let place_of = |question| *store.facts.questions.get(question) == place("out");
    let answers: Vec<Answer> = notes.filter(|note| place_of(note.question)).map(|note| note.answer.clone()).collect();
    assert_eq!(answers, [Answer::Found("first".to_owned())]);
}
