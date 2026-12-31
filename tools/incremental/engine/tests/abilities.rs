//! A version of a plug-in hears or checks something that an earlier one could miss. Each unit that this can have touched
//! starts once more, and no other one.
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::ability::{ABILITIES, Ability, Sign};
use incremental::drive::{End, drive};
use incremental::engine::Engine;
use incremental::file::write_records;
use incremental::message::{Answer, Asked, Complete, Full, Given, Observer, Question, Unit, Why};
use incremental::plugin::Program;
use incremental::reason::NotUsed;
use incremental::store::{ENGINE, Maker, Store};
use incremental::world::World;
use serde_json::json;
use std::cell::Cell;
use std::collections::BTreeMap;
use std::fs;
use std::path::{Path, PathBuf};
use std::sync::Mutex;
use std::time::{Duration, SystemTime};

/// What the engine said since the last call. The tests of this program take turns.
fn told() -> Vec<String> {
    static TOLD: Mutex<Vec<String>> = Mutex::new(Vec::new());
    incremental::aside::tell_by(|text| TOLD.lock().unwrap().push(text.to_owned()));
    std::mem::take(&mut TOLD.lock().unwrap())
}

static TURN: Mutex<()> = Mutex::new(());

fn sign(asked: &str, has: &str, answered: &str) -> Sign {
    Sign { asked: asked.to_owned(), has: has.to_owned(), answered: answered.to_owned() }
}

fn lacks(name: &str) -> String {
    format!("an earlier version could miss what {name} finds")
}

fn ability(name: &str, concerns: &[Sign]) -> Ability {
    Ability { name: name.to_owned(), lacks: lacks(name), concerns: concerns.to_vec(), observed_by: None }
}

const UNITS: [&str; 4] = ["opened", "looked", "listed", "asked nothing"];

/// Each unit asks one question of its own or none, whose answer stays the same.
fn plugin(abilities: &[Ability]) -> Closures<'static> {
    let asked = |unit: &str| match unit {
        "opened" => Some((own("opens", "it"), "to read: yes")),
        "looked" => Some((own("opens", "nothing"), "to read: error 2")),
        "listed" => Some((own("used", r#"{"programs": ["cat"]}"#), "yes")),
        _ => None,
    };
    let answer = move |_: Option<&str>, question: &Question| {
        let known = UNITS.iter().filter_map(|unit| asked(unit)).find(|(one, _)| one == question);
        known.map_or_else(|| yes(question), |(_, text)| found(text))
    };
    let run =
        move |name: &str| done(name, asked(name).map(|(question, text)| got(question, text)).into_iter().collect());
    let mut plugin = Closures::new(UNITS.map(unit).into(), answer, run);
    plugin.abilities = abilities.to_vec();
    plugin
}

/// The units that ran, all for the same reason, which this gives too.
fn ran(ends: &BTreeMap<String, End>) -> (Vec<&str>, Option<Why>) {
    let ran = ends.iter().filter_map(|(unit, end)| match end {
        End::Ran(why, _) => Some((unit.as_str(), why.clone())),
        end => {
            assert_eq!(*end, KEPT, "{unit}");
            None
        }
    });
    let (units, whys): (Vec<_>, Vec<_>) = ran.unzip();
    assert!(whys.windows(2).all(|two| two[0] == two[1]), "{whys:?}");
    (units, whys.into_iter().next())
}

#[test]
fn a_unit_starts_once_more_where_an_earlier_version_could_miss_something_of_it() {
    let _turn = TURN.lock();
    let own_opens = r#"{"own":["opens","#;
    let cases: [(&[Sign], &[&str]); 8] = [
        (&[sign(own_opens, "", "to read: yes")], &["opened"]),
        (&[sign(own_opens, "", "")], &["looked", "opened"]),
        (&[sign(own_opens, "\"nothing\"", "")], &["looked"]),
        (&[sign(r#"{"own":["used","#, r#"\"programs\": [\""#, "")], &["listed"]),
        (&[sign("", "\"nothing\"", ""), sign("", "", "to read: yes")], &["looked", "opened"]),
        (&[sign(r#"{"file":"#, "", "")], &[]),
        (&[], &[]),
        (&[Sign::default()], &["asked nothing", "listed", "looked", "opened"]),
    ];
    for (concerns, wanted) in cases {
        let scratch = Scratch::new();
        assert_eq!(ran(&scratch.drive(&mut plugin(&[]))).0.len(), UNITS.len());
        told();
        let one = [ability("one", concerns)];
        let ends = scratch.drive(&mut plugin(&one));
        let (units, why) = ran(&ends);
        assert_eq!(units, wanted, "{concerns:?}");
        let line = match wanted.len() {
            0 => vec![],
            1 => vec![format!("1 unit started once more: {}", lacks("one"))],
            many => vec![format!("{many} units started once more: {}", lacks("one"))],
        };
        assert_eq!(told(), line, "one line for all of them");
        if let Some(why) = why {
            let Why::Excluded(why) = why else { panic!("{why:?}") };
            assert_eq!((why.kind, why.why), (NotUsed::Version, lacks("one")));
        }
        // The new record says that it was made with it. The others stay as they are.
        let store = scratch.store();
        for unit in UNITS {
            let names = store.records(unit)[0].maker.by.get(ABILITIES).cloned();
            assert_eq!(names, wanted.contains(&unit).then(|| "one".to_owned()), "{unit}");
        }
        assert_eq!((ran(&scratch.drive(&mut plugin(&one))).0, told()), (vec![], vec![]), "each starts once");
        // Another one comes later. A record has what it was made with, and lacks the new one alone.
        let two = [ability("two", &[sign(own_opens, "", "to read: yes")]), one[0].clone()];
        let (ends, told) = (scratch.drive(&mut plugin(&two)), told());
        assert_eq!(ran(&ends).0, ["opened"]);
        assert_eq!(told, [format!("1 unit started once more: {}", lacks("two"))]);
        assert_eq!(scratch.store().records("opened")[0].maker.by[ABILITIES], "one two");
        // A version that has none of them asks for none.
        assert_eq!(ran(&scratch.drive(&mut plugin(&[]))).0, Vec::<&str>::new());
    }
}

/// One that says by whom the run was observed concerns no other run. The runs here are all of a plug-in that vouches for them.
#[test]
fn an_ability_of_one_observer_concerns_no_run_that_another_one_observed() {
    let _turn = TURN.lock();
    for (observed_by, count) in [(Observer::Engine, 0), (Observer::User, 0), (Observer::PlugIn, UNITS.len())] {
        let scratch = Scratch::new();
        scratch.drive(&mut plugin(&[]));
        let one = Ability { observed_by: Some(observed_by), ..ability("one", &[Sign::default()]) };
        assert_eq!(ran(&scratch.drive(&mut plugin(&[one]))).0.len(), count, "{observed_by:?}");
    }
    told();
}

/// Nothing of another version is used, whatever it could miss. That is no start for an ability, and the run says nothing of
/// one.
#[test]
fn a_start_for_another_version_is_none_for_an_ability() {
    let _turn = TURN.lock();
    let scratch = Scratch::new();
    scratch.drive(&mut plugin(&[]));
    told();
    let mut plugin = plugin(&[ability("one", &[Sign::default()])]);
    plugin.version = "another";
    assert_eq!(ran(&scratch.drive(&mut plugin)).0.len(), UNITS.len());
    assert_eq!(told(), Vec::<String>::new());
}

/// A status says the same as the run, and nothing of how many there are.
#[test]
fn a_status_says_which_unit_starts_once_more() {
    let _turn = TURN.lock();
    let scratch = Scratch::new();
    scratch.drive(&mut plugin(&[]));
    told();
    let mut plugin = plugin(&[ability("one", &[sign(r#"{"own":["opens","#, "", "to read: yes")])]);
    let now = incremental::drive::status(&mut scratch.engine(&mut plugin), &[]).unwrap();
    let would_run: Vec<_> = now.iter().filter(|(_, now)| !matches!(now, incremental::drive::Now::Holds(_))).collect();
    assert!(matches!(&would_run[..], [(unit, _)] if *unit == "opened"), "{would_run:?}");
    assert!(format!("{:?}", would_run[0].1).contains(&lacks("one")), "{would_run:?}");
    assert_eq!(told(), Vec::<String>::new());
}

#[test]
fn two_abilities_of_one_name_and_a_name_that_is_none_are_refused() {
    for (names, word) in
        [(["one", "one"], "the ability one is named twice"), (["one", "a b"], "has a space"), (["", "b"], "empty")]
    {
        let scratch = Scratch::new();
        let mut plugin = plugin(&names.map(|name| ability(name, &[])));
        let engine = Engine::new(World::new(scratch.path("")), scratch.store(), Some(&mut plugin), Maker::default());
        let error = engine.err().map(|error| error.to_string());
        assert!(error.as_ref().is_some_and(|error| error.contains(word)), "{names:?}: {error:?}");
    }
}

/// A plug-in that is a program names them in its first line.
#[test]
fn a_program_names_its_abilities_in_its_first_line() {
    let _turn = TURN.lock();
    let scratch = Scratch::new();
    let run = |abilities: Option<serde_json::Value>| {
        let mut greeting = json!({"speaks": 3, "name": "program", "version": "1"});
        if let Some(abilities) = abilities {
            greeting["abilities"] = abilities;
        }
        let behaves = "standpoint".to_owned();
        let command = [
            env!("CARGO_BIN_EXE_test-plugin").to_owned(),
            behaves,
            greeting.to_string(),
            json!({"own": ["view", "A"]}).to_string(),
        ];
        let mut plugin = Program::start(command.map(Into::into).into(), scratch.path("")).unwrap();
        let world = World::new(scratch.path(""));
        let mut engine = Engine::new(world, scratch.store(), Some(&mut plugin), Maker::default()).unwrap();
        let ends = drive(&mut engine, &[], 1).unwrap();
        drop(engine);
        plugin.end().unwrap();
        ran(&ends).0.len()
    };
    scratch.write("view.txt", "A sees x");
    let units = run(None);
    assert!(units > 0);
    assert_eq!(run(None), 0);
    let all = json!([{"name": "one", "lacks": "an earlier version could miss it", "concerns": [{"asked": ""}]}]);
    assert_eq!((run(Some(all.clone())), run(Some(all))), (units, 0));
    told();
}

/// What was asked and answered only counts together: one question that fits, and the answer of another one.
#[test]
fn the_answer_counts_only_for_the_question_that_fits() {
    let _turn = TURN.lock();
    let scratch = Scratch::new();
    let two = || vec![got(own("opens", "it"), "error"), got(own("other", "it"), "to read: yes")];
    let answer = |_: Option<&str>, asked: &Question| match asked {
        Question::Own(..) => {
            let known = two().into_iter().find_map(|one| match one {
                Asked::Got(question, Answer::Found(text)) if question == *asked => Some(text),
                _ => None,
            });
            found(&known.unwrap())
        }
        _ => yes(asked),
    };
    let mut plugin = Closures::new(vec![unit("both")], answer, |name| done(name, two()));
    scratch.drive(&mut plugin);
    plugin.abilities = vec![ability("one", &[sign(r#"{"own":["opens","#, "", "to read: yes")])];
    assert_eq!(scratch.drive(&mut plugin)["both"], KEPT);
    plugin.abilities = vec![ability("one", &[sign(r#"{"own":["other","#, "", "to read: yes")])];
    assert!(matches!(scratch.drive(&mut plugin)["both"], End::Ran(Why::Excluded(_), _)));
    told();
}

/// The names in a record belong to the run that made it. Whoever writes the record on takes them along, and nobody gives it
/// those of the version that writes. So `opened`, which an earlier version ran, starts once whichever way its record went
/// before.
#[test]
fn whoever_writes_a_record_on_takes_along_with_what_it_was_made() {
    let _turn = TURN.lock();
    let names = |store: &Store, unit: &str| store.records(unit)[0].maker.by.get(ABILITIES).cloned();
    let of_opens = || [ability("one", &[sign(r#"{"own":["opens","#, "", "to read: yes")])];
    for way in ["the collection", "a copy for another machine", "another store that serves too"] {
        let scratch = Scratch::new();
        scratch.drive(&mut plugin(&[]));
        let first = scratch.store().records("opened")[0].id.clone();
        assert_eq!(first.split(':').next(), scratch.store().records("looked")[0].id.split(':').next(), "in one file");
        let mut plugin = plugin(&of_opens());
        plugin.root = Some(scratch.path(""));
        let store = match way {
            "the collection" => {
                // A newer record of `looked`, so that the older one goes and the others of its file stay.
                let mut engine = scratch.engine(&mut plugin);
                engine.force(["looked".to_owned()]);
                drive(&mut engine, &["looked".to_owned()], 1).unwrap();
                drop(engine);
                assert_eq!(names(&scratch.store(), "looked").as_deref(), Some("one"));
                scratch.store().collect(Duration::from_secs(1000), 1).unwrap();
                assert_eq!(scratch.store().records("looked").len(), 1, "the older one went");
                scratch.store()
            }
            "a copy for another machine" => {
                let packed = scratch.store().packed("opened").unwrap().unwrap();
                let records = scratch.path("carried/records");
                for name in ["records", "withdrawals"] {
                    fs::create_dir_all(scratch.path("carried").join(name)).unwrap();
                }
                fs::write(records.join(&packed.name), &packed.bytes).unwrap();
                Store::open(&scratch.path("carried")).unwrap()
            }
            _ => {
                let mut store = Store::open(&scratch.path("apart")).unwrap();
                store.also_from(&scratch.store_dir()).unwrap();
                store
            }
        };
        if way != "another store that serves too" {
            assert_ne!(store.records("opened")[0].id, first, "{way}: it was written into another file");
        }
        assert_eq!(names(&store, "opened"), None, "{way}");
        told();
        let mut engine = Engine::new(World::new(scratch.path("")), store, Some(&mut plugin), Maker::default()).unwrap();
        let ends = drive(&mut engine, &["opened".to_owned()], 1).unwrap();
        assert!(
            matches!(&ends["opened"], End::Ran(Why::Excluded(why), _) if why.why == lacks("one")),
            "{way}: {ends:?}"
        );
        let ends = drive(&mut engine, &["opened".to_owned()], 1).unwrap();
        assert_eq!(ends["opened"], KEPT, "{way}");
        drop(engine);
        assert_eq!(told(), [format!("1 unit started once more: {}", lacks("one"))], "{way}");
    }
}

/// A run writes what it made beside records that it only states anew, since the asker of a unit got another answer. Each of
/// them has the names of the version that ran its unit, so the two are in files of their own.
#[test]
fn a_record_that_is_stated_anew_beside_a_new_one_keeps_the_names_of_its_run() {
    let _turn = TURN.lock();
    let scratch = Scratch::new();
    let all = Cell::new("x y");
    let answer = |asker: Option<&str>, question: &Question| {
        let made = |text: &str, by_asker| {
            let answer = Some(Answer::Found(text.to_owned()));
            let rests_on = vec![Question::Made(())];
            Given::Full(Full { answer, by_asker, rests_on, complete: Complete::Yes, ..full() })
        };
        match (question, asker) {
            (Question::Own(kind, _), _) if kind == "view" => steady("the same"),
            (Question::Own(..), None) => made(all.get(), true),
            (Question::Own(..), Some(_)) => made("x", false),
            _ => yes(question),
        }
    };
    let run = |name: &str| match name {
        "u" => done(name, vec![got(own("who gives", "C"), "x")]),
        _ => done(name, Vec::new()),
    };
    let user = Unit { standpoint: Some(own("view", "A")), ..asker("u", "A") };
    let mut plugin = Closures::new(vec![user], answer, run);
    scratch.drive(&mut plugin);
    let first = scratch.store().records("u")[0].id.clone();
    all.set("x y z");
    plugin.units.push(unit("new"));
    plugin.abilities = vec![ability("one", &[])];
    let ends = scratch.drive(&mut plugin);
    assert!(ends["u"] == KEPT && matches!(ends["new"], End::Ran(..)), "{ends:?}");
    let store = scratch.store();
    let [anew, new] = ["u", "new"].map(|unit| store.records(unit)[0].clone());
    assert!(anew.id != first && anew.of.is_some(), "it was stated anew: {anew:?}");
    assert_eq!((anew.maker.by.get(ABILITIES), new.maker.by[ABILITIES].as_str()), (None, "one"));
    plugin.abilities = vec![ability("one", &[Sign::default()])];
    assert!(matches!(scratch.drive(&mut plugin)["u"], End::Ran(Why::Excluded(_), _)));
    told();
}

/// A plug-in can name the project in its records, beside the names of its abilities. That says whose a record is, and nothing
/// of whether it holds: one of another project holds here too, and starts only for what its version lacked.
#[test]
fn the_project_that_a_record_names_does_not_decide_whether_it_holds() {
    let _turn = TURN.lock();
    let scratch = Scratch::new();
    let one = [ability("one", &[sign(r#"{"own":["opens","#, "", "to read: yes")])];
    let drive_of = |project: &str, abilities: &[Ability]| {
        let maker = Maker { by: [("root".to_owned(), project.to_owned())].into(), ..Maker::default() };
        let mut plugin = plugin(abilities);
        let mut engine = Engine::new(World::new(scratch.path("")), scratch.store(), Some(&mut plugin), maker).unwrap();
        drive(&mut engine, &[], 1).unwrap()
    };
    let ran = |ends: BTreeMap<String, End>| {
        ends.into_iter().filter(|(_, end)| *end != KEPT).map(|(unit, _)| unit).collect::<Vec<_>>()
    };
    let by = |unit: &str| scratch.store().records(unit)[0].maker.by.clone();
    assert_eq!(ran(drive_of("/a", &[])).len(), UNITS.len());
    let engine = (ENGINE.to_owned(), incremental::COMMIT.to_owned());
    assert_eq!(by("opened"), [("root".to_owned(), "/a".to_owned()), engine.clone()].into());
    assert_eq!(ran(drive_of("/b", &[])), [""; 0], "the records of the other project hold");
    assert_eq!(ran(drive_of("/b", &one)), ["opened"]);
    let both = [("root".to_owned(), "/b".to_owned()), (ABILITIES.to_owned(), "one".to_owned()), engine];
    assert_eq!(by("opened"), both.into(), "neither name takes the place of the other");
    assert_eq!(ran(drive_of("/a", &one)), [""; 0], "it was made with it, whichever project it is of");
    told();
}

/// Each file below a directory, with its bytes and when it was written.
fn files(dir: &Path) -> BTreeMap<PathBuf, (Vec<u8>, SystemTime)> {
    let (mut found, mut dirs) = (BTreeMap::new(), vec![dir.to_owned()]);
    while let Some(dir) = dirs.pop() {
        for entry in fs::read_dir(&dir).unwrap() {
            let entry = entry.unwrap();
            if entry.file_type().unwrap().is_dir() {
                dirs.push(entry.path());
            } else {
                let written = entry.metadata().unwrap().modified().unwrap();
                found.insert(entry.path(), (fs::read(entry.path()).unwrap(), written));
            }
        }
    }
    found
}

/// The files of a store that are new or were written anew while this ran.
fn written(dir: &Path, does: impl FnOnce()) -> Vec<PathBuf> {
    let before = files(dir);
    does();
    files(dir).into_iter().filter(|(path, now)| before.get(path) != Some(now)).map(|(path, _)| path).collect()
}

/// A record says which engine made it, whatever the caller says under that name, and only a reader looks at that: what an engine of
/// another commit made holds here, and this engine writes no more in the store than where it made that itself, and no record. The
/// control: with an ability more, which is in the same place of a record, a unit starts.
#[test]
fn a_record_names_the_commit_of_its_engine_and_holds_for_an_engine_of_another_one() {
    let _turn = TURN.lock();
    let scratch = Scratch::new();
    let drive_with = |abilities: &[Ability]| {
        let maker = Maker { by: [(ENGINE.to_owned(), "what a caller says".to_owned())].into(), ..Maker::default() };
        let mut plugin = plugin(abilities);
        let mut engine = Engine::new(World::new(scratch.path("")), scratch.store(), Some(&mut plugin), maker).unwrap();
        drive(&mut engine, &[], 1).unwrap()
    };
    let named = |unit: &str| scratch.store().records(unit).iter().map(|one| one.maker.by[ENGINE].clone()).collect();
    let is_kept = |ends: BTreeMap<String, End>| ends.values().all(|end| *end == KEPT);
    assert!(!is_kept(drive_with(&[])));
    let of_this: Vec<String> = named("opened");
    assert_eq!(of_this, [incremental::COMMIT]);
    assert!((0..3).any(|_| is_kept(drive_with(&[]))));
    let of_own = written(&scratch.store_dir(), || assert!(is_kept(drive_with(&[]))));
    let store = scratch.store();
    let records = scratch.store_dir().join("records");
    let old: Vec<PathBuf> = fs::read_dir(&records).unwrap().map(|entry| entry.unwrap().path()).collect();
    for (at_ms, unit) in (1..).zip(UNITS) {
        let record = store.records(unit)[0].clone();
        let mut maker = Maker::clone(&record.maker);
        maker.by.insert(ENGINE.to_owned(), "another commit".to_owned());
        let (name, bytes) = write_records(&store.facts, &maker, at_ms, &[(*record).clone()]);
        fs::write(records.join(name), bytes).unwrap();
    }
    drop(store);
    old.iter().for_each(|path| fs::remove_file(path).unwrap());
    let of_other: Vec<String> = named("opened");
    assert_eq!(of_other, ["another commit"]);
    let of_other = written(&scratch.store_dir(), || assert!(is_kept(drive_with(&[]))));
    assert_eq!(of_other, of_own);
    assert!(!of_other.iter().any(|path| path.starts_with(&records)), "{of_other:?}");
    let one = [ability("one", &[sign(r#"{"own":["opens","#, "", "to read: yes")])];
    assert!(!is_kept(drive_with(&one)));
    let both: Vec<String> = named("opened");
    assert_eq!(both, [incremental::COMMIT, "another commit"]);
    told();
}
