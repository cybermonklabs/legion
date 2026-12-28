//! A plug-in for a toy language. It knows nothing of the engine but its messages, as a plug-in in any language would.
//!
//! Its project is one file, lines.txt, and three units of work:
//!
//! - `upper` writes lines.txt in capitals to upper.txt. All that it asks is known before it runs.
//! - `count` counts the lines of upper.txt, so it needs `upper`. Nothing is known before it runs.
//! - `first` repeats the first line of lines.txt. It asks a question of this language: `["line", "1"]`.
//!
//! Each answer says all that it rests on, so a run without the plug-in (`run --if-unchanged`) can keep each unit.

use serde_json::{Value, json};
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

fn answer(question: &Value) -> Value {
    if question.get("units").is_some() {
        let units = json!([{"unit": "upper"}, {"unit": "count", "needs": ["upper"]}, {"unit": "first"}]);
        return json!({"value": units, "rests_on": [], "complete": true});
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
        for unit in request["run"]["units"].as_array().into_iter().flatten() {
            let mut ran = run(unit["unit"].as_str().unwrap_or_default());
            ran["observed_by"] = json!("plug-in");
            say(&json!({"ran": ran}))?;
        }
        say(&json!({"done": request["run"]["id"]}))?;
    }
    Ok(())
}
