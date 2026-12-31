//! A plug-in that lets a program outside do a part of the work: `<program> <unit>...`.
//!
//! For the unit `a`, the file `a.in` becomes `made/a`, and a process of its own then reads that. The first step can be done outside,
//! by the program that the first argument names: a copy of this one, which is started as `<program> outside <socket>`. Where the
//! engine starts none, the plug-in does the step. It answers for all that the step reads and that it knows of: `a.in`, and the bytes of the
//! program. It says nothing of `hidden`, which the step reads too.
//!
//! The program outside writes its number to `outside.pids`. Where `leaves` is there, it starts a child that goes on for ten minutes and
//! another one that has left it and its session, and writes the numbers of both too. Where `dies` is there, it ends in the middle of a
//! step, and where `waits` is there, a step waits until it is gone. It adds a line to `steps` for each step, and so does the plug-in,
//! with who did it.

use serde_json::{Value, json};
use std::fs;
use std::hash::{DefaultHasher, Hash, Hasher};
use std::io::{BufRead, BufReader, Write, stdin, stdout};
use std::os::unix::net::{UnixListener, UnixStream};
use std::path::{Path, PathBuf};
use std::process::{Command, Stdio};
use std::time::{Duration, Instant};

fn say(reply: &Value) {
    let mut out = stdout().lock();
    writeln!(out, "{reply}").and_then(|()| out.flush()).expect("the engine reads");
}

fn mark(word: &str, unit: &str) {
    if let Some(at) = std::env::var_os("INCREMENTAL_MARK") {
        let _ = PathBuf::from(at).join(word).join(unit).exists();
    }
}

fn add(file: &str, line: &str) {
    let mut file = fs::OpenOptions::new().create(true).append(true).open(file).expect("a file");
    writeln!(file, "{line}").expect("a line");
}

/// Makes `made/<unit>`, which is there whole or not at all.
fn step(unit: &str, who: &str) {
    add("steps", &format!("{who} {unit}"));
    let hidden = fs::read_to_string("hidden").unwrap_or_default();
    let text = fs::read_to_string(format!("{unit}.in")).unwrap_or_default() + &hidden;
    fs::create_dir_all("made").expect("a directory");
    let new = format!("made/{unit}.{}", std::process::id());
    fs::write(&new, text.to_uppercase()).expect("a file");
    fs::rename(new, format!("made/{unit}")).expect("its place");
}

fn is_outside(socket: &str) {
    let mut pids = std::process::id().to_string();
    if Path::new("leaves").exists() {
        let mut child = Command::new("sleep");
        child.arg("600").stdin(Stdio::null()).stdout(Stdio::null()).stderr(Stdio::null());
        pids += &format!(" {}", child.spawn().expect("a child").id());
        let away = "sleep 600 > /dev/null 2> /dev/null & echo $!";
        let mut parent = Command::new("setsid");
        let left = parent.args(["sh", "-c", away]).stdin(Stdio::null()).output().expect("a child that leaves");
        pids += &format!(" {}", String::from_utf8(left.stdout).expect("a number").trim());
    }
    fs::write("outside.pids", pids).expect("a file");
    println!("the program outside says this to a person");
    let mut to = UnixStream::connect(socket).expect("the plug-in");
    for unit in BufReader::new(to.try_clone().expect("the same")).lines() {
        if Path::new("dies").exists() {
            fs::write("made/half", "half").expect("a file");
            std::process::exit(7);
        }
        step(&unit.expect("a unit"), "outside");
        while Path::new("waits").exists() {
            std::thread::sleep(Duration::from_millis(5));
        }
        writeln!(to, "done").expect("the plug-in reads");
    }
}

/// The program outside, as the plug-in talks to it.
struct Outside(BufReader<UnixStream>);

impl Outside {
    fn wait_for(at: &UnixListener) -> Self {
        at.set_nonblocking(true).expect("a socket");
        let begin = Instant::now();
        loop {
            match at.accept() {
                Ok((with, _)) => {
                    with.set_nonblocking(false).expect("a socket");
                    return Self(BufReader::new(with));
                }
                Err(error) => assert!(begin.elapsed() < Duration::from_secs(60), "nobody came: {error}"),
            }
            std::thread::sleep(Duration::from_millis(5));
        }
    }

    /// Whether it did the step.
    fn does(&mut self, unit: &str) -> bool {
        let mut said = String::new();
        let is_asked = writeln!(self.0.get_mut(), "{unit}").is_ok();
        is_asked && self.0.read_line(&mut said).is_ok() && said == "done\n"
    }
}

fn main() {
    let words: Vec<String> = std::env::args().skip(1).collect();
    match &words[..] {
        [word, socket] if word == "outside" => return is_outside(socket),
        [word, unit] if word == "unit" => {
            mark("begin", unit);
            print!("{}", fs::read_to_string(format!("made/{unit}")).expect("what the step made"));
            mark("end", unit);
            return;
        }
        _ => {}
    }
    let (program, units) = words.split_first().expect("the program outside");
    // No other run has it.
    let dir = std::env::temp_dir().join(format!("outside-plugin-{}", std::process::id()));
    fs::create_dir(&dir).expect("a directory");
    let socket = dir.join("socket");
    let at = UnixListener::bind(&socket).expect("a socket");
    let outside = json!([program, "outside", socket]);
    say(&json!({"plugin": {"speaks": 3, "name": "outside", "version": "1", "outside": outside}}));
    let mut lines =
        stdin().lock().lines().map(|line| serde_json::from_str::<Value>(&line.expect("a line")).expect("a request"));
    let first = lines.next().expect("whether it is there");
    let is_there = first["outside"].as_bool().unwrap_or_else(|| panic!("not this first: {first}"));
    let mut outside = is_there.then(|| Outside::wait_for(&at));
    fs::remove_dir_all(&dir).expect("it is there");
    for request in lines {
        if let Some(asked) = request["answer"]["questions"].as_array() {
            let answer = |question: &Value| match question {
                _ if question.get("units").is_some() => {
                    json!({"value": units.iter().map(|unit| json!({"unit": unit})).collect::<Vec<_>>()})
                }
                _ if question.get("asks").is_some() => {
                    json!({"value": {"asks": [{"own": ["source", question["asks"]]}, {"own": ["program", ""]}]}})
                }
                _ if question["own"][0] == "source" => {
                    let file = format!("{}.in", question["own"][1].as_str().expect("a unit"));
                    let text = fs::read_to_string(&file).unwrap_or_default();
                    json!({"answer": text, "rests_on": [{"file": file}], "complete": true})
                }
                _ if question["own"][0] == "program" => {
                    let mut digest = DefaultHasher::new();
                    fs::read(program).unwrap_or_default().hash(&mut digest);
                    json!({"answer": digest.finish().to_string(), "rests_on": [{"file": program}], "complete": true})
                }
                _ => json!("yes"),
            };
            say(&json!({"answers": asked.iter().map(answer).collect::<Vec<_>>()}));
            continue;
        }
        for unit in request["run"]["units"].as_array().into_iter().flatten() {
            let name = unit["unit"].as_str().expect("its name");
            let is_made = match &mut outside {
                Some(outside) => outside.does(name),
                None => {
                    step(name, "plug-in");
                    true
                }
            };
            if !is_made {
                let word = "the program outside has ended, so nobody made what it needs";
                say(&json!({"ran": {"unit": name, "ended": "failed", "word": word, "outputs": {}}}));
                continue;
            }
            let me = std::env::current_exe().expect("this");
            let done =
                Command::new(me).args(["unit", name]).stdin(Stdio::null()).output().expect("a process of its own");
            let found = String::from_utf8(done.stdout).expect("a text");
            say(&json!({"ran": {"unit": name, "ended": "done", "outputs": {"found": {"text": found}}}}));
        }
        say(&json!({"done": request["run"]["id"]}));
    }
}
