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
//!   (`at_ms`). `holds_by` is the record by which it held, where a later run stated anew what the result rests on.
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
                let first = store.record(held.first()).unwrap_or(&held);
                row["from"] = named(first);
                if first.id != held.id {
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
