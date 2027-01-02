//! What a compile asked of its imports, against what they give now: one that asked for something that is another thing now
//! compiles again, and one that asked for anything else is kept.
#![allow(missing_docs)]

mod records;

use incremental::views;
use leanplug::contrib::{self, UNVOUCHED, field, flag, kind, view};
use leanplug::keys::{self, through};
use leanplug::rule::{self, Uses};
use records::world::{Between, Chance, LOADED, PRIVATE, PROVIDER, World, between, questions};
use records::{Asked, Constant, Init, Module, Question, Rows, digest, plain, put, with_header};
use std::collections::{BTreeMap, BTreeSet};

/// A constant that is private to the module `A`.
const HIDDEN: &str = "_private.A.0.A.x";

/// Questions about a module `A`, each asked by a compile of its own.
fn asks() -> Vec<(&'static str, Question)> {
    let none = field::NONE;
    let under = |last, question: Question| Question { last, ..question };
    vec![
        ("x", Question::new(kind::CONST, 1, PRIVATE, "A.x")),
        ("x exactly", Question::new(kind::CONST, 2, PRIVATE, "A.x")),
        ("value of x", Question::new(kind::CONST, 3, PRIVATE, "A.x")),
        ("type of x", Question::new(kind::CONST, 4, PRIVATE, "A.x")),
        ("who has x", Question::new(kind::RESOLVE, none, PROVIDER, "A.x")),
        ("whether x has code", Question::new(kind::RESOLVE, none, through::IR, "A.x")),
        ("hidden x", Question::new(kind::RESOLVE, none, PROVIDER, HIDDEN)),
        ("y", Question::new(kind::CONST, 1, PRIVATE, "A.y")),
        ("new", Question::new(kind::CONST, 1, PRIVATE, "A.new")),
        ("who has new", Question::new(kind::RESOLVE, none, PROVIDER, "A.new")),
        ("whether new has code", Question::new(kind::RESOLVE, none, through::IR, "A.new")),
        ("x._sunfold", under("_sunfold", Question::new(kind::RESOLVE, none, PROVIDER, "A.x"))),
        ("x._unsafe_rec", under("_unsafe_rec", Question::new(kind::RESOLVE, none, PROVIDER, "A.x"))),
        ("x.casesOn", under("casesOn", Question::new(kind::CONST, 1, PRIVATE, "A.x"))),
        ("x.casesOn by its name", Question::new(kind::CONST, 1, PRIVATE, "A.x.casesOn")),
        ("namespace A", Question::new(kind::NAMESPACE, none, LOADED, "A")),
        ("namespace N", Question::new(kind::NAMESPACE, none, LOADED, "N")),
        ("entry of x", Question::new(kind::ENTRY, none, LOADED, "A.x").first("map")),
        ("entries of x anywhere", Question::new(kind::ENTRY, field::PROVIDERS, LOADED, "A.x").first("map")),
        ("search of x", Question::new(kind::ENTRY, field::FIND, LOADED, "A.x").first("map")),
        ("whether a search finds x", Question::new(kind::ENTRY, field::CONTAINS, LOADED, "A.x").first("map")),
        ("search of y", Question::new(kind::ENTRY, field::FIND, LOADED, "A.y").first("map")),
        ("another entry of x", Question::new(kind::ENTRY, none, LOADED, "A.x").first("tag")),
        ("scope", Question::new(kind::SCOPE, none, LOADED, "A").first("map")),
        ("entries of the module", Question::new(kind::MODULE_ENTRIES, none, LOADED, "A").first("map")),
        ("other entries of the module", Question::new(kind::MODULE_ENTRIES, none, LOADED, "A").first("tag")),
        ("its code", Question::new(kind::MODULE_ENTRIES, none, through::IR, "A").first("map")),
        ("extension", Question::new(kind::WHOLE, none, LOADED, "map")),
        ("instances", Question::new(kind::INSTANCES, none, LOADED, "Add")),
        ("code of x", Question::new(kind::CODE, none, LOADED, "A.x")),
        ("copy", Question { words: vec![3, 4], ..Question::new(kind::SPEC, none, LOADED, "") }),
        ("tables", Question::new(kind::TABLES, none, LOADED, "")),
        ("header data", Question::new(kind::HEADER, none, LOADED, "A")),
        ("all constants", Question::new(kind::ALL_CONSTS, none, PRIVATE, "")),
        ("all names", Question::new(kind::ALL_RESOLVED, none, PROVIDER, "")),
        ("x in A", Question::new(kind::EXTRA, field::DECLARATION, LOADED, "A.x").first("A")),
        ("all of A", Question::new(kind::EXTRA, none, LOADED, "A")),
        ("module", Question::new(kind::MODULE, none, through::LIST, "A")),
        ("whether it is a module file", Question::new(kind::MODULE, field::IS_MODULE, through::LIST, "A")),
        ("another module", Question::new(kind::MODULE, none, through::LIST, "B")),
        ("modules under A", Question::new(kind::MODULES_UNDER, field::LIST, through::LIST, "A")),
        ("whether one is under A", Question::new(kind::MODULES_UNDER, field::ANY, through::LIST, "A")),
        ("list of modules", Question::new(kind::MODULES, none, through::LIST, "")),
        ("nothing", Question::new(kind::TOOLCHAIN, none, through::LIST, "")),
    ]
}

/// What a module has in all these tests.
fn some(rows: &mut Rows) {
    rows.constant("A.x", 1);
    rows.constant("A.y", 1);
    rows.namespace("A");
    rows.entry("map", "A.x", 1);
    rows.entry("map", "A.y", 1);
    rows.entry("tag", "A.x", 1);
    rows.array("map", true);
}

/// A key record of these questions, for a compile that saw this module.
fn record(questions: &[Question], then: Option<&Module>) -> Vec<u8> {
    let views = then.into_iter().flat_map(|module| module.views.values());
    let private = views.flat_map(|rows| rows.namespaces.iter().cloned()).collect();
    Asked { questions: questions.iter().cloned().collect(), private, ..Asked::default() }.encode()
}

/// Which of these questions make a compile run again when the module is this one now.
fn again(then: Option<&Module>, now: Option<&Module>) -> BTreeSet<&'static str> {
    let bytes = |module: Option<&Module>| module.map(Module::encode);
    let pairs = vec![rule::differs(bytes(then).as_deref(), bytes(now).as_deref()).ok()];
    let between = Between { pairs, list: then.is_none() != now.is_none(), ..Between::default() };
    let runs = |question: &Question| between.runs(&record(std::slice::from_ref(question), then));
    asks().into_iter().filter(|(_, question)| runs(question)).map(|(name, _)| name).collect()
}

/// The questions with these names, and the one about all of the module, which each change is another answer to.
fn those(names: &[&'static str]) -> BTreeSet<&'static str> {
    names.iter().copied().chain(["all of A"]).collect()
}

/// `some`, and then with one thing more or another one.
fn two(change: impl FnOnce(&mut Rows)) -> (Module, Module) {
    let then = plain("A", some);
    let mut now = then.clone();
    change(now.views.get_mut(&view::PLAIN).unwrap());
    (then, now)
}

#[test]
fn a_constant_that_is_another_one() {
    let digest_of = |at: usize| move |rows: &mut Rows| rows.constants.get_mut("A.x").unwrap().digests[at] = digest(7);
    for (at, name) in ["x", "x exactly", "value of x", "type of x"].into_iter().enumerate() {
        let (then, now) = two(digest_of(at));
        let more: &[_] = match at {
            0 => &["x in A", "all constants"],
            1 => &["all constants"],
            _ => &[],
        };
        assert_eq!(again(Some(&then), Some(&now)), those(&[&[name], more].concat()));
    }
}

#[test]
fn a_constant_that_gets_code() {
    let (then, now) = two(|rows| rows.constants.get_mut("A.x").unwrap().kinds = 3);
    let of_x = ["x", "x exactly", "value of x", "type of x", "who has x", "whether x has code", "all names"];
    let looks = ["entry of x", "search of x", "whether a search finds x", "another entry of x"];
    assert_eq!(again(Some(&then), Some(&now)), those(&[&of_x[..], &looks].concat()));
}

/// All that is asked of a name that a module does not have.
const OF_NEW: [&str; 5] = ["new", "who has new", "whether new has code", "all constants", "all names"];

#[test]
fn a_name_that_was_not_there() {
    let (then, now) = two(|rows| rows.constant("A.new", 1));
    assert_eq!(again(Some(&then), Some(&now)), those(&OF_NEW));
}

#[test]
fn a_name_that_lean_derives() {
    for (name, asked) in [
        ("A.x._sunfold", &["x._sunfold"][..]),
        ("A.x._unsafe_rec", &["x._unsafe_rec"]),
        ("A.x.casesOn", &["x.casesOn", "x.casesOn by its name"]),
    ] {
        let (then, now) = two(|rows| rows.constant(name, 1));
        assert_eq!(again(Some(&then), Some(&now)), those(&[asked, &["all constants", "all names"]].concat()));
    }
}

#[test]
fn a_namespace_that_was_not_there() {
    let (then, now) = two(|rows| rows.namespace("N"));
    assert_eq!(again(Some(&then), Some(&now)), those(&["namespace N"]));
}

/// Whether a compile that was told these answers about the namespace `N` runs again.
fn namespace_again(public: bool, private: bool, then: &Module, now: &Module) -> bool {
    let names = |is: bool| is.then(|| "N".to_owned()).into_iter().collect();
    let questions = [Question::new(kind::NAMESPACE, field::NONE, LOADED, "N")].into();
    let asked = Asked { questions, public: names(public), private: names(private), flags: Vec::new() };
    let pairs = vec![rule::differs(Some(&then.encode()), Some(&now.encode())).ok()];
    Between { pairs, ..Between::default() }.runs(&asked.encode())
}

#[test]
fn a_new_namespace_by_what_was_told_of_it() {
    let (then, now) = two(|rows| rows.namespace("N"));
    assert!(namespace_again(false, false, &then, &now), "there was none");
    // Another module gives it, and this one can only make it public to a file with the header.
    assert!(!namespace_again(false, true, &then, &now), "it was private");
    // Two names with one hash can have two answers.
    assert!(namespace_again(true, true, &then, &now), "it was public");
}

#[test]
fn an_entry_that_is_another_one() {
    let (then, now) = two(|rows| rows.entry("map", "A.x", 2));
    let found = ["entry of x", "entries of x anywhere", "search of x"];
    assert_eq!(again(Some(&then), Some(&now)), those(&found));
    // Several entries of which a search finds the same one.
    let (then, now) = two(|rows| put(&mut rows.entries, ("map".into(), "A.x".into()), (digest(2), Some(digest(1)))));
    assert_eq!(again(Some(&then), Some(&now)), those(&["entry of x", "entries of x anywhere"]));
}

#[test]
fn an_entry_that_was_not_there() {
    let (then, now) = two(|rows| {
        rows.entries.insert(("map".into(), "A.new".into()), (digest(1), None));
    });
    let question = |field| Question::new(kind::ENTRY, field, LOADED, "A.new").first("map");
    let pairs = vec![rule::differs(Some(&then.encode()), Some(&now.encode())).ok()];
    let between = Between { pairs, ..Between::default() };
    for field in [field::NONE, field::PROVIDERS, field::FIND, field::CONTAINS] {
        assert!(between.runs(&record(&[question(field)], Some(&then))), "field {field}");
    }
    assert_eq!(again(Some(&then), Some(&now)), those(&[]));
}

#[test]
fn an_array_of_which_the_record_says_nothing() {
    // Nobody can say what a search finds there, now or then.
    let searches = those(&["search of x", "whether a search finds x", "search of y"]);
    let (then, now) = two(|rows| rows.array("map", false));
    assert_eq!(again(Some(&then), Some(&now)), searches);
    assert_eq!(again(Some(&now), Some(&then)), searches);
    let is_met = |name: &str| {
        let (_, question) = asks().into_iter().find(|(one, _)| *one == name).unwrap();
        uses_unvouched(&question, &now)
    };
    assert!(is_met("search of x") && is_met("search of y") && is_met("whether a search finds x"));
    assert!(!is_met("entry of x") && !is_met("x"));
}

/// Whether the compile used something of this module for which nothing vouches.
fn uses_unvouched(question: &Question, of: &Module) -> bool {
    let asked = record(std::slice::from_ref(question), Some(of));
    let Uses::Keys(used) = rule::used(&keys::read(&asked).unwrap()).unwrap() else { panic!("it has keys") };
    views::Keys::new(used.keys).first_of(&rule::unvouched(&of.encode()).unwrap()).is_some()
}

#[test]
fn one_thing_of_each_other_kind() {
    type Change = fn(&mut Rows);
    let changes: [(&str, Change); 10] = [
        ("scope", |rows| put(&mut rows.scopes, ("map".into(), "A".into()), digest(1))),
        ("entries of the module", |rows| put(&mut rows.module_entries, "map".into(), digest(1))),
        ("other entries of the module", |rows| put(&mut rows.module_entries, "tag".into(), digest(1))),
        ("extension", |rows| put(&mut rows.whole, "map".into(), digest(1))),
        ("instances", |rows| put(&mut rows.instances, "Add".into(), digest(1))),
        ("code of x", |rows| put(&mut rows.code, "A.x".into(), digest(1))),
        ("copy", |rows| put(&mut rows.specializations, [3, 4], digest(1))),
        ("tables", |rows| rows.tables = Some(digest(1))),
        ("header data", |rows| rows.header = Some(digest(1))),
        // Nothing asks for a row of an index. A compile that searched one has no keys.
        ("nothing", |rows| put(&mut rows.index, ("tree".into(), vec![1]), digest(1))),
    ];
    for (name, change) in changes {
        let (then, now) = two(change);
        // In a file without the header the interpreter reads the same as all others.
        let more: &[_] = if name == "entries of the module" { &["its code"] } else { &[] };
        let expected: BTreeSet<_> =
            those(&[&[name], more].concat()).into_iter().filter(|one| *one != "nothing").collect();
        assert_eq!(again(Some(&then), Some(&now)), expected);
    }
    let index = Question { words: vec![1], ..Question::new(kind::INDEX, field::NONE, LOADED, "tree") };
    let all = rule::used(&keys::read(&record(&[index], None)).unwrap()).unwrap();
    assert!(matches!(all, Uses::All(_)));
}

#[test]
fn a_question_that_this_version_does_not_know() {
    for kind in [0, 18, 25, 32, 34, u8::MAX] {
        let asked = record(&[Question::new(kind, field::NONE, LOADED, "A.x")], None);
        let all = rule::used(&keys::read(&asked).unwrap()).unwrap();
        assert!(matches!(all, Uses::All(_)), "{kind}: {all:?}");
    }
    // The same for a field or a way of reading that it does not know, and no module exports an unknown kind by that alone.
    let strange = [
        (kind::CONST, field::NONE, LOADED),
        (kind::CONST, 200, LOADED),
        (kind::SCOPE, field::LIST, LOADED),
        (kind::CONST, 1, 200),
        (200, field::NONE, through::PUBLIC),
    ];
    for (kind, field, through) in strange {
        let asked = record(&[Question::new(kind, field, through, "A.x")], None);
        let all = rule::used(&keys::read(&asked).unwrap()).unwrap();
        assert!(matches!(all, Uses::All(_)), "{kind} {field} {through}: {all:?}");
    }
}

#[test]
fn a_record_of_another_version() {
    let gives = plain("A", some).encode();
    let asks = record(&[Question::new(kind::CONST, field::NONE, LOADED, "A.x")], None);
    assert!(contrib::read(&gives).is_ok() && keys::read(&asks).is_ok());
    for version in [0, 127] {
        // The version stands after the four bytes that say which record it is.
        let with = |file: &[u8]| [&file[..4], &[version], &file[5..]].concat();
        let error = contrib::read(&with(&gives)).err().unwrap().to_string();
        assert!(error.contains("version"), "{error}");
        let error = keys::read(&with(&asks)).err().unwrap().to_string();
        assert!(error.contains("version"), "{error}");
    }
}

#[test]
fn an_initializer_counts_for_each_compile() {
    let (then, now) = two(|rows| rows.init("A.x", 1));
    let all: BTreeSet<_> = asks().into_iter().map(|(name, _)| name).collect();
    assert_eq!(again(Some(&then), Some(&now)), all);
    assert_eq!(again(Some(&now), Some(&then)), all);
    let (_, other) = two(|rows| rows.init("A.x", 2));
    assert_eq!(again(Some(&now), Some(&other)), all);
}

/// What is asked of the module itself.
const OF_MODULE: [&str; 5] =
    ["module", "whether it is a module file", "modules under A", "whether one is under A", "list of modules"];

#[test]
fn a_module_that_comes() {
    let now = plain("A", some);
    let of_x = ["x", "x exactly", "value of x", "type of x", "who has x", "whether x has code", "x in A"];
    let others = ["y", "namespace A", "all constants", "all names"];
    let entries = [
        "entry of x",
        "entries of x anywhere",
        "search of x",
        "whether a search finds x",
        "search of y",
        "another entry of x",
    ];
    assert_eq!(again(None, Some(&now)), those(&[&of_x[..], &others, &entries, &OF_MODULE].concat()));
    let now = plain("A", |_| {});
    assert_eq!(again(None, Some(&now)), those(&OF_MODULE));
}

#[test]
fn what_the_interpreter_alone_reads() {
    let then = with_header("A", some, |_| {});
    let code = |change: fn(&mut Rows)| {
        let mut now = then.clone();
        change(now.views.get_mut(&view::IR).unwrap());
        again(Some(&then), Some(&now))
    };
    // Nobody asked for all of this view.
    let named = |names: &[&'static str]| names.iter().copied().collect::<BTreeSet<_>>();
    assert_eq!(code(|rows| put(&mut rows.module_entries, "map".into(), digest(1))), named(&["its code"]));
    // Who declares a name is also asked of the code, and so is the list of all names.
    let now = code(|rows| rows.compiled("A.new"));
    assert_eq!(now, named(&["new", "who has new", "whether new has code", "all names"]));
    // The rest of the file is no code.
    let mut now = then.clone();
    now.views.get_mut(&view::PRIVATE).unwrap().module_entries.insert("map".into(), digest(1));
    assert_eq!(again(Some(&then), Some(&now)), those(&["entries of the module", "its code"]));
}

#[test]
fn something_for_which_nothing_vouches() {
    let mark = |rows: &mut Rows| rows.constants.get_mut("A.x").unwrap().digests[3] = UNVOUCHED;
    let (then, mut now) = two(mark);
    let question = |name: &str| asks().into_iter().find(|(one, _)| *one == name).unwrap().1;
    assert!(uses_unvouched(&question("type of x"), &now));
    assert!(!uses_unvouched(&question("value of x"), &now) && !uses_unvouched(&question("y"), &now));
    // The mark is the same in both, and what stands there need not be.
    let two_marked = again(Some(&now), Some(&now.clone()));
    assert_eq!(two_marked, those(&["type of x"]));
    // Such a thing in one view says nothing of another one.
    assert!(rule::unvouched(&then.encode()).unwrap().is_empty());
    now.views.get_mut(&view::PLAIN).unwrap().inits.insert("A.z".into(), ("A.w".into(), UNVOUCHED, digest(1), false));
    assert!(uses_unvouched(&question("nothing"), &now));
}

#[test]
fn a_record_that_does_not_say_all_or_says_it_twice() {
    let (then, now) = two(|rows| rows.constant("A.x", 2));
    let bytes = then.encode();
    let part = Module { flags: now.flags & !flag::COMPLETE, ..now.clone() }.encode();
    assert!(rule::differs(Some(&bytes), Some(&now.encode())).is_ok());
    assert!(rule::differs(Some(&bytes), Some(&part)).is_err() && rule::differs(Some(&part), Some(&bytes)).is_err());
    // The same name for two rows: the last part of `A.y` is an `x`.
    let is_y = [1, 1, 0, 0, 0, 0, 0, 0, 0, b'y'];
    let mut twice = now.encode();
    let places: Vec<usize> =
        twice.windows(10).enumerate().filter(|(_, part)| *part == is_y).map(|(at, _)| at).collect();
    places.iter().for_each(|at| twice[at + 9] = b'x');
    assert_eq!(places.len(), 1);
    assert!(contrib::read(&twice).is_ok() && rule::differs(Some(&twice), Some(&bytes)).is_err());
    assert!(rule::differs(Some(&bytes), Some(&twice)).is_err(), "it is the new one that says it twice");
}

/// A record with the digests that this other one has for its views.
fn with_digests_of(of: &Module, other: &Module) -> Vec<u8> {
    let mut file = of.encode();
    for (view, rows) in &of.views {
        let bytes = |digest: [u64; 2]| [digest[0].to_le_bytes(), digest[1].to_le_bytes()].concat();
        let own = bytes(rows.digest(*view));
        let at: Vec<usize> = (0..file.len() - 15).filter(|at| file[*at..*at + 16] == own[..]).collect();
        assert_eq!(at.len(), 1);
        file[at[0]..at[0] + 16].copy_from_slice(&bytes(other.views[view].digest(*view)));
    }
    file
}

/// A view's digest stands before its rows, and a record in which it is the digest of other rows decides nothing.
#[test]
fn a_view_with_other_rows_under_the_same_digest() {
    let changes: [fn(&mut Rows); 4] = [
        |rows| rows.constant("A.x", 2),
        |rows| rows.constant("A.new", 1),
        |rows| drop(rows.constants.remove("A.y")),
        |rows| rows.init("A.w", 3),
    ];
    for (number, change) in changes.into_iter().enumerate() {
        let (then, now) = two(change);
        let (bytes, wrong) = (then.encode(), with_digests_of(&now, &then));
        assert!(rule::differs(Some(&bytes), Some(&now.encode())).is_ok_and(|keys| !keys.is_empty()), "{number}");
        assert!(rule::differs(Some(&bytes), Some(&wrong)).is_err(), "{number}");
        assert!(rule::differs(Some(&wrong), Some(&bytes)).is_err(), "{number}");
    }
    // The same rows under the same digest say that nothing changed, also where a search has no answer.
    let (_, now) = two(|rows| rows.array("map", false));
    assert!(rule::differs(Some(&now.encode()), Some(&now.encode())).unwrap().is_empty());
}

/// What stands for yes or no is 1 or 0. Any other byte could hide that a search has no answer.
#[test]
fn a_yes_or_no_that_is_neither() {
    let (then, now) = two(|rows| rows.array("map", false));
    let (yes, no) = (two(|rows| rows.array("map", true)).1.encode(), now.encode());
    // The start of the other one names the extension too, so they are as long as each other from the end alone.
    let from_end = yes.iter().rev().zip(no.iter().rev()).position(|(yes, no)| (*yes, *no) == (1, 0)).unwrap();
    let mut neither = no.clone();
    neither[no.len() - 1 - from_end] = 2;
    assert!(contrib::read(&no).is_ok() && contrib::read(&yes).is_ok());
    assert!(contrib::read(&neither).is_err() && rule::unvouched(&neither).is_err());
    assert!(rule::differs(Some(&then.encode()), Some(&neither)).is_err());
}

/// A module that has something of each kind.
fn full() -> Module {
    let all = |rows: &mut Rows| {
        some(rows);
        rows.compiled("A.z.1");
        rows.init("A.i", 1);
        rows.entries.insert(("map".into(), "A".into()), (digest(3), Some(digest(4))));
        rows.constants.insert("A.t".into(), Constant::theorem(5, 6));
        rows.scopes.insert(("map".into(), "A".into()), digest(1));
        rows.module_entries.insert("map".into(), digest(1));
        rows.index.insert(("tree".into(), vec![1, 2, 3]), digest(1));
        rows.instances.insert("Add".into(), digest(1));
        rows.code.insert("A.x".into(), digest(1));
        rows.specializations.insert([3, 4], digest(1));
        rows.whole.insert("map".into(), digest(1));
        (rows.tables, rows.header) = (Some(digest(1)), Some(digest(2)));
    };
    with_header("A", all, all).imports(&[("Init", 6), ("B", 2)])
}

/// Each byte of a file changed in each of these ways, and the file at each shorter length.
fn damaged(file: &[u8]) -> (impl Iterator<Item = Vec<u8>>, impl Iterator<Item = Vec<u8>>) {
    let changed = (0..file.len()).flat_map(move |at| {
        [0x01, 0x02, 0x10, 0x80, 0xff].map(|bits| {
            let mut file = file.to_vec();
            file[at] ^= bits;
            file
        })
    });
    (changed, (0..file.len()).map(move |size| file[..size].to_vec()))
}

/// The engine compares a record that it reads with the digest by which it knows it, so a changed one never comes here. All the
/// same nothing may make the reader stop the build.
#[test]
fn a_damaged_contribution() {
    let file = full().encode();
    assert!(contrib::read(&file).is_ok());
    let other = plain("A", some).encode();
    let (changed, cut) = damaged(&file);
    for file in changed {
        let _ = (contrib::head(&file), rule::differs(Some(&file), Some(&other)), rule::unvouched(&file));
    }
    for part in cut {
        assert!(contrib::read(&part).is_err(), "{} bytes of {}", part.len(), file.len());
    }
    assert!(contrib::read(&[&file[..], &[0]].concat()).is_err());
}

/// The start of a record keeps the SHA-256 of each part of the module's files that `lean` read back after it wrote it, and a file
/// with other bytes is found against it. A part that is not known, and a record that can not be read, hold nothing against.
#[test]
fn the_record_says_what_lean_wrote() {
    let (olean, other) = ([9; 32], [8; 32]);
    let file = plain("A", some).olean(olean).encode();
    assert_eq!(contrib::head(&file).unwrap().outputs, vec![("olean", &olean[..])]);
    let hex = |bytes: &[u8]| bytes.iter().map(|byte| format!("{byte:02x}")).collect::<String>();
    let has = |digest: [u8; 32]| move |part: &str| (part == "olean").then(|| hex(&digest));
    assert_eq!(contrib::not_as_recorded(&file, has(olean)), None);
    let found = contrib::not_as_recorded(&file, has(other));
    assert_eq!(found, Some(("olean".to_owned(), hex(&olean), hex(&other))));
    assert_eq!(contrib::not_as_recorded(&file, |_| None), None);
    assert_eq!(contrib::not_as_recorded(&file[..8], has(other)), None);
}

#[test]
fn a_damaged_key_record() {
    let questions = asks().into_iter().map(|(_, question)| question).collect();
    let private = ["A".to_owned()].into();
    let flags = vec![(3, "Init".to_owned())];
    let file = Asked { questions, private, flags, ..Asked::default() }.encode();
    let whole = keys::read(&file).unwrap();
    let used = rule::used(&whole).unwrap();
    assert!(matches!(&used, Uses::Keys(used) if used.keys.len() > 20));
    let (changed, cut) = damaged(&file);
    let mut count = 0;
    for file in changed {
        // What stands before the digest of the keys can be another thing. The keys are the same ones then, and what went wrong
        // in the recording is still said to be something.
        let Ok(read) = keys::read(&file) else { continue };
        assert_eq!(rule::used(&read).unwrap(), used);
        assert_eq!(read.flags.len(), 1);
        count += 1;
    }
    assert!((1..500).contains(&count), "{count} of {} changes give another start", file.len() * 5);
    for part in cut {
        assert!(keys::read(&part).is_err(), "{} bytes of {}", part.len(), file.len());
    }
    assert!(keys::read(&[&file[..], &[0]].concat()).is_err());
}

/// How often each kind of question ran again: because its answer is another one, and without need.
#[derive(Default)]
struct Tally {
    of_kind: BTreeMap<(u8, u8), [usize; 3]>,
}

impl Tally {
    /// Asks each question alone in the two worlds. Says how many got another answer.
    fn add(&mut self, then: &World, now: &World, all: &[Question]) -> usize {
        let (between, mut count) = (between(then, now), 0);
        // Each compile runs the initializers of its imports, whatever it asks.
        let inits = Question::new(kind::INITS, field::NONE, through::IR, "");
        let all_run = then.told(&inits) != now.told(&inits) || !now.told(&inits).is_vouched();
        for question in all {
            let asked = then.asked(std::slice::from_ref(question));
            let (told, tells) = (then.told(question), now.told(question));
            let runs = between.runs(&asked);
            if !told.is_vouched() {
                assert!(then.uses_unvouched(&asked), "nothing vouches for {told:?}, the answer to {question:?}");
                continue;
            }
            // What the first module that has it gives is the answer to some. Another one behind it counts here too.
            if told != tells || !tells.is_vouched() {
                assert!(runs, "{question:?} was {told:?} and is {tells:?}, and the compile is kept");
            }
            let is_needed = then.told_first(question) != now.told_first(question) || !tells.is_vouched();
            if all_run && !is_needed {
                continue;
            }
            let place = if is_needed { 0 } else { 1 + usize::from(!runs) };
            self.of_kind.entry((question.kind, question.field)).or_default()[place] += 1;
            count += usize::from(is_needed);
        }
        count
    }

    /// Each kind has to have had another answer, or nothing was found out about it.
    fn end(&self, all: &[Question]) {
        println!("kind, field: another answer, run again without need, kept");
        for ((kind, field), [needed, needless, kept]) in &self.of_kind {
            println!("{kind:>4}, {field:>5}: {needed:>8} {needless:>8} {kept:>8}");
        }
        let sum = |place: usize| self.of_kind.values().map(|counts| counts[place]).sum::<usize>();
        println!("  in all: {:>8} {:>8} {:>8}", sum(0), sum(1), sum(2));
        for question in all.iter().filter(|question| question.through != through::PUBLIC) {
            assert_ne!(self.of_kind[&(question.kind, question.field)][0], 0, "no answer changed: {question:?}");
        }
    }
}

/// Two worlds that differ by some changes.
fn worlds(chance: &mut Chance, loses: bool) -> (World, World) {
    let then = World::new(chance);
    let mut now = then.clone();
    (0..=chance.below(3)).for_each(|_| now.change(chance, loses));
    (then, now)
}

/// So many are enough that each kind of question gets another answer many times.
const WORLDS: u64 = 200;

#[test]
fn at_random_what_changes_and_what_comes() {
    let (all, mut tally) = (questions(), Tally::default());
    for number in 0..WORLDS {
        println!("world {number}");
        let (then, now) = worlds(&mut Chance(number), false);
        tally.add(&then, &now, &all);
    }
    tally.end(&all);
}

/// The initializers that Lean runs for a file without the header that imports this module: those of all that the module has, then
/// those of its code whose declaration and initializer are not among these (`Contrib.initsRows`).
fn initializers(of: &Module) -> Vec<(&String, &Init)> {
    let mut all: Vec<_> = of.views[&view::PRIVATE].inits.iter().collect();
    let lacks = |(name, init): &(&String, &Init)| !all.iter().any(|(other, one)| other == name && one.0 == init.0);
    let more: Vec<_> = of.views[&view::IR].inits.iter().filter(lacks).collect();
    all.extend(more);
    all
}

/// The views of a module can each say something else of one initializer.
#[test]
fn initializers_that_each_view_has_in_its_own_way() {
    let by = |by: &str, of, is_meta| Some((by.to_owned(), of, digest(9), is_meta));
    let rows = [
        None,
        by("make", digest(1), true),
        by("make", digest(2), true),
        by("make", digest(1), false),
        by("other", digest(1), true),
        by("make", UNVOUCHED, true),
    ];
    let module = |at: usize| {
        let mut module = with_header("A", |_| {}, |_| {});
        for (view, of) in [view::EXPORTED, view::PRIVATE, view::IR].into_iter().zip([at / 36, at / 6 % 6, at % 6]) {
            let row = rows[of].clone().map(|init| ("A.x".to_owned(), init));
            module.views.get_mut(&view).unwrap().inits.extend(row);
        }
        let bytes = module.encode();
        (module, bytes)
    };
    let all: Vec<_> = (0..216).map(module).collect();
    let nothing = record(&[], None);
    let Uses::Keys(used) = rule::used(&keys::read(&nothing).unwrap()).unwrap() else { panic!("it has keys") };
    let used = views::Keys::new(used.keys);
    let mut counts = [0; 3];
    for (then, bytes) in &all {
        let runs = initializers(then);
        let is_vouched = runs.iter().all(|(_, init)| init.1 != UNVOUCHED);
        let is_met = used.first_of(&rule::unvouched(bytes).unwrap()).is_some();
        assert!(is_vouched || is_met, "nothing vouches for one of {runs:?}, and nobody says so");
        counts[2] += usize::from(!is_vouched);
        for (now, others) in &all {
            let between = Between { pairs: vec![rule::differs(Some(bytes), Some(others)).ok()], ..Between::default() };
            let (is_other, is_kept) = (runs != initializers(now), !between.runs(&nothing));
            assert!(!is_other || !is_kept, "kept, and {runs:?} are {:?} now", initializers(now));
            counts[0] += usize::from(is_other);
            counts[1] += usize::from(is_kept);
        }
    }
    println!("{counts:?}: other initializers, kept, and something for which nothing vouches");
    assert!(counts.iter().all(|count| *count > 0), "{counts:?}");
}

/// One row of each kind in each view of a module: it comes, goes, is another one, or nothing vouches for it. The other views have
/// the same row or none. Who asks for it compiles again where what it was told is something else.
#[test]
fn each_row_of_each_view() {
    fn init(rows: &mut Rows, by: &str, digests: [[u64; 2]; 2], is_meta: bool) {
        rows.inits.insert("y".into(), (by.to_owned(), digests[0], digests[1], is_meta));
    }
    type Put = fn(&mut Rows, [u64; 2]);
    let kinds: [(&str, Put); 17] = [
        ("constant", |rows, of| {
            let mut constant = Constant::definition(0);
            constant.digests = [of; 4];
            rows.constants.insert("y".into(), constant);
        }),
        ("namespace", |rows, _| {
            rows.namespaces.insert("n".into());
        }),
        ("entry", |rows, of| {
            rows.entries.insert(("e".into(), "x".into()), (of, None));
        }),
        ("entry that a search finds", |rows, of| {
            rows.array("e", true);
            rows.entries.insert(("e".into(), "x".into()), (digest(5), Some(of)));
        }),
        ("entry that a search may find", |rows, of| {
            rows.array("e", false);
            rows.entries.insert(("e".into(), "x".into()), (of, None));
        }),
        ("scoped entry", |rows, of| {
            rows.scopes.insert(("e".into(), "n".into()), of);
        }),
        ("entries of a module", |rows, of| {
            rows.module_entries.insert("e".into(), of);
        }),
        ("instance", |rows, of| {
            rows.instances.insert("y".into(), of);
        }),
        ("code", |rows, of| {
            rows.code.insert("y".into(), of);
        }),
        ("specialization", |rows, of| {
            rows.specializations.insert([1, 2], of);
        }),
        ("whole extension", |rows, of| {
            rows.whole.insert("e".into(), of);
        }),
        ("tables", |rows, of| rows.tables = Some(of)),
        ("header", |rows, of| rows.header = Some(of)),
        ("initializer", |rows, of| init(rows, "make", [of, digest(9)], false)),
        ("initializer that is meta", |rows, of| init(rows, "make", [of, digest(9)], true)),
        ("what makes it", |rows, of| init(rows, "make", [digest(9), of], true)),
        ("another one makes it", |rows, of| init(rows, &format!("make.{}", of[0]), [of, of], true)),
    ];
    let all = questions();
    let mut counts: BTreeMap<(&str, bool), [usize; 2]> = BTreeMap::new();
    for ((kind, put), is_module) in kinds.into_iter().flat_map(|kind| [(kind, false), (kind, true)]) {
        let views: &[u8] = if is_module { &[view::PRIVATE, view::IR, view::EXPORTED] } else { &[view::PLAIN] };
        let with = |of: [Option<[u64; 2]>; 3]| {
            let mut world = World::of_one(is_module);
            let module = world.modules.get_mut("N.A").expect("it is there");
            for (view, of) in views.iter().zip(of) {
                let rows = module.views.get_mut(view).expect("it is there");
                // A search looks in the module that declares the name.
                rows.constants.insert("x".into(), Constant::definition(0));
                if let Some(of) = of {
                    put(rows, of);
                }
            }
            world
        };
        let (none, some) = (with([None; 3]), with([Some(digest(1)); 3]));
        let asks: Vec<Question> = all.iter().filter(|one| none.told(one) != some.told(one)).cloned().collect();
        let [one, two, unvouched] = [digest(1), digest(2), UNVOUCHED].map(Some);
        let steps = [(None, one), (one, None), (one, two), (one, unvouched), (unvouched, one), (unvouched, unvouched)];
        let [needed, asked] = counts.entry((kind, is_module)).or_default();
        *asked = asks.len();
        for case in 0..views.len() * 4 * steps.len() {
            let (at, others, (from, to)) = (case / 24, case / 6 % 4, steps[case % 6]);
            let mut of = [from; 3];
            of[(at + 1) % 3] = one.filter(|_| others & 1 != 0);
            of[(at + 2) % 3] = one.filter(|_| others & 2 != 0);
            let then = with(of);
            of[at] = to;
            println!("{kind}, with the header: {is_module}, view {}: {from:?} to {to:?}, others {others}", views[at]);
            *needed += Tally::default().add(&then, &with(of), &asks);
        }
    }
    println!("{counts:?}");
    assert!(counts.values().flatten().all(|count| *count > 0), "{counts:?}");
}

/// What several modules give under one key is put together in the order in which they are loaded. The engine counts two that
/// changed places only where both give something under used keys of one name, so all that one question reads has one name.
#[test]
fn two_imports_that_change_places() {
    let (all, mut tally) = (questions(), Tally::default());
    let (mut other, count) = (0, 150);
    for number in 0..count {
        let (then, now) = World::swapped(&mut Chance(number));
        other += usize::from(tally.add(&then, &now, &all) > 0);
    }
    println!("{count} swaps, {other} with another answer to some question, and each of these compiles ran");
    println!("kind, field: another answer, run again without need, kept");
    tally.of_kind.iter().for_each(|(kind, counts)| println!("{kind:?}: {counts:?}"));
    // The order says nothing of one module by itself, or of whether there is one.
    let without = [
        (kind::NAMESPACE, field::NONE),
        (kind::MODULE_ENTRIES, field::NONE),
        (kind::HEADER, field::NONE),
        (kind::EXTRA, field::NONE),
        (kind::EXTRA, field::DECLARATION),
        (kind::MODULE, field::IS_MODULE),
        (kind::MODULES_UNDER, field::ANY),
    ];
    // These read all modules as one.
    let of_all = [kind::TABLES, kind::ALL_CONSTS, kind::ALL_RESOLVED, kind::INITS, kind::MODULES];
    let of_places = [kind::MODULE_PLACE, kind::MODULE_ORDER];
    for (what, [another, _, kept]) in &tally.of_kind {
        assert_eq!(*another == 0, without.contains(what), "{what:?} had another answer {another} times");
        assert!(*kept > 0 || of_all.contains(&what.0) || of_places.contains(&what.0), "{what:?} is never kept");
    }
}

#[test]
fn a_compile_that_asks_several_runs_when_one_of_them_does() {
    let (mut chance, all) = (Chance(2), questions());
    let mut counts = [0; 2];
    for _ in 0..600 {
        let (then, now) = worlds(&mut chance, true);
        let between = between(&then, &now);
        let some: Vec<Question> = (0..=chance.below(12)).map(|_| all[chance.below(all.len())].clone()).collect();
        let one = some.iter().any(|question| between.runs(&then.asked(std::slice::from_ref(question))));
        assert_eq!(between.runs(&then.asked(&some)), one, "{some:?}");
        counts[usize::from(one)] += 1;
    }
    assert!(counts.iter().all(|count| *count > 50), "{counts:?}");
}

/// The tests of what is not there any more. With the feature `planted`, by which the program forgets that, these fail and no
/// other.
mod lost {
    use super::*;

    #[test]
    fn a_constant() {
        let (now, then) = two(|rows| rows.constant("A.new", 1));
        assert_eq!(again(Some(&then), Some(&now)), those(&OF_NEW));
    }

    #[test]
    fn a_constant_that_is_private_now() {
        let (then, now) = two(|rows| {
            let x = rows.constants.remove("A.x").unwrap();
            rows.constants.insert(HIDDEN.to_owned(), x);
        });
        let of_x = ["x", "x exactly", "value of x", "type of x", "who has x", "whether x has code", "x in A"];
        let others = ["hidden x", "all constants", "all names"];
        // A search and a look for an entry begin with who declares the name.
        let looks = ["entry of x", "search of x", "whether a search finds x", "another entry of x"];
        assert_eq!(again(Some(&then), Some(&now)), those(&[&of_x[..], &others, &looks].concat()));
    }

    #[test]
    fn a_name_that_lean_derives() {
        let (now, then) = two(|rows| rows.constant("A.x.casesOn", 1));
        let asked = ["x.casesOn", "x.casesOn by its name", "all constants", "all names"];
        assert_eq!(again(Some(&then), Some(&now)), those(&asked));
    }

    #[test]
    fn a_namespace() {
        let (now, then) = two(|rows| rows.namespace("N"));
        assert_eq!(again(Some(&then), Some(&now)), those(&["namespace N"]));
        assert!(!namespace_again(false, false, &then, &now), "there was none");
        assert!(namespace_again(false, true, &then, &now), "it was private");
        assert!(namespace_again(true, false, &then, &now), "it was public");
    }

    #[test]
    fn an_entry() {
        let (then, now) = two(|rows| {
            rows.entries.retain(|(extension, name), _| (extension.as_str(), name.as_str()) != ("map", "A.x"))
        });
        let found = ["entry of x", "entries of x anywhere", "search of x", "whether a search finds x"];
        assert_eq!(again(Some(&then), Some(&now)), those(&found));
    }

    #[test]
    fn what_a_module_had_that_is_gone() {
        let then = plain("A", some);
        assert_eq!(again(Some(&then), None), again(None, Some(&then)));
    }

    #[test]
    fn a_file_that_gets_or_loses_the_header() {
        let (without, with) = (plain("A", some), with_header("A", some, some));
        // All that it gives is under other rules now. What it does not give stays so.
        let expected = {
            let mut all = again(None, Some(&without));
            // It is no other list of modules, but each of a list is told with what it loads.
            all.insert("list of modules");
            all
        };
        assert_eq!(again(Some(&without), Some(&with)), expected);
        assert_eq!(again(Some(&with), Some(&without)), expected);
        assert!(!expected.contains("who has new") && !expected.contains("nothing"));
    }

    #[test]
    fn at_random() {
        let (all, mut tally) = (questions(), Tally::default());
        for number in 0..WORLDS {
            println!("world {number}");
            let (then, now) = worlds(&mut Chance(number), true);
            tally.add(&then, &now, &all);
        }
        tally.end(&all);
    }
}
