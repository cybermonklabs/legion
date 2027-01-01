//! The record of what a build decided: one line of JSON for each module and each step that makes native code.
//!
//! The first line is the build: when it began (`began_ms`, in milliseconds since 1970), the commit of this program (`program`),
//! the root, the store, and whether its modules compile on a build service. Of a unit:
//!
//! - `unit`: its name.
//! - `is`: `kept`, `restored` (the result came back from the store), `ran`, `failed`, `cannot_run`, or `unplaced` (an output of its
//!   result can not come to its place).
//! - `reason`: a sentence, as in the output of the build. `why`: for one that ran, the question with the answers of then and now.
//! - `from`: for one that is kept or restored, the record of the run that made the result (`record`), and when that was written
//!   (`at_ms`). Where a later run stated anew what the result rests on, and the result held by that record, `holds_by` is that
//!   record, with its time, and `from` has no time: the store keeps the newest statement of a run alone, and not when the run was.
//! - `record`: for one that ran, the record that it has now. Later builds name it in `from`.

use incremental::drive::End;
use incremental::engine::Engine;
use incremental::say::line;
use incremental::store::Record;
use incremental::{COMMIT, On as _, Result};
use serde_json::{Value, json};
use std::collections::BTreeMap;
use std::fs::OpenOptions;
use std::io::{BufWriter, Write as _};
use std::path::Path;

/// Writes the decisions of a build that began then into this file, after the last one that decided something. Those of a build that
/// began once more (`is_more`) go behind the first ones, with a first line of their own.
pub fn write(file: &Path, is_more: bool, build: &Value, engine: &Engine, ends: &BTreeMap<String, End>) -> Result<()> {
    let to = OpenOptions::new().create(true).write(true).append(is_more).truncate(!is_more).open(file);
    let to = to.on(file.display())?;
    let mut to = BufWriter::with_capacity(1 << 20, to);
    writeln!(to, "{build}").on(file.display())?;
    for (unit, end) in ends {
        writeln!(to, "{}", decision(engine, unit, end)).on(file.display())?;
    }
    to.flush().on(file.display())
}

/// The first line of the record.
pub fn of_build(began_ms: u64, root: &Path, store: &Path, is_on_service: bool) -> Value {
    json!({"began_ms": began_ms, "program": COMMIT, "root": root, "store": store, "is_on_service": is_on_service})
}

fn decision(engine: &Engine, unit: &str, end: &End) -> Value {
    let store = engine.store();
    let named = |record: &Record| json!({"record": record.id, "at_ms": record.at_ms});
    let said = line(unit, end, "");
    let reason = said.split_once(": ").map_or(said.as_str(), |(_, reason)| reason);
    let (is, why) = match end {
        End::Kept(_) => ("kept", None),
        End::Restored(_) => ("restored", None),
        End::Ran(why, _) => ("ran", Some(why)),
        End::Failed(why, _) => ("failed", Some(why)),
        End::CannotRun(_) => ("cannot_run", None),
        End::Unplaced(_) => ("unplaced", None),
    };
    let mut row = json!({"unit": unit, "is": is, "reason": reason});
    if let Some(why) = why {
        row["why"] = json!(why);
    }
    match end {
        End::Kept(_) | End::Restored(_) => {
            if let Some(held) = engine.used(unit) {
                let first = held.first();
                if first == held.id {
                    row["from"] = named(&held);
                } else {
                    row["from"] = json!({"record": first});
                    row["holds_by"] = named(&held);
                }
            }
        }
        End::Ran(..) => {
            if let Some(record) = store.records(unit).first() {
                row["record"] = named(record);
            }
        }
        _ => {}
    }
    row
}

#[cfg(test)]
mod tests {
    use super::*;
    use incremental::facts::Notes;
    use incremental::message::{Answer, Complete, Ended, Given, Kept, Observer, Question, Unit};
    use incremental::store::{Maker, Store};
    use incremental::world::World;
    use std::path::PathBuf;
    use std::rc::Rc;

    /// A store with the record of a run of the unit `u`, and, where `is_stated_anew`, a later record that states it anew. Gives its
    /// directory, the record of the run, and the newest record.
    fn store(name: &str, is_stated_anew: bool) -> (PathBuf, Rc<Record>, Rc<Record>) {
        let dir = std::env::temp_dir().join(format!("leanplug-decisions-{name}-{}", std::process::id()));
        let _ = std::fs::remove_dir_all(&dir);
        let at = dir.join("store");
        let mut store = Store::open(&at).unwrap();
        let may = store.facts.note(Question::MayKeep("u".to_owned()), Answer::Found("yes".to_owned()));
        let asks = store.facts.note(Question::Asks("u".to_owned()), Answer::Found(String::new()));
        let run = Record {
            id: String::new(),
            of: None,
            unit: "u".to_owned(),
            maker: Rc::default(),
            at_ms: 0,
            standpoint: None,
            under: 0,
            took_ms: 0,
            ended: Ended::Done,
            complete: Complete::Yes,
            observed_by: Some(Observer::PlugIn),
            outputs: BTreeMap::from([("text".to_owned(), Kept::Text("u".to_owned()))]),
            notes: vec![Notes::from([may, asks])],
            sees: None,
            carried: Vec::new(),
        };
        let maker = Rc::new(Maker::default());
        store.write(&maker, vec![run]).unwrap();
        let run = Store::open(&at).unwrap().records("u")[0].clone();
        if is_stated_anew {
            let again = Record { id: String::new(), of: Some(run.id.clone()), ..Record::clone(&run) };
            Store::open(&at).unwrap().write(&maker, vec![again]).unwrap();
        }
        let newest = Store::open(&at).unwrap().records("u")[0].clone();
        (dir, run, newest)
    }

    /// The line of `u`, which is kept by the newest record of the store.
    fn line_of_kept(dir: PathBuf) -> Value {
        let store = Store::open(&dir.join("store")).unwrap();
        let mut engine = Engine::new(World::new(dir.clone()), store, None, Maker::default()).unwrap();
        engine.found(None, vec![(Question::MayKeep("u".to_owned()), Given::Answer(Answer::Found("yes".to_owned())))]);
        let unit: Unit = serde_json::from_value(json!({"unit": "u"})).unwrap();
        engine.hold(&[unit]).unwrap();
        let line = decision(&engine, "u", &End::Kept(Observer::PlugIn));
        let _ = std::fs::remove_dir_all(&dir);
        line
    }

    #[test]
    fn a_result_is_from_the_record_of_its_run_with_its_time() {
        let (dir, run, newest) = store("run", false);
        assert_eq!(run.id, newest.id);
        let line = line_of_kept(dir);
        assert_eq!(line["from"], json!({"record": run.id, "at_ms": run.at_ms}));
        assert!(line.get("holds_by").is_none(), "{line}");
    }

    #[test]
    fn a_result_that_a_later_run_stated_anew_is_from_the_record_of_its_run_and_holds_by_the_later_one() {
        let (dir, run, again) = store("again", true);
        assert_eq!(again.of.as_deref(), Some(run.id.as_str()), "the newest record states that of the run anew");
        let line = line_of_kept(dir);
        // The store keeps the newest statement of a run alone, and so not the time of the run.
        assert_eq!(line["from"], json!({"record": run.id}));
        assert_eq!(line["holds_by"], json!({"record": again.id, "at_ms": again.at_ms}));
    }
}
