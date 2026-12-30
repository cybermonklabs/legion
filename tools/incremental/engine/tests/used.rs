//! What a unit sees and uses in part: when a record still holds, and when not.
//!
//! The language here has modules. `m.in` has lines `import m2` and `name value`, and all who import `m` see what it gives and
//! what it sees. A user `u.use` has lines `import m` and `name`. It looks for each name in what it sees, in order, and its
//! output says what it found. So a kept output can be compared with what a run would give now.
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::drive::{End, drive};
use incremental::engine::Engine;
use incremental::message::{Answer, Asked, Given, Group, Output, Question, Ran, Seen, Two, Unit, Used, Why};
use incremental::store::Limits;
use serde_json::json;
use std::cell::Cell;
use std::collections::{BTreeMap, BTreeSet};
use std::fs;
use std::os::unix::fs::PermissionsExt;
use std::path::Path;
use std::time::{Duration, SystemTime};

const NAMES: u64 = 1;

/// What the language does, with the faults that a test plants in it.
#[derive(Default)]
struct Language {
    /// It says nothing of names that are gone.
    forgets: Cell<bool>,
    /// It does not know where two answers differ.
    knows_nothing: Cell<bool>,
    /// A user says that it used the list itself.
    uses_list: Cell<bool>,
    /// A user says nothing of what it used.
    says_nothing: Cell<bool>,
    /// A user sees the files themselves in place of the outputs of modules.
    sees_files: Cell<bool>,
}

fn key(name: &str) -> u64 {
    name.bytes().fold(7, |key, byte| key * 31 + u64::from(byte))
}

/// The lines of a file, apart from its imports, as pairs.
fn given(path: &Path) -> BTreeMap<String, String> {
    let text = fs::read_to_string(path).unwrap();
    let lines = text.lines().filter(|line| !line.starts_with("import "));
    lines.map(|line| line.split_once(' ').unwrap_or((line, ""))).map(|(name, is)| (name.into(), is.into())).collect()
}

fn imports(scratch: &Scratch, path: &str) -> Vec<String> {
    let text = scratch.read(path);
    text.lines().filter_map(|line| line.strip_prefix("import ")).map(str::to_owned).collect()
}

/// The modules that a file sees, each where it comes first.
fn seen(scratch: &Scratch, path: &str) -> Vec<String> {
    let mut all: Vec<String> = Vec::new();
    for module in imports(scratch, path) {
        let below = seen(scratch, &format!("{module}.in"));
        for module in below.into_iter().chain([module]) {
            if !all.contains(&module) {
                all.push(module);
            }
        }
    }
    all
}

impl Language {
    /// What a user finds now.
    fn look(scratch: &Scratch, user: &str) -> String {
        let modules: Vec<_> = seen(scratch, &format!("{user}.use"))
            .iter()
            .map(|one| given(&scratch.path(&format!("{one}.in"))))
            .collect();
        let found = given(&scratch.path(&format!("{user}.use"))).into_keys().map(|name| {
            let found = modules.iter().find_map(|module| module.get(&name));
            format!("{name}={};", found.map_or("nothing", |found| found))
        });
        found.collect()
    }

    fn units(&self, scratch: &Scratch) -> Vec<Unit> {
        let mut units = Vec::new();
        for file in names(&scratch.path("")) {
            let Some((name, kind)) = file.split_once('.').filter(|(_, kind)| ["in", "use"].contains(kind)) else {
                continue;
            };
            let imports = imports(scratch, &file);
            let mut one = needs(name, &imports.iter().map(String::as_str).collect::<Vec<_>>());
            let view = |name: &str| Seen::Asked(Question::View(name.to_owned()));
            let below = imports.iter().map(|import| view(import));
            if kind == "use" {
                one.sees = Some(below.collect());
            } else {
                let itself = if self.sees_files.get() {
                    common::file(&file)
                } else {
                    Question::Output(name.to_owned(), "names".to_owned())
                };
                one.views.insert(name.to_owned(), below.chain([Seen::Asked(itself)]).collect());
            }
            units.push(one);
        }
        units
    }

    fn run(&self, scratch: &Scratch, unit: &str) -> Ran {
        let source = format!("{unit}.in");
        if scratch.path(&source).exists() {
            let ran = done(unit, vec![Asked::Alone(file(&source))]);
            let lines = given(&scratch.path(&source)).into_iter().map(|(name, is)| format!("{name} {is}\n"));
            scratch.write(&format!("out/{unit}"), &lines.collect::<String>());
            return with_path(ran, "names", &format!("out/{unit}"));
        }
        let source = format!("{unit}.use");
        let mut ran = done(unit, vec![Asked::Alone(file(&source))]);
        ran.outputs.insert("found".to_owned(), Output::Text(Self::look(scratch, unit)));
        if !self.says_nothing.get() {
            let names = given(&scratch.path(&source)).into_keys().map(|name| key(&name)).collect();
            ran.used = Some(Used { keys: vec![(vec![NAMES], names)], list: self.uses_list.get() });
        }
        ran
    }

    fn differs(&self, two: &Two) -> Option<Vec<Group>> {
        if self.knows_nothing.get() {
            return None;
        }
        let side = |side: &incremental::message::Side| match (&side.answer, &side.file) {
            (Answer::Absent, _) => Some(BTreeMap::new()),
            (_, Some(file)) => Some(given(file)),
            (_, None) => None,
        };
        let (then, now) = (side(&two.then)?, side(&two.now)?);
        let all: BTreeSet<&String> = then.keys().chain(now.keys()).collect();
        let differ = all.into_iter().filter(|name| then.get(*name) != now.get(*name));
        let said = differ.filter(|name| !self.forgets.get() || now.contains_key(*name));
        Some(vec![(vec![NAMES], said.map(|name| key(name)).collect())])
    }

    fn plugin<'a>(&'a self, scratch: &'a Scratch) -> Closures<'a> {
        let answer = |_: Option<&str>, asked: &Question| match asked {
            Question::Units(None) => value(json!(self.units(scratch))),
            _ => yes(asked),
        };
        let mut plugin = Closures::new(Vec::new(), answer, |unit| self.run(scratch, unit));
        plugin.differs = Box::new(|two| self.differs(two));
        plugin
    }
}

/// `u` uses `x`, and sees `a` and `b` below it, and `c`.
fn three() -> Scratch {
    let scratch = Scratch::new();
    scratch.write("a.in", "x 1\ny 1\n");
    scratch.write("b.in", "import a\nz 1\n");
    scratch.write("c.in", "w 1\n");
    scratch.write("u.use", "import b\nimport c\nx\n");
    scratch
}

fn output(unit: &str) -> Question {
    Question::Output(unit.to_owned(), "names".to_owned())
}

/// Whether a unit ran for a key of this question.
fn ran_for_key(end: &End, of: &Question, name: &str) -> bool {
    matches!(end, End::Ran(Why::Used { question, key: Some(found), .. }, _)
        if question == of && *found == (NAMES, key(name)))
}

/// Whether a unit ran for a question of which nobody can say what differs.
fn ran_for_all(end: &End, of: &Question) -> bool {
    matches!(end, End::Ran(Why::Used { question, key: None, .. }, _) if question == of)
}

#[test]
fn it_is_kept_when_only_names_differ_that_it_did_not_use() {
    let (scratch, language) = (three(), Language::default());
    let mut plugin = language.plugin(&scratch);
    runs_then_keeps(&scratch, &mut plugin);
    // One changes, one is lost, one joins.
    for lines in ["x 1\ny 2\n", "x 1\n", "x 1\nv 1\n"] {
        scratch.write("a.in", lines);
        let ends = scratch.drive(&mut plugin);
        assert!(ran_for(&ends["a"], &file("a.in")), "{ends:?}");
        assert_eq!(ends["u"], KEPT);
    }
    // A module joins, and then leaves.
    scratch.write("d.in", "t 1\n");
    scratch.write("c.in", "import d\nw 1\n");
    assert_eq!(scratch.drive(&mut plugin)["u"], KEPT);
    scratch.write("c.in", "w 1\n");
    assert_eq!(scratch.drive(&mut plugin)["u"], KEPT);
    assert!(fs::read_dir(scratch.store_dir().join("views")).unwrap().count() > 1);
}

#[test]
fn a_name_that_was_looked_for_in_vain_and_is_there_now() {
    let (scratch, language) = (three(), Language::default());
    scratch.write("u.use", "import b\nimport c\nq\n");
    let mut plugin = language.plugin(&scratch);
    runs_then_keeps(&scratch, &mut plugin);
    scratch.write("c.in", "w 1\nq 1\n");
    let ends = scratch.drive(&mut plugin);
    assert!(ran_for_key(&ends["u"], &output("c"), "q"), "{ends:?}");
    // The same of a module that joins.
    let scratch = three();
    scratch.write("u.use", "import b\nimport c\nq\n");
    let mut plugin = language.plugin(&scratch);
    runs_then_keeps(&scratch, &mut plugin);
    scratch.write("d.in", "q 2\n");
    scratch.write("b.in", "import a\nimport d\nz 1\n");
    let ends = scratch.drive(&mut plugin);
    assert!(ran_for_key(&ends["u"], &output("d"), "q"), "{ends:?}");
}

/// Takes the name `x` away in this way, and gives how `u` ended.
fn without_x(language: &Language, take: impl FnOnce(&Scratch)) -> End {
    let scratch = three();
    let mut plugin = language.plugin(&scratch);
    runs_then_keeps(&scratch, &mut plugin);
    take(&scratch);
    scratch.drive(&mut plugin).remove("u").unwrap()
}

#[test]
fn a_name_that_it_used_and_that_is_gone() {
    type Take = fn(&Scratch);
    let ways: [(&str, Take); 3] = [
        ("the answer changed", |scratch| scratch.write("a.in", "y 1\n")),
        ("the module left", |scratch| scratch.write("b.in", "z 1\n")),
        ("the name went to another module", |scratch| {
            scratch.write("a.in", "y 1\n");
            scratch.write("c.in", "w 1\nx 1\n");
        }),
    ];
    for (what, take) in ways {
        let end = without_x(&Language::default(), take);
        let is_seen = ran_for_key(&end, &output("a"), "x") || ran_for_key(&end, &output("c"), "x");
        assert!(is_seen, "{what}: {end:?}");
    }
    // A plug-in that says nothing of what is lost keeps the first two, so this test sees it.
    for (what, take) in &ways[..2] {
        let language = Language::default();
        language.forgets.set(true);
        assert_eq!(without_x(&language, take), KEPT, "{what}");
    }
}

#[test]
fn a_plug_in_that_does_not_know_where_two_answers_differ() {
    let (scratch, language) = (three(), Language::default());
    let mut plugin = language.plugin(&scratch);
    runs_then_keeps(&scratch, &mut plugin);
    language.knows_nothing.set(true);
    scratch.write("a.in", "x 1\ny 2\n");
    let ends = scratch.drive(&mut plugin);
    assert!(ran_for_all(&ends["u"], &output("a")), "{ends:?}");
    // It is asked again, for it may know it the next time.
    language.knows_nothing.set(false);
    scratch.write("a.in", "x 1\ny 1\n");
    assert_eq!(scratch.drive(&mut plugin)["u"], KEPT);
}

#[test]
fn an_old_content_that_the_store_does_not_have_any_more() {
    let (scratch, language) = (three(), Language::default());
    let mut plugin = language.plugin(&scratch);
    runs_then_keeps(&scratch, &mut plugin);
    let old = incremental::world::digest(b"x 1\ny 1\n");
    let mut stored = Vec::new();
    let mut open = vec![scratch.store_dir().join("objects")];
    while let Some(dir) = open.pop() {
        for entry in fs::read_dir(dir).unwrap() {
            let path = entry.unwrap().path();
            if path.is_dir() { open.push(path) } else { stored.push(path) }
        }
    }
    let is_old = |path: &Path| incremental::world::digest(&fs::read(path).unwrap()) == old;
    stored.retain(|path| is_old(path));
    assert_eq!(stored.len(), 1);
    fs::remove_file(&stored[0]).unwrap();
    scratch.write("a.in", "x 1\ny 2\n");
    let ends = scratch.drive(&mut plugin);
    assert!(ran_for_all(&ends["u"], &output("a")), "{ends:?}");
}

#[test]
fn a_run_that_does_not_say_what_it_used() {
    let (scratch, language) = (three(), Language::default());
    language.says_nothing.set(true);
    let mut plugin = language.plugin(&scratch);
    runs_then_keeps(&scratch, &mut plugin);
    scratch.write("c.in", "w 2\n");
    let ends = scratch.drive(&mut plugin);
    assert!(ran_for_all(&ends["u"], &output("c")), "{ends:?}");
    assert!(plugin.compared.borrow().is_empty());
}

#[test]
fn two_modules_change_places() {
    let (scratch, language) = (Scratch::new(), Language::default());
    scratch.write("a.in", "x 1\n");
    scratch.write("b.in", "x 2\n");
    scratch.write("c.in", "y 1\n");
    scratch.write("u.use", "import a\nimport b\nimport c\nx\n");
    let mut plugin = language.plugin(&scratch);
    runs_then_keeps(&scratch, &mut plugin);
    let ran_for_x = |end: &End| ran_for_key(end, &output("a"), "x") || ran_for_key(end, &output("b"), "x");
    // `u.use` names them itself, so only a module between shows it alone.
    scratch.write("m.in", "import a\nimport b\n");
    scratch.write("u.use", "import m\nimport c\nx\n");
    scratch.drive(&mut plugin);
    assert_eq!(scratch.drive(&mut plugin)["u"], KEPT);
    scratch.write("m.in", "import b\nimport a\n");
    let ends = scratch.drive(&mut plugin);
    assert!(ran_for_x(&ends["u"]), "{ends:?}");
    // One that gives nothing that it used goes before both.
    scratch.write("m.in", "import c\nimport b\nimport a\n");
    let ends = scratch.drive(&mut plugin);
    assert_eq!(ends["u"], KEPT, "{ends:?}");
}

/// The only module that gives what the user used goes past others, and gives something new that it did not use. Then one that
/// gives it too joins those, and only the next move counts.
#[test]
fn a_module_that_moves_past_others_that_do_not_give_what_was_used() {
    let (scratch, language) = (Scratch::new(), Language::default());
    scratch.write("a.in", "x 1\n");
    scratch.write("b.in", "y 2\n");
    scratch.write("c.in", "z 1\n");
    scratch.write("m.in", "import a\nimport b\nimport c\n");
    scratch.write("u.use", "import m\nx\n");
    let mut plugin = language.plugin(&scratch);
    runs_then_keeps(&scratch, &mut plugin);
    scratch.write("m.in", "import b\nimport c\nimport a\n");
    let ends = scratch.drive(&mut plugin);
    assert_eq!(ends["u"], KEPT, "{ends:?}");
    scratch.write("a.in", "x 1\nw 1\n");
    scratch.write("m.in", "import b\nimport a\nimport c\n");
    let ends = scratch.drive(&mut plugin);
    assert_eq!(ends["u"], KEPT, "{ends:?}");
    scratch.write("b.in", "y 2\nx 5\n");
    let ends = scratch.drive(&mut plugin);
    assert!(ran_for_key(&ends["u"], &output("b"), "x"), "{ends:?}");
    scratch.write("m.in", "import a\nimport c\nimport b\n");
    let ends = scratch.drive(&mut plugin);
    let ran_for_x = |end: &End| ran_for_key(end, &output("a"), "x") || ran_for_key(end, &output("b"), "x");
    assert!(ran_for_x(&ends["u"]), "{ends:?}");
}

#[test]
fn a_run_that_used_the_list_itself() {
    let (scratch, language) = (three(), Language::default());
    language.uses_list.set(true);
    let mut plugin = language.plugin(&scratch);
    runs_then_keeps(&scratch, &mut plugin);
    // What it did not use changes: the list is the same.
    scratch.write("a.in", "x 1\ny 2\n");
    assert_eq!(scratch.drive(&mut plugin)["u"], KEPT);
    // One joins that gives no name.
    scratch.write("d.in", "");
    scratch.write("c.in", "import d\nw 1\n");
    let ends = scratch.drive(&mut plugin);
    assert!(ran_for_all(&ends["u"], &output("d")), "{ends:?}");
}

#[test]
fn a_keep_and_then_a_change_that_undoes_or_repeats_it() {
    for forgets_notes in [false, true] {
        let (scratch, language) = (three(), Language::default());
        let mut plugin = language.plugin(&scratch);
        runs_then_keeps(&scratch, &mut plugin);
        let mut drive = |lines: &str| {
            scratch.write("a.in", lines);
            let end = scratch.drive(&mut plugin).remove("u").unwrap();
            if forgets_notes {
                let notes = names(&scratch.store_dir());
                let notes: Vec<_> =
                    notes.iter().filter(|name| name.starts_with("keeps-") || name.starts_with("differs-")).collect();
                notes.into_iter().for_each(|name| fs::remove_file(scratch.store_dir().join(name)).unwrap());
            }
            end
        };
        assert_eq!(drive("x 1\ny 2\n"), KEPT);
        assert_eq!(drive("x 1\ny 1\n"), KEPT);
        assert_eq!(drive("x 1\ny 2\n"), KEPT);
        assert!(ran_for_key(&drive("x 2\ny 2\n"), &output("a"), "x"));
        // The older record holds again.
        assert_eq!(drive("x 1\ny 3\n"), KEPT);
        assert_eq!(drive("x 2\ny 3\n"), KEPT);
        assert!(ran_for_key(&drive("y 3\n"), &output("a"), "x"));
    }
}

#[test]
fn the_plug_in_is_asked_once_for_each_two_answers() {
    let (scratch, language) = (three(), Language::default());
    for user in ["v", "w"] {
        scratch.write(&format!("{user}.use"), "import b\ny\n");
    }
    let mut plugin = language.plugin(&scratch);
    runs_then_keeps(&scratch, &mut plugin);
    scratch.write("a.in", "x 1\ny 1\nz 1\n");
    assert_eq!(scratch.drive(&mut plugin)["w"], KEPT);
    assert_eq!(plugin.compared.borrow().len(), 1);
    // Another engine takes the note of the keep, and asks nothing.
    assert_eq!(scratch.drive(&mut plugin)["w"], KEPT);
    let keeps = names(&scratch.store_dir()).into_iter().find(|name| name.starts_with("keeps-")).unwrap();
    fs::remove_file(scratch.store_dir().join(keeps)).unwrap();
    // Without it, it takes what the plug-in said before.
    assert_eq!(scratch.drive(&mut plugin)["w"], KEPT);
    assert_eq!(plugin.compared.borrow().len(), 1);
}

#[test]
fn an_output_that_is_made_again_in_the_same_run() {
    let (scratch, language) = (three(), Language::default());
    let mut plugin = language.plugin(&scratch);
    let mut engine = scratch.engine(&mut plugin);
    drive(&mut engine, &[], 1).unwrap();
    scratch.write("a.in", "x 1\ny 2\n");
    assert_eq!(drive(&mut engine, &[], 1).unwrap()["u"], KEPT);
    scratch.write("a.in", "x 2\ny 2\n");
    let ends = drive(&mut engine, &[], 1).unwrap();
    assert!(ran_for_key(&ends["u"], &output("a"), "x"), "{ends:?}");
}

#[test]
fn an_output_that_someone_changes_while_units_run() {
    let (scratch, language) = (three(), Language::default());
    let mut plugin = language.plugin(&scratch);
    plugin.run = Box::new(|unit| {
        let ran = language.run(&scratch, unit);
        if unit == "u" {
            scratch.write("out/a", "x 3\n");
        }
        ran
    });
    scratch.drive(&mut plugin);
    let ends = scratch.drive(&mut plugin);
    assert!(ran_without(&ends["u"], "incomplete/changed", "changed while it ran"), "{ends:?}");
}

/// As when many units write beside each other for the first time.
#[test]
fn a_directory_of_what_it_sees_gets_other_files_while_it_runs() {
    let (scratch, language) = (three(), Language::default());
    let mut plugin = language.plugin(&scratch);
    plugin.run = Box::new(|unit| {
        let ran = language.run(&scratch, unit);
        match unit {
            "a" => {
                scratch.write("out/deep/a", &scratch.read("out/a"));
                with_path(ran, "names", "out/deep/a")
            }
            "u" => {
                scratch.write("out/deep/more", "");
                scratch.write("out/more", "");
                ran
            }
            _ => ran,
        }
    });
    runs_then_keeps(&scratch, &mut plugin);
}

#[test]
fn a_unit_that_sees_a_module_in_another_way() {
    let scratch = Scratch::new();
    scratch.write("m", "all 1\nopen 1\n");
    let way = Cell::new("all");
    // The answer is the same for both ways, and what each gives is not.
    let sees = || Seen::Got(own(&format!("m for {}", way.get()), "m"), Answer::Found("same".to_owned()));
    let units = || vec![Unit { sees: Some(vec![sees()]), ..unit("u") }];
    let answer = |_: Option<&str>, asked: &Question| match asked {
        Question::Units(None) => value(json!(units())),
        _ => yes(asked),
    };
    let run = |name: &str| {
        let used = Some(Used { keys: vec![(vec![NAMES], vec![key("all")])], list: false });
        Ran { used, ..done(name, Vec::new()) }
    };
    let mut plugin = Closures::new(Vec::new(), answer, run);
    plugin.differs = Box::new(|two| {
        let Question::Own(kind, _) = &two.question else { panic!("{two:?}") };
        let names = if kind == "m for all" { vec![key("all"), key("open")] } else { vec![key("open")] };
        Some(vec![(vec![NAMES], names)])
    });
    runs_then_keeps(&scratch, &mut plugin);
    way.set("open");
    let ends = scratch.drive(&mut plugin);
    assert!(ran_for_key(&ends["u"], &own("m for all", "m"), "all"), "{ends:?}");
}

#[test]
fn a_repaired_plug_in_does_not_find_what_the_old_one_said() {
    let (scratch, language) = (three(), Language::default());
    language.forgets.set(true);
    let mut plugin = language.plugin(&scratch);
    runs_then_keeps(&scratch, &mut plugin);
    scratch.write("a.in", "y 1\n");
    assert_eq!(scratch.drive(&mut plugin)["u"], KEPT, "the planted fault");
    language.forgets.set(false);
    assert_eq!(scratch.drive(&mut plugin)["u"], KEPT, "the note of the faulty one");
    let mut repaired = language.plugin(&scratch);
    repaired.version = "2";
    scratch.write("a.in", "x 1\ny 1\n");
    assert!(ran_without(&scratch.drive(&mut repaired)["u"], "version", "closures 1 made it"));
    // The old one said of these two answers that they do not differ.
    scratch.write("a.in", "y 1\n");
    let ends = scratch.drive(&mut repaired);
    assert!(ran_for_key(&ends["u"], &output("a"), "x"), "{ends:?}");
}

#[test]
fn files_of_the_project_that_it_sees_in_part() {
    let (scratch, language) = (three(), Language::default());
    language.sees_files.set(true);
    let mut plugin = language.plugin(&scratch);
    runs_then_keeps(&scratch, &mut plugin);
    scratch.write("a.in", "x 1\ny 2\n");
    assert_eq!(scratch.drive(&mut plugin)["u"], KEPT);
    scratch.write("a.in", "x 1\n");
    assert_eq!(scratch.drive(&mut plugin)["u"], KEPT);
    scratch.write("a.in", "y 2\n");
    let ends = scratch.drive(&mut plugin);
    assert!(ran_for_key(&ends["u"], &file("a.in"), "x"), "{ends:?}");
}

/// What it sees in part is a path that leads through a file, or a file that it may not read. There is no content that could be
/// kept to compare it later. The run ends well, the unit is kept while that stays so, and it runs once a file is there.
#[test]
fn a_file_that_it_sees_in_part_and_that_has_no_content() {
    let scratch = Scratch::new();
    scratch.write("between", "a file");
    scratch.write("shut", "1");
    fs::set_permissions(scratch.path("shut"), fs::Permissions::from_mode(0o000)).unwrap();
    // Rights do not bind root.
    let paths = ["between/x", "shut"].map(file);
    let mut sees = unit("u");
    sees.sees = Some(paths.iter().cloned().map(Seen::Asked).collect());
    let run = |name: &str| {
        let mut ran = done(name, Vec::new());
        ran.used = Some(Used { keys: vec![(vec![NAMES], vec![key("x")])], list: false });
        ran
    };
    let mut plugin = Closures::new(vec![sees], |_, asked| yes(asked), run);
    runs_then_keeps(&scratch, &mut plugin);
    fs::remove_file(scratch.path("between")).unwrap();
    scratch.write("between/x", "1");
    let ends = scratch.drive(&mut plugin);
    assert!(ran_for_all(&ends["u"], &paths[0]), "{ends:?}");
    assert_eq!(scratch.drive(&mut plugin)["u"], KEPT);
    // Again as it was: the record of the first run holds.
    fs::remove_dir_all(scratch.path("between")).unwrap();
    scratch.write("between", "a file");
    assert_eq!(scratch.drive(&mut plugin)["u"], KEPT);
    // Nothing on the way is another answer than a file on the way.
    fs::remove_file(scratch.path("between")).unwrap();
    let ends = scratch.drive(&mut plugin);
    assert!(ran_for_all(&ends["u"], &paths[0]), "{ends:?}");
}

#[test]
fn a_file_that_it_sees_in_part_and_that_changes_while_it_runs() {
    let (scratch, language) = (three(), Language::default());
    language.sees_files.set(true);
    let mut plugin = language.plugin(&scratch);
    plugin.run = Box::new(|unit| {
        let ran = language.run(&scratch, unit);
        if unit == "u" {
            scratch.write("a.in", "x 1\ny 5\n");
        }
        ran
    });
    scratch.drive(&mut plugin);
    let ends = scratch.drive(&mut plugin);
    assert!(ran_without(&ends["u"], "incomplete/unsure", "may have changed while it ran"), "{ends:?}");
}

#[test]
fn a_list_that_nobody_gives_or_that_names_itself() {
    for sees in ["nobody", "round"] {
        let scratch = Scratch::new();
        let view = |name: &str| Seen::Asked(Question::View(name.to_owned()));
        let round = BTreeMap::from([("round".to_owned(), vec![view("round")])]);
        let units = vec![Unit { sees: Some(vec![view(sees)]), views: round, ..unit("u") }];
        let mut plugin = Closures::new(units, |_, asked| yes(asked), |name| done(name, Vec::new()));
        scratch.drive(&mut plugin);
        let ends = scratch.drive(&mut plugin);
        assert!(ran_without(&ends["u"], "incomplete/view", "nobody knows what it"), "{ends:?}");
    }
}

#[test]
fn a_unit_that_says_what_it_used_and_sees_nothing() {
    let scratch = Scratch::new();
    let run = |name: &str| Ran { used: Some(Used::default()), ..done(name, Vec::new()) };
    let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
    let error = drive(&mut scratch.engine(&mut plugin), &[], 1).unwrap_err().to_string();
    assert!(error.contains("it sees nothing in part"), "{error}");
}

#[test]
fn a_unit_that_begins_or_ends_to_see_something() {
    let (scratch, language) = (three(), Language::default());
    let mut plugin = language.plugin(&scratch);
    let mut sees = true;
    for _ in 0..2 {
        plugin.answer = Box::new(move |_, _| Given::Answer(Answer::Unknown));
        let all = language.units(&scratch);
        plugin.units = all.into_iter().map(|one| if sees { one } else { Unit { sees: None, ..one } }).collect();
        plugin.answer = Box::new(|_, asked| yes(asked));
        language.says_nothing.set(!sees);
        let ends = scratch.drive(&mut plugin);
        assert!(matches!(ends["u"], End::Ran(..)), "{ends:?}");
        assert_eq!(scratch.drive(&mut plugin)["u"], KEPT);
        sees = !sees;
    }
}

#[test]
fn what_records_name_outlives_the_cleaning_of_the_store() {
    let (scratch, language) = (three(), Language::default());
    let mut plugin = language.plugin(&scratch);
    runs_then_keeps(&scratch, &mut plugin);
    scratch.write("a.in", "x 1\ny 2\n");
    assert_eq!(scratch.drive(&mut plugin)["u"], KEPT);
    let mut store = scratch.store();
    let views = || names(&scratch.store_dir().join("views"));
    let before = views();
    store.collect(std::time::Duration::from_secs(1000), incremental::store::LOOKED_AT).unwrap();
    assert_eq!(views(), before);
    scratch.write("a.in", "x 1\ny 3\n");
    assert_eq!(scratch.drive(&mut plugin)["u"], KEPT);
}

/// The lists of a record go with it, but only a day after they were written: the record that names one may still be written.
#[test]
fn a_list_goes_with_the_last_record_that_names_it() {
    let (scratch, language) = (three(), Language::default());
    let mut plugin = language.plugin(&scratch);
    runs_then_keeps(&scratch, &mut plugin);
    let dir = scratch.store_dir().join("views");
    let before = names(&dir);
    let left_where = |is_lost: bool| {
        scratch.store().drop_lost(&mut |_, _| is_lost).unwrap();
        names(&dir)
    };
    let all: Vec<_> = before.iter().map(|name| dir.join(name)).collect();
    let now = std::time::SystemTime::now();
    long_ago(&all.iter().collect::<Vec<_>>());
    assert_eq!((left_where(false), before.is_empty()), (before.clone(), false));
    for list in &all {
        std::fs::File::options().append(true).open(list).unwrap().set_modified(now).unwrap();
    }
    assert_eq!(left_where(true), before);
    assert!(names(&scratch.store_dir().join("records")).is_empty());
    long_ago(&all.iter().collect::<Vec<_>>());
    assert_eq!(left_where(true), [""; 0]);
}

const OLD: [&str; 2] = ["records", "views"];

/// Settles all units with an engine that keeps one result of each. What is in these parts of its store was used last 40 days ago.
fn drive_small(scratch: &Scratch, engine: &mut Engine, old: &[&str]) -> BTreeMap<String, End> {
    engine.keep_within(Limits { newest: 1, days: 90 });
    for part in old {
        let dir = scratch.store_dir().join(part);
        let all: Vec<_> = names(&dir).iter().map(|name| dir.join(name)).collect();
        long_ago(&all.iter().collect::<Vec<_>>());
    }
    drive(engine, &[], 4).unwrap()
}

/// The first result of `u` goes, and its list with it. That stands in one file with the list of `b`, which the second result
/// still sees.
#[test]
fn a_list_stays_that_one_which_is_in_use_names() {
    let (scratch, language) = (three(), Language::default());
    let mut plugin = language.plugin(&scratch);
    scratch.drive(&mut plugin);
    scratch.write("c.in", "w 1\nx 7\n");
    let ends = drive_small(&scratch, &mut scratch.engine(&mut plugin), &OLD);
    assert!(matches!(ends["u"], End::Ran(..)), "{ends:?}");
    assert_eq!(scratch.store().older("u").len(), 0);
    scratch.write("a.in", "x 1\ny 2\n");
    assert_eq!(scratch.drive(&mut plugin)["u"], KEPT);
}

/// `u` is kept over another list, which only the file of findings names. It stays while a result of another unit goes.
#[test]
fn a_list_stays_that_a_finding_names() {
    let (scratch, language) = (three(), Language::default());
    scratch.write("v.use", "import c\nw\n");
    let mut plugin = language.plugin(&scratch);
    scratch.drive(&mut plugin);
    scratch.write("a.in", "x 1\ny 2\n");
    assert_eq!(scratch.drive(&mut plugin)["u"], KEPT);
    let views = || names(&scratch.store_dir().join("views"));
    let before = views();
    scratch.write("v.use", "import c\nw\nx\n");
    let ends = drive_small(&scratch, &mut scratch.engine(&mut plugin), &OLD);
    assert!(matches!(ends["v"], End::Ran(..)), "{ends:?}");
    assert_eq!(scratch.store().older("v").len(), 0);
    assert!(before.len() > 1 && before.iter().all(|name| views().contains(name)), "{before:?} {:?}", views());
}

/// The result that names a list can be written after it. So a list of today stays, though no result names it.
#[test]
fn a_new_list_stays() {
    let (scratch, language) = (three(), Language::default());
    let mut plugin = language.plugin(&scratch);
    scratch.drive(&mut plugin);
    let before = names(&scratch.store_dir().join("views"));
    scratch.write("a.in", "x 2\ny 1\n");
    scratch.write("c.in", "w 2\n");
    drive_small(&scratch, &mut scratch.engine(&mut plugin), &["records"]);
    assert_eq!(scratch.store().older("u").len(), 0);
    let after = names(&scratch.store_dir().join("views"));
    assert!(!before.is_empty() && before.iter().all(|name| after.contains(name)), "{before:?} {after:?}");
}

/// All lists of the first result go. Then the same engine sees them again, and writes them again.
#[test]
fn a_list_that_went_is_written_again() {
    let (scratch, language) = (three(), Language::default());
    let mut plugin = language.plugin(&scratch);
    let mut engine = scratch.engine(&mut plugin);
    drive_small(&scratch, &mut engine, &OLD);
    let first = names(&scratch.store_dir().join("views"));
    let write = |a: &str, c: &str| {
        scratch.write("a.in", a);
        scratch.write("c.in", c);
    };
    write("x 2\ny 1\n", "w 2\n");
    drive_small(&scratch, &mut engine, &OLD);
    let second = names(&scratch.store_dir().join("views"));
    assert!(first.iter().all(|name| !second.contains(name)), "{first:?} {second:?}");
    write("x 1\ny 1\n", "w 1\n");
    let ends = drive_small(&scratch, &mut engine, &OLD);
    assert!(matches!(ends["u"], End::Ran(..)), "{ends:?}");
    drop(engine);
    scratch.write("a.in", "x 1\ny 2\n");
    assert_eq!(scratch.drive(&mut plugin)["u"], KEPT);
}

/// A small generator of numbers that is the same in each run.
struct Dice(u64);

impl Dice {
    fn roll(&mut self, sides: usize) -> usize {
        self.0 = self.0.wrapping_mul(6_364_136_223_846_793_005).wrapping_add(1_442_695_040_888_963_407);
        usize::try_from((self.0 >> 33) % u64::try_from(sides).unwrap()).unwrap()
    }
}

/// Changes a project at random many times. Gives how many units were kept over another list, and the first that was kept and
/// whose output is not what a run gives now. Where it counts what goes, the store is kept small ([`Engine::keep_within`]), and its
/// files were used last at random times: it counts the files of records and those of lists that went.
///
/// [`Engine::keep_within`]: incremental::engine::Engine::keep_within
fn at_random(seed: u64, language: &Language, mut gone: Option<&mut [usize; 2]>) -> (usize, Option<String>) {
    const MODULES: [&str; 6] = ["a", "b", "c", "d", "e", "f"];
    const NAMES: [&str; 8] = ["m", "n", "o", "p", "q", "r", "s", "t"];
    let mut dice = Dice(seed);
    let scratch = Scratch::new();
    // For each module what it imports and gives. A module imports only those before it.
    let mut modules: Vec<(Vec<usize>, BTreeMap<usize, usize>)> = Vec::new();
    for place in 0..MODULES.len() {
        let imports = (0..place).filter(|_| dice.roll(3) == 0).collect();
        modules.push((imports, (0..NAMES.len()).filter(|_| dice.roll(3) == 0).map(|name| (name, 1)).collect()));
    }
    for user in 0..4 {
        let imports: String =
            (0..MODULES.len()).filter(|_| dice.roll(2) == 0).map(|one| format!("import {}\n", MODULES[one])).collect();
        let uses: String =
            (0..NAMES.len()).filter(|_| dice.roll(3) == 0).map(|one| format!("{}\n", NAMES[one])).collect();
        scratch.write(&format!("u{user}.use"), &format!("{imports}{uses}"));
    }
    let write = |place: usize, module: &(Vec<usize>, BTreeMap<usize, usize>)| {
        let imports = module.0.iter().map(|one| format!("import {}\n", MODULES[*one]));
        let given = module.1.iter().map(|(name, is)| format!("{} {is}\n", NAMES[*name]));
        scratch.write(&format!("{}.in", MODULES[place]), &imports.chain(given).collect::<String>());
    };
    modules.iter().enumerate().for_each(|(place, module)| write(place, module));
    let mut plugin = language.plugin(&scratch);
    let mut kept = 0;
    for _ in 0..25 {
        for _ in 0..=dice.roll(2) {
            let place = dice.roll(MODULES.len());
            let module = &mut modules[place];
            let name = dice.roll(NAMES.len());
            match dice.roll(6) {
                0 => drop(module.1.remove(&name)),
                1 | 2 => drop(module.1.insert(name, dice.roll(3))),
                3 if place > 0 => {
                    let import = dice.roll(place);
                    if module.0.contains(&import) {
                        module.0.retain(|one| *one != import)
                    } else {
                        module.0.push(import)
                    }
                }
                4 => module.0.reverse(),
                _ => {}
            }
            write(place, &modules[place]);
        }
        if dice.roll(4) == 0 && scratch.store_dir().exists() {
            let notes = names(&scratch.store_dir())
                .into_iter()
                .filter(|name| name.starts_with("keeps-") || name.starts_with("differs-"));
            notes.for_each(|name| fs::remove_file(scratch.store_dir().join(name)).unwrap());
        }
        let parts = ["records", "views"].map(|part| scratch.store_dir().join(part));
        let there = || parts.each_ref().map(|dir| if dir.exists() { names(dir) } else { Vec::new() });
        for (dir, names) in parts.iter().zip(there()).filter(|_| gone.is_some()) {
            for name in names {
                let used = SystemTime::now() - Duration::from_secs([0, 3, 40][dice.roll(3)] * 24 * 60 * 60);
                fs::File::options().append(true).open(dir.join(name)).unwrap().set_modified(used).unwrap();
            }
        }
        let before = there();
        let mut engine = scratch.engine(&mut plugin);
        if gone.is_some() {
            engine.keep_within(Limits { newest: 1, days: 30 });
        }
        let ends = drive(&mut engine, &[], 4).unwrap();
        if let Some(gone) = &mut gone {
            let went = before
                .into_iter()
                .zip(there())
                .map(|(before, now)| before.iter().filter(|one| !now.contains(one)).count());
            gone.iter_mut().zip(went).for_each(|(gone, went)| *gone += went);
        }
        for user in 0..4 {
            let user = format!("u{user}");
            let found = Language::look(&scratch, &user);
            let outputs = engine.outputs(&user).unwrap();
            let incremental::message::Kept::Text(given) = &outputs["found"] else { panic!("{outputs:?}") };
            if *given != found {
                return (
                    kept,
                    Some(format!("{user} ended as {:?} with {given}, and a run gives {found}", ends[&user])),
                );
            }
            kept += usize::from(ends[&user] == KEPT);
        }
    }
    (kept, None)
}

#[test]
fn whatever_changes_a_kept_output_is_what_a_run_gives() {
    let all = |forgets: bool| {
        std::thread::scope(|scope| {
            let one = |seed| {
                let language = Language { forgets: Cell::new(forgets), ..Language::default() };
                at_random(seed, &language, None)
            };
            let threads: Vec<_> = (0..16).map(|seed| scope.spawn(move || one(seed))).collect();
            threads.into_iter().map(|thread| thread.join().unwrap()).collect::<Vec<_>>()
        })
    };
    let ends = all(false);
    assert!(ends.iter().all(|(_, wrong)| wrong.is_none()), "{ends:?}");
    let kept: usize = ends.iter().map(|(kept, _)| kept).sum();
    assert!(kept > 500, "only {kept} were kept, so this shows little");
    // One that says nothing of what is lost is found.
    assert!(all(true).iter().any(|(_, wrong)| wrong.is_some()));
}

/// The same where each run takes old records out of the store, and the lists that none names any more.
#[test]
fn whatever_changes_a_kept_output_is_right_also_where_the_store_is_kept_small() {
    let one = |seed| {
        let mut gone = [0; 2];
        let (kept, wrong) = at_random(seed, &Language::default(), Some(&mut gone));
        (kept, gone, wrong)
    };
    let ends: Vec<_> = std::thread::scope(|scope| {
        let threads: Vec<_> = (0..16).map(|seed| scope.spawn(move || one(seed))).collect();
        threads.into_iter().map(|thread| thread.join().unwrap()).collect()
    });
    assert!(ends.iter().all(|(.., wrong)| wrong.is_none()), "{ends:?}");
    let sum = |of: fn(&(usize, [usize; 2], Option<String>)) -> usize| ends.iter().map(of).sum::<usize>();
    let seen = [sum(|one| one.0), sum(|one| one.1[0]), sum(|one| one.1[1])];
    assert!(seen.iter().zip([400, 100, 100]).all(|(count, least)| *count >= least), "this shows little: {seen:?}");
}

#[test]
fn a_unit_that_sees_an_empty_list_which_something_joins() {
    let (scratch, language) = (Scratch::new(), Language::default());
    scratch.write("a.in", "x 1\n");
    for user in ["u", "v"] {
        scratch.write(&format!("{user}.use"), if user == "u" { "x\n" } else { "y\n" });
    }
    let sees = Cell::new(false);
    let units = || {
        let units = language.units(&scratch).into_iter();
        let joins = |one: Unit| {
            let sees = Some(vec![Seen::Asked(Question::View("a".to_owned()))]);
            Unit { sees, ..needs(&one.unit, &["a"]) }
        };
        units.map(|one| if sees.get() && one.sees.is_some() { joins(one) } else { one }).collect::<Vec<_>>()
    };
    let mut plugin = language.plugin(&scratch);
    plugin.answer = Box::new(|_, asked| match asked {
        Question::Units(None) => value(json!(units())),
        _ => yes(asked),
    });
    runs_then_keeps(&scratch, &mut plugin);
    sees.set(true);
    let ends = scratch.drive(&mut plugin);
    assert!(ran_for_key(&ends["u"], &output("a"), "x"), "{ends:?}");
    assert_eq!(ends["v"], KEPT);
}

/// A question about all that a unit sees at once: do two modules give one name? The answer rests on the lists, so nobody asks
/// it again while they are the same.
#[test]
fn an_answer_that_rests_on_a_list() {
    let (scratch, language) = (three(), Language::default());
    let twice = own("given twice", "u");
    let count = || {
        let modules = seen(&scratch, "u.use");
        let names = modules.iter().flat_map(|one| given(&scratch.path(&format!("{one}.in"))).into_keys());
        let mut names: Vec<String> = names.collect();
        names.sort();
        names.windows(2).filter(|two| two[0] == two[1]).count().to_string()
    };
    let views = ["b", "c"].map(|name| Question::View(name.to_owned()));
    let mut plugin = language.plugin(&scratch);
    plugin.answer = Box::new(|_, asked| match asked {
        Question::Units(None) => value(json!(language.units(&scratch))),
        Question::Asks(unit) if unit == "u" => value(json!({"asks": [twice], "complete": "no"})),
        _ if *asked == twice => layer(&count(), &views),
        _ => yes(asked),
    });
    runs_then_keeps(&scratch, &mut plugin);
    let before = plugin.times(&twice);
    assert_eq!(scratch.drive(&mut plugin)["u"], KEPT);
    assert_eq!(plugin.times(&twice), before);
    // A name that `u` did not use, and that no other module gives.
    scratch.write("a.in", "x 1\ny 1\nq 1\n");
    assert_eq!(scratch.drive(&mut plugin)["u"], KEPT);
    assert_eq!(plugin.times(&twice), before + 1);
    // The same, and `c` gives it too.
    scratch.write("a.in", "x 1\ny 1\nw 1\n");
    assert!(ran_for(&scratch.drive(&mut plugin)["u"], &twice));
}

/// Every file that says what a run saw and used, or that saves a question about it, with one byte changed at many places: the
/// unit runs, or is kept rightly.
#[test]
fn a_damaged_file_of_lists_keys_or_notes_lets_nothing_be_kept_wrongly() {
    let (scratch, language) = (three(), Language::default());
    let mut plugin = language.plugin(&scratch);
    runs_then_keeps(&scratch, &mut plugin);
    scratch.write("a.in", "x 1\ny 2\n");
    assert_eq!(scratch.drive(&mut plugin)["u"], KEPT);
    let store = scratch.store_dir();
    let views = names(&store.join("views")).into_iter().map(|name| format!("views/{name}"));
    let notes = names(&store).into_iter().filter(|name| name.starts_with("keeps-") || name.starts_with("differs-"));
    let keys = scratch.store().records("u").iter().filter_map(|record| record.sees.clone()?.keys).collect::<Vec<_>>();
    let keys = keys.into_iter().map(|name| format!("objects/{name}"));
    let files: Vec<String> = views.chain(notes).chain(keys).collect();
    assert!(files.len() >= 5, "{files:?}");
    let old = scratch.path("").parent().unwrap().join("old");
    let copy = |from: &Path, to: &Path| {
        let _ = fs::remove_dir_all(to);
        assert!(std::process::Command::new("cp").arg("-a").args([from, to]).status().unwrap().success());
    };
    copy(&store, &old);
    let (mut kept, mut ran) = (0, 0);
    for name in files {
        let whole = fs::read(old.join(&name)).unwrap();
        for at in (0..whole.len()).step_by(whole.len() / 5 + 1) {
            for (lines, is_same) in [("x 1\ny 3\n", true), ("y 2\n", false)] {
                copy(&old, &store);
                let mut bytes = whole.clone();
                bytes[at] ^= 1;
                fs::write(store.join(&name), bytes).unwrap();
                scratch.write("a.in", lines);
                let end = scratch.drive(&mut plugin).remove("u").unwrap();
                assert!(is_same || matches!(end, End::Ran(..)), "{name} at {at}: {end:?}");
                kept += usize::from(end == KEPT);
                ran += usize::from(is_same && end != KEPT);
            }
        }
    }
    assert!(kept > 0 && ran > 0, "{kept} kept and {ran} ran: a damage has to be seen, and must not end all reuse");
}

/// Without the lists nobody can say what is another one now, so whoever sees anything else than its run did runs.
#[test]
fn a_unit_whose_lists_the_store_lost_runs_once_what_it_sees_changes() {
    let (scratch, language) = (three(), Language::default());
    let mut plugin = language.plugin(&scratch);
    runs_then_keeps(&scratch, &mut plugin);
    let views = scratch.store_dir().join("views");
    let lists = names(&views);
    assert!(!lists.is_empty());
    lists.iter().for_each(|name| fs::remove_file(views.join(name)).unwrap());
    assert_eq!(scratch.drive(&mut plugin)["u"], KEPT);
    scratch.write("a.in", "x 1\ny 2\n");
    let ends = scratch.drive(&mut plugin);
    assert!(ran_without(&ends["u"], "view", "the store does not have the list of what it saw"), "{ends:?}");
}

#[test]
fn an_answer_in_the_list_that_nobody_knows() {
    let scratch = Scratch::new();
    let units = || vec![Unit { sees: Some(vec![Seen::Got(own("m", "m"), Answer::Unknown)]), ..unit("u") }];
    let answer = |_: Option<&str>, asked: &Question| match asked {
        Question::Units(None) => value(json!(units())),
        _ => yes(asked),
    };
    let run = |name: &str| {
        let used = Some(Used { keys: vec![(vec![NAMES], vec![key("x")])], list: false });
        Ran { used, ..done(name, Vec::new()) }
    };
    let mut plugin = Closures::new(Vec::new(), answer, run);
    scratch.drive(&mut plugin);
    let ends = scratch.drive(&mut plugin);
    assert!(matches!(ends["u"], End::Ran(..)), "{ends:?}");
}

/// `m` is made from `m.in` by the unit `g`, and `u` sees the plug-in's own answer about it, which rests on it. The list is given
/// before `g` runs, and `u` is decided with the answer after it.
#[test]
fn an_answer_of_the_plug_in_that_a_unit_of_the_same_run_makes_again() {
    let scratch = Scratch::new();
    scratch.write("m.in", "1");
    let of_m = || own("names of", "m");
    let units = || {
        let u = Unit { sees: Some(vec![Seen::Asked(of_m())]), ..needs("u", &["g"]) };
        value(json!([unit("g"), u]))
    };
    let answer = |_: Option<&str>, asked: &Question| match asked {
        Question::Units(None) => units(),
        Question::Own(..) if *asked == of_m() => {
            layer(&fs::read_to_string(scratch.path("m")).unwrap_or_default(), &[file("m")])
        }
        _ => yes(asked),
    };
    let run = |name: &str| {
        if name == "g" {
            scratch.write("m", &scratch.read("m.in"));
            return with_path(done(name, vec![Asked::Alone(file("m.in"))]), "m", "m");
        }
        Ran { used: Some(Used { keys: vec![(vec![NAMES], vec![key("x")])], list: false }), ..done(name, Vec::new()) }
    };
    let mut plugin = Closures::new(Vec::new(), answer, run);
    plugin.differs = Box::new(|_| Some(vec![(vec![NAMES], vec![key("x")])]));
    runs_then_keeps(&scratch, &mut plugin);
    scratch.write("m.in", "2");
    let ends = scratch.drive(&mut plugin);
    assert!(ran_for_key(&ends["u"], &of_m(), "x"), "{ends:?}");
}

/// The tool looks for `x` in two directories. That it was not in the first is a question like any other, also for a run that
/// says what it used of its list.
#[test]
fn a_file_that_comes_into_a_directory_that_the_tool_searched() {
    let (scratch, language, comes) = (three(), Language::default(), Cell::new(true));
    let mut plugin = language.plugin(&scratch);
    scratch.write("second/x", "");
    plugin.run = Box::new(|unit| {
        let mut ran = language.run(&scratch, unit);
        if unit == "u" {
            ran.asked.extend([Asked::Got(file("first/x"), Answer::Absent), Asked::Alone(file("second/x"))]);
            if comes.get() {
                scratch.write("first/x", "");
            }
        }
        ran
    });
    scratch.drive(&mut plugin);
    comes.set(false);
    let ends = scratch.drive(&mut plugin);
    assert!(ran_for(&ends["u"], &file("first/x")), "{ends:?}");
}
