//! A plug-in for a toy language. It knows nothing of the engine but its messages, as a plug-in in any language would.
//!
//! Its project is one file, lines.txt, with three units of work, and names.txt for a fourth:
//!
//! - `upper` writes lines.txt in capitals to upper.txt. All that it asks is known before it runs.
//! - `count` counts the lines of upper.txt, so it needs `upper`. Nothing is known before it runs.
//! - `first` repeats the first line of lines.txt. It asks a question of this language: `["line", "1"]`.
//! - `greet` is there where names.txt is, which has lines `name=value`. It looks for `who` in it, and uses nothing else of it.
//!   So it runs again only when `who` gets another value, comes or goes.
//!
//! Each answer says all that it rests on, so the engine keeps it, and next time asks only what it rests on.

use serde_json::{Value, json};
use std::collections::BTreeMap;
use std::fs;
use std::io::{BufRead, Write, stdin, stdout};

fn read(path: &str) -> String {
    fs::read_to_string(path).unwrap_or_default()
}

/// A line of lines.txt, or false where there is none.
fn line(number: &str) -> Value {
    let text = read("lines.txt");
    let number: usize = number.parse().unwrap_or_default();
    text.lines().nth(number.wrapping_sub(1)).map_or(json!(false), |line| json!(line))
}

/// The value of each name in a file with lines `name=value`.
fn values(path: &str) -> BTreeMap<String, String> {
    let text = read(path);
    let pairs = text.lines().filter_map(|line| line.split_once('='));
    pairs.map(|(name, value)| (name.to_owned(), value.to_owned())).collect()
}

/// The number of a name (FNV-1a). It has to be the same for as long as the version of the plug-in is.
fn number(name: &str) -> u64 {
    name.bytes().fold(0xcbf2_9ce4_8422_2325, |hash, byte| (hash ^ u64::from(byte)).wrapping_mul(0x0100_0000_01b3))
}

/// The names that have another value in one of these files than in the other. A name that is in one alone has one too.
fn differs(two: &Value) -> Value {
    let values = |side: &str| match (&two[side]["answer"], two[side]["file"].as_str()) {
        (Value::Bool(false), _) => Some(BTreeMap::new()),
        (_, file) => file.map(values),
    };
    let (Some(then), Some(now)) = (values("then"), values("now")) else { return Value::Null };
    let names = then.keys().chain(now.keys()).filter(|name| then.get(*name) != now.get(*name));
    json!([[[0], names.map(|name| number(name)).collect::<Vec<_>>()]])
}

fn answer(question: &Value) -> Value {
    if question.get("units").is_some() {
        let mut units =
            vec![json!({"unit": "upper"}), json!({"unit": "count", "needs": ["upper"]}), json!({"unit": "first"})];
        if fs::exists("names.txt").unwrap_or_default() {
            units.push(json!({"unit": "greet", "sees": [{"file": "names.txt"}]}));
        }
        return json!({"value": units, "rests_on": [{"file": "names.txt"}], "complete": true});
    }
    if question.get("may_keep").is_some() {
        return json!({"answer": "yes", "rests_on": [], "complete": true});
    }
    if let Some(unit) = question.get("asks") {
        let known = json!({"asks": [{"file": "lines.txt"}], "complete": true});
        let value = if unit == "upper" { known } else { json!({}) };
        return json!({"value": value, "rests_on": [], "complete": true});
    }
    match question["own"][1].as_str() {
        Some(number) if question["own"][0] == "line" => {
            json!({"answer": line(number), "rests_on": [{"file": "lines.txt"}], "complete": true})
        }
        _ => Value::Null,
    }
}

fn run(unit: &str) -> Value {
    match unit {
        "upper" => match fs::write("upper.txt", read("lines.txt").to_uppercase()) {
            Ok(()) => {
                // Before it says that a unit with a file ended, a plug-in waits until the clock of the file system moved
                // after that file was written. The longest tick of a kernel's clock is 10 ms.
                std::thread::sleep(std::time::Duration::from_millis(10));
                json!({"unit": unit, "ended": "done", "outputs": {"text": {"path": "upper.txt"}}})
            }
            Err(error) => json!({"unit": unit, "ended": "failed", "word": error.to_string()}),
        },
        "count" => {
            let count = read("upper.txt").lines().count().to_string();
            let asked = json!([{"output": ["upper", "text"]}]);
            json!({"unit": unit, "ended": "done", "outputs": {"count": {"text": count}}, "asked": asked, "complete": true})
        }
        "greet" => {
            let who = values("names.txt").remove("who").unwrap_or_else(|| "nobody".to_owned());
            let used = json!({"keys": [[[0], [number("who")]]]});
            let outputs = json!({"greeting": {"text": format!("hello {who}")}});
            json!({"unit": unit, "ended": "done", "outputs": outputs, "used": used, "complete": true})
        }
        _ => {
            let first = line("1");
            let asked = json!([[{"own": ["line", "1"]}, first]]);
            if first == false {
                return json!({"unit": unit, "ended": "failed", "word": "lines.txt has no line", "asked": asked});
            }
            json!({"unit": unit, "ended": "done", "outputs": {"line": {"text": first}}, "asked": asked, "complete": true})
        }
    }
}

fn say(reply: &Value) -> std::io::Result<()> {
    let mut out = stdout().lock();
    writeln!(out, "{reply}")?;
    out.flush()
}

fn main() -> std::io::Result<()> {
    say(&json!({"plugin": {"speaks": 3, "name": "toy", "version": "1"}}))?;
    for request in stdin().lock().lines() {
        let request: Value = serde_json::from_str(&request?)?;
        if let Some(asked) = request["answer"]["questions"].as_array() {
            say(&json!({"answers": asked.iter().map(answer).collect::<Vec<_>>()}))?;
            continue;
        }
        if let Some(pairs) = request["differs"].as_array() {
            say(&json!({"differs": pairs.iter().map(differs).collect::<Vec<_>>()}))?;
            continue;
        }
        for unit in request["run"]["units"].as_array().into_iter().flatten() {
            let mut ran = run(unit["unit"].as_str().unwrap_or_default());
            ran["observed_by"] = json!("plug-in");
            say(&json!({"ran": ran}))?;
        }
        say(&json!({"done": request["run"]["id"]}))?;
    }
    Ok(())
}
