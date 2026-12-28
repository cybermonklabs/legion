//! The same as a program: a line of JSON for each module comes in, and a line goes out. With `once` it answers one line and ends.

use leancall::Records;
use serde::{Deserialize, Serialize};
use std::collections::HashMap;
use std::io::{BufRead, Write};

#[derive(Deserialize)]
#[serde(rename_all = "snake_case")]
enum Line {
    Keep {
        module: String,
        then: Vec<u64>,
    },
    Holds {
        module: String,
        now: Vec<u64>,
    },
    /// The keys that a module's compile read.
    Keys {
        module: String,
        keys: Vec<u64>,
    },
    /// The keys that differ in an import.
    Changed {
        import: String,
        keys: Vec<u64>,
    },
    /// Whether that module read one of the keys that differ in that import.
    Reads {
        module: String,
        import: String,
    },
}

#[derive(Serialize)]
struct Verdict<'a> {
    module: &'a str,
    holds: bool,
}

fn bytes(all: &[u64]) -> Vec<u8> {
    all.iter().flat_map(|one| one.to_le_bytes()).collect()
}

fn main() {
    let mut records = Records::default();
    let mut keys = HashMap::new();
    let mut to = std::io::stdout().lock();
    for line in std::io::stdin().lock().lines() {
        match serde_json::from_str(&line.unwrap()).unwrap() {
            Line::Keep { module, then } => records.keep(module.as_bytes(), &bytes(&then)),
            Line::Keys {
                module: name,
                keys: all,
            }
            | Line::Changed {
                import: name,
                keys: all,
            } => {
                keys.insert(name, bytes(&all));
            }
            Line::Reads { module, import } => {
                let holds = !leancall::reads(&keys[&module], &keys[&import]);
                serde_json::to_writer(
                    &mut to,
                    &Verdict {
                        module: &module,
                        holds,
                    },
                )
                .unwrap();
                to.write_all(b"\n").and_then(|()| to.flush()).unwrap();
            }
            Line::Holds { module, now } => {
                let holds = records.holds(module.as_bytes(), &bytes(&now));
                serde_json::to_writer(
                    &mut to,
                    &Verdict {
                        module: &module,
                        holds,
                    },
                )
                .unwrap();
                to.write_all(b"\n").and_then(|()| to.flush()).unwrap();
            }
        }
    }
}
