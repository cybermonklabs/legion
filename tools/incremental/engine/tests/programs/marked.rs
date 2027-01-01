//! A plug-in that says nothing of what its units use. It only marks where each begins and ends.
//!
//! Its arguments are the units: `name=how:what`, such as `one=read:a.txt`. A unit gives what it found as a text.
//!
//! With `HAND_OUT` set it reads `plan.txt` for itself and starts a process for each unit, which marks it. A unit `told:`
//! gets the first line of that as an argument, and the plug-in has no question for it: a fault that the kit has to find. A unit
//! `asks:` asks it for that line, and it says that only the ends of units change it: another such fault. `memory` is a
//! directory of its own that every unit reads and writes, and it answers for that. It answers for `gone` too, which a unit
//! can make and remove. Before it says that a unit with a file ended, it waits until the clock moved after that file was
//! written, as every plug-in has to. It starts each process with the variable of a word `set:<name>:<value>`, where `{root}` is
//! the root. A word `hears:<name>` goes into its first line, and `place:<name>:<path>` names a place there. A unit `sets:<file>`
//! starts a program with `WHERE`, whose value is a slash and what the file says.
//!
//! A unit `start:` runs `prog`, a copy of this program in the project, and names that file in a part of the start. `prog` looks
//! at `$INCREMENTAL_MARK/ready/<unit>` and then does what follows: `nothing`, `read:<path>`, `child` (it starts itself again,
//! and the child marks nothing) or `again` (it becomes itself again in the same process). With `never` it does not look, and with
//! `late` it reads its file before the look and again after it. With `looks` it asks before the look where its file is, and with
//! `looks-late` it asks after it too what lies there. For a unit `warm:` this very process reads `prog`, looks, and does nothing more.
//!
//! A unit `after:<path>:<what>` is as `start:`, with a copy of the program at that path, and `bytes` stands for it where the program
//! used it after its start. With `swaps` it puts another file into its place and reads that. With `memory` it reads itself and
//! `store/x`, and a second part says that `store` is the memory of this program.
//!
//! A unit `by:<program>,<program>:<line>` gives the line to a shell, and says that `store` is the memory of these programs. If one
//! of them is below `tools`, it answers for `tools` too. A unit `startby:<program>,<program>:<what>` is as `start:`, and its part
//! names these programs too. `me` is this one. A unit `unless:` is as `by:`, and its part has no file where it looked at `store/last`.
//!
//! A unit `needs:<file>:<line>` gives the line to a shell, and the plug-in says before it runs that it needs that file.
//!
//! A unit `claims:<file>:<line>` gives the line to a shell, and the plug-in says that the unit changed that file, whatever it did.
//!
//! A unit `helped:<file>:<line>` reads the file, marks its end, and only then gives the line to a shell: a process outside the units
//! that the unit started. The plug-in says before it runs that it needs that file, and says that it ended only once `memory/wrote`
//! and `memory/back` are there. A unit `leaves:<file>:<line>` is the same, but leaves the shell running: the plug-in says that it
//! ended at once, then makes `memory/said`, and reads no more requests until `memory/wrote` and `memory/back` are there. A unit
//! `outlives:<file>:<line>` is the same as `leaves:`, but after `memory/said` the plug-in waits only until the shell made
//! `memory/alive`: the run can end while the shell still runs. A unit `makes:<file>:<line>` is the same as `leaves:`, but it
//! writes the file in capitals into `<file>.made`, its output, as `copy:` does. A unit `makesearly:<file>:<line>` is the same as
//! `makes:`, but it starts the shell before it marks its end, so that the shell still runs at the mark. A unit
//! `makeslate:<file>:<line>` is the same as `makes:`, but the plug-in says before it runs that it needs `late` too, which the unit
//! itself never reads.
//!
//! With `HAND_OUT` a unit can lose its end: the line of `cut:<line>` ends the process that marks the unit, the plug-in ends that of
//! `limited:<line>` once the file `started` is there, and `unbuilt:` never gets a process. Each of them failed.
//!
//! A word `edits-taken:<file>:<text>` asks for the lines that say when the engine needs the files of a request no more, and writes that
//! file at the first of them.
//!
//! With the word `loads` among the units it names `load.sh` as the program that loads the project, and no answer rests on it.
//!
//! The program of a unit `start:` can also say, in capitals so that no output holds a path as it stands: `variable:<NAME>`, the
//! value of that variable as it got it; `environ:<NAME>`, the same as `/proc/self/environ` has it; or `maps`, the path of its
//! own file as `/proc/self/maps` names it.
//!
//! With the word `hands-where` among the units it hands the program of each unit `start:` the variable `WHERE`, the root and
//! `/x`, and says nothing of it. It learns the root from the link in `/proc/self/fd` of a file of the project that it opened by
//! its relative path. With `hands-where-cwd` it learns the root by `getcwd`, and with `hands-nowhere` the value is `nowhere`.

use serde_json::{Value, json};
use std::io::{BufRead, Write, stdin, stdout};
use std::path::PathBuf;

fn mark(word: &str, unit: &str) {
    if let Some(at) = std::env::var_os("INCREMENTAL_MARK") {
        let _ = PathBuf::from(at).join(word).join(unit).exists();
    }
}

/// The root, as the link in `/proc/self/fd` of a file of the project that this process opened by its relative path names it.
fn root_by_a_link() -> String {
    use std::os::fd::AsRawFd;
    let file = std::fs::File::open("data/plain.txt").expect("a file of the project");
    let at = std::fs::read_link(format!("/proc/self/fd/{}", file.as_raw_fd())).expect("its link");
    at.parent().and_then(std::path::Path::parent).expect("the root").display().to_string()
}

fn names(dir: &str) -> std::io::Result<String> {
    let names = std::fs::read_dir(dir)?.map(|entry| Ok(entry?.file_name().display().to_string()));
    let mut names = names.collect::<std::io::Result<Vec<_>>>()?;
    names.sort();
    Ok(names.join(" "))
}

fn work(name: &str, how: &str, what: &str) -> Value {
    let text = |found: std::io::Result<String>| found.unwrap_or_else(|error| error.kind().to_string());
    let found = match how {
        "read" => text(std::fs::read_to_string(what)),
        // Reads the whole path that stands in the file `what`, as work that knows where the project is.
        "follow" => {
            let at = text(std::fs::read_to_string(what));
            text(std::fs::read_to_string(at.trim()))
        }
        // The same with a whole path that it puts together: the file holds the root without its first slash, so no file
        // holds the path that the call gets, and none holds the root as it stands.
        "pieces" => {
            let part = text(std::fs::read_to_string(what));
            text(std::fs::read_to_string(format!("/{}/data/target.txt", part.trim())))
        }
        "list" => text(names(what)),
        "sets" => {
            let at = format!("/{}/data", text(std::fs::read_to_string(what)).trim());
            let ended = std::process::Command::new("/bin/true").env("WHERE", at).status().expect("a program");
            assert!(ended.success());
            "started".to_owned()
        }
        "told" | "asks" => what.to_owned(),
        "link" => text(std::fs::read_link(what).map(|to| to.display().to_string())),
        "variable" => std::env::var(what).unwrap_or_else(|_| "not set".to_owned()),
        // Writes where it is into a file, in letters that say it otherwise.
        "where" => {
            let at = std::env::current_dir().expect("a directory").display().to_string();
            std::fs::write(what, at.to_uppercase()).expect("its output");
            incremental::clock::settle(&[PathBuf::from(what)]);
            return json!({"file": {"path": what}});
        }
        "helped" | "leaves" | "outlives" => {
            text(std::fs::read_to_string(what.split_once(':').expect("a file and a line").0))
        }
        // Writes the file in capitals into `<file>.made`, as `copy:` does.
        "makes" | "makesearly" | "makeslate" => {
            let file = what.split_once(':').expect("a file and a line").0;
            let made = format!("{file}.made");
            std::fs::write(&made, text(std::fs::read_to_string(file)).to_uppercase()).expect("its output");
            incremental::clock::settle(&[PathBuf::from(&made)]);
            return json!({"file": {"path": made}});
        }
        "shell" | "by" | "unless" | "needs" | "claims" | "cut" | "limited" => {
            let is_whole = ["shell", "cut", "limited"].contains(&how);
            let line = if is_whole { what } else { what.split_once(':').expect("programs or a file, and a line").1 };
            let out = std::process::Command::new("/bin/sh").args(["-c", line]).output();
            text(out.map(|out| String::from_utf8_lossy(&out.stdout).into_owned()))
        }
        // Reads a file and writes it in capitals beside it.
        "copy" => {
            let made = format!("{what}.made");
            std::fs::write(&made, text(std::fs::read_to_string(what)).to_uppercase()).expect("its output");
            incremental::clock::settle(&[PathBuf::from(&made)]);
            return json!({"file": {"path": made}});
        }
        // The same without the wait: a fault that the kit has to find.
        "hasty" => {
            let made = format!("{what}.made");
            std::fs::write(&made, text(std::fs::read_to_string(what)).to_uppercase()).expect("its output");
            return json!({"file": {"path": made}});
        }
        // Looks for its cache without following a link, and writes it where nothing lies, as an interpreter does.
        "cache" => {
            if std::fs::symlink_metadata(what).is_err() {
                std::fs::write(what, "cache").expect("its cache");
            }
            "cached".to_owned()
        }
        // The unit's own program, which does the rest.
        "start" | "startby" | "after" => {
            let (first, rest) = what.split_once(':').unwrap_or_default();
            let what = if how == "start" { what } else { rest };
            let program = if how == "after" { format!("./{first}") } else { "./prog".to_owned() };
            let out = std::process::Command::new(program).args(["started", name, what]).output();
            text(out.map(|out| String::from_utf8_lossy(&out.stdout).into_owned()))
        }
        "warm" => {
            drop(std::fs::read("prog"));
            mark("ready", name);
            "warm".to_owned()
        }
        // Looks there as "cache" does, and writes nothing.
        "peek" => if std::fs::symlink_metadata(what).is_ok() { "found" } else { "absent" }.to_owned(),
        // Looks there as "cache" does, and writes its cache too where it says so. Then it says in its memory that it looked,
        // and waits until somebody else puts a file there, or changes the one that it wrote.
        "wait" | "waitcache" => {
            let found = std::fs::symlink_metadata(what).is_ok();
            if !found && how == "waitcache" {
                std::fs::write(what, "cache").expect("its cache");
            }
            std::fs::write("memory/looked", "").expect("its memory");
            let is_done = || match how {
                "wait" => std::fs::symlink_metadata(what).is_ok(),
                _ => std::fs::read_to_string(what).is_ok_and(|now| now != "cache"),
            };
            for _ in 0..3000 {
                if is_done() {
                    break;
                }
                std::thread::sleep(std::time::Duration::from_millis(10));
            }
            if found { "found" } else { "absent" }.to_owned()
        }
        _ => panic!("no unit works like {how}"),
    };
    json!({"found": {"text": found}})
}

fn say(reply: &Value) {
    let mut out = stdout().lock();
    writeln!(out, "{reply}").and_then(|()| out.flush()).expect("the engine reads");
}

fn remember(unit: &str) {
    let _ = std::fs::read_dir("memory").map(Iterator::count);
    let log = std::fs::OpenOptions::new().create(true).append(true).open("memory/log");
    writeln!(log.expect("its memory"), "{unit}").expect("its memory");
}

/// Stands for the bytes of a program, wherever that lies.
fn bytes(at: &str) -> String {
    format!("{} bytes", std::fs::read(at).map_or(0, |bytes| bytes.len()))
}

fn first_line() -> String {
    let plan = std::fs::read_to_string("plan.txt").unwrap_or_default();
    plan.lines().next().unwrap_or_default().to_owned()
}

/// The program of a unit `start:`.
fn started(unit: &str, what: &str) {
    let itself = std::env::args().next().expect("its own name");
    if what == "late" {
        drop(std::fs::read(&itself));
    }
    // As some runtimes do before the program's own code, to know its name.
    if ["looks", "looks-late"].contains(&what) {
        drop(std::fs::read_link("/proc/self/exe").expect("its own path"));
    }
    if what != "never" {
        mark("ready", unit);
    }
    match what.split_once(':') {
        // In capitals, so that no output holds a path as it stands.
        Some(("variable", name)) => return print!("{}", std::env::var(name).unwrap_or_default().to_uppercase()),
        Some(("environ", name)) => {
            let all = std::fs::read("/proc/self/environ").expect("its variables");
            let named = format!("{name}=");
            let value = all.split(|byte| *byte == 0).find_map(|one| one.strip_prefix(named.as_bytes()));
            return print!("{}", String::from_utf8_lossy(value.unwrap_or_default()).to_uppercase());
        }
        _ if what == "maps" => {
            let maps = std::fs::read_to_string("/proc/self/maps").expect("its maps");
            let own =
                maps.lines().filter_map(|line| line.split_whitespace().nth(5)).find(|path| path.ends_with("/prog"));
            return print!("{}", own.unwrap_or_default().to_uppercase());
        }
        Some(("read", path)) => drop(std::fs::read(path).expect("the file")),
        // As `follow` of a unit, but in the program that the unit started: the whole path stands in the file `path`.
        Some(("follow", path)) => {
            let at = std::fs::read_to_string(path).expect("the file");
            drop(std::fs::read(at.trim()).expect("the file that it names"));
        }
        _ if what == "late" => drop(std::fs::read(&itself)),
        _ if what == "swaps" => {
            let mut other = std::fs::read(&itself).expect("its own file");
            other.push(b'\n');
            std::fs::write("other", other).expect("another file");
            std::fs::rename("other", &itself).expect("its place");
            drop(std::fs::read(&itself));
        }
        _ if what == "memory" => {
            drop(std::fs::read(&itself).expect("its own file"));
            drop(std::fs::read("store/x").expect("its memory"));
        }
        _ if what == "looks-late" => drop(std::fs::symlink_metadata(&itself).expect("its own file")),
        _ if what == "child" => {
            let child = std::process::Command::new(&itself).arg("quiet").status().expect("a child");
            assert!(child.success());
        }
        Some(("cat", path)) => {
            let cat = std::process::Command::new("/bin/cat").arg(path).output().expect("a program");
            assert!(cat.status.success());
        }
        _ if what == "again" => {
            let error = std::os::unix::process::CommandExt::exec(std::process::Command::new(&itself).arg("quiet"));
            panic!("it did not start again: {error}");
        }
        _ => assert!(["nothing", "never", "looks"].contains(&what), "no program of a unit works like {what}"),
    }
    print!("{what}");
}

fn main() {
    let mut units: Vec<String> = std::env::args().skip(1).collect();
    match units.first().map(String::as_str) {
        Some("started") => return started(&units[1], &units[2]),
        // The child of a unit's program.
        Some("quiet") => return,
        _ => {}
    }
    let hands_out = std::env::var_os("HAND_OUT").is_some();
    let mut plan = String::new();
    if units.first().is_some_and(|word| word == "work" || word == "alone") {
        let (name, work_of) = units[1].split_once('=').expect("a unit");
        let (how, what) = work_of.split_once(':').expect("how and what");
        mark("begin", name);
        if units[0] == "work" {
            remember(name);
        }
        let outputs = work(name, how, what);
        let line = what.split_once(':').map(|(_, line)| line);
        // The shell of a unit other than `helped:` puts the line in the background, and so leaves it running.
        let shell = |line: &str| {
            let line =
                if how == "helped" { line.to_owned() } else { format!("( {line} ) </dev/null >/dev/null 2>&1 &") };
            let done = std::process::Command::new("/bin/sh").args(["-c", &line]).status().expect("a shell");
            assert!(done.success(), "{line} failed");
        };
        if let ("makesearly", Some(line)) = (how, line) {
            shell(line);
        }
        mark("end", name);
        if let ("helped" | "leaves" | "outlives" | "makes" | "makeslate", Some(line)) = (how, line) {
            shell(line);
        }
        return say(&outputs);
    }
    if hands_out {
        plan = std::fs::read_to_string("plan.txt").unwrap_or_default();
        std::fs::create_dir_all("memory").expect("its memory");
    }
    // One that can go on with one plan only, as with a source that has to compile.
    if units.iter().any(|unit| unit == "stops") && plan != "it compiles" {
        std::process::exit(1);
    }
    let root = if hands_out { std::env::current_dir().expect("the root").display().to_string() } else { String::new() };
    let words = units.iter().filter(|unit| !unit.contains('='));
    let words: Vec<Vec<String>> =
        words.map(|word| word.splitn(3, ':').map(|part| part.replace("{root}", &root)).collect()).collect();
    let of = |kind: &'static str| words.iter().filter(move |word| word[0] == kind);
    let (sets, hears): (Vec<_>, Vec<_>) = (of("set").collect(), of("hears").map(|word| &word[1]).collect());
    let places: std::collections::BTreeMap<_, _> = of("place").map(|word| (&word[1], &word[2])).collect();
    let loads = units.iter().any(|unit| unit == "loads");
    // The variable that it hands the program of each unit `start:`, and says nothing of.
    let handed = units.iter().find_map(|unit| match unit.as_str() {
        "hands-where" => Some(format!("{}/x", root_by_a_link())),
        "hands-where-cwd" => Some(format!("{}/x", std::env::current_dir().expect("a directory").display())),
        "hands-nowhere" => Some("nowhere".to_owned()),
        _ => None,
    });
    if let Some(value) = handed {
        // SAFETY: this process has no other thread yet.
        unsafe { std::env::set_var("WHERE", value) };
    }
    units.retain(|unit| unit.contains('='));
    let how_of = |name: &str| units.iter().find_map(|unit| unit.strip_prefix(name)?.strip_prefix('=')).expect("a unit");
    // With a unit that only looks, two requests can be open, and the one with that unit ends after the next one: another
    // unit then works while the first has not ended.
    let takes = if units.iter().any(|unit| unit.contains("=peek:")) { 2 } else { 1 };
    let mut hello = json!({"speaks": 3, "name": "marked", "version": "1", "takes": takes, "places": places});
    // Else as a plug-in that knows nothing of it.
    if !hears.is_empty() {
        hello["hears"] = json!(hears);
    }
    let hears_taken = of("edits-taken").next().is_some();
    if hears_taken {
        hello["taken"] = json!(true);
    }
    if loads {
        hello["load"] = json!({"command": ["/bin/sh", "load.sh"]});
    }
    say(&json!({"plugin": hello}));
    let (mut late, mut ended) = (Vec::new(), Vec::new());
    for request in stdin().lock().lines() {
        let request: Value = serde_json::from_str(&request.expect("a line")).expect("a request");
        if let Some(asked) = request["answer"]["questions"].as_array() {
            let all: Vec<Value> = units.iter().map(|unit| json!({"unit": unit.split('=').next()})).collect();
            let answer = |question: &Value| match question {
                _ if question.get("units").is_some() => json!({"value": all}),
                _ if question.get("asks").is_some() => {
                    let how = question["asks"].as_str().map(how_of);
                    let needs = how.and_then(|how| {
                        let kinds =
                            ["needs:", "helped:", "leaves:", "outlives:", "makes:", "makesearly:", "makeslate:"];
                        let file = kinds.iter().find_map(|kind| how.strip_prefix(kind));
                        file?.split(':').next()
                    });
                    let is_late = how.is_some_and(|how| how.starts_with("makeslate:"));
                    let asks = |path| {
                        if is_late { json!([{"file": path}, {"file": "late"}]) } else { json!([{"file": path}]) }
                    };
                    json!({"value": needs.map_or(json!({}), |path| json!({"asks": asks(path)}))})
                }
                _ if question.get("own") == Some(&json!(["line", "plan.txt"])) => {
                    json!({"answer": first_line(), "rests_on": [{"made": null}], "complete": true})
                }
                _ if question["own"][0] == "bytes" => {
                    let at = units.iter().find_map(|unit| unit.split_once("=after:")?.1.split(':').next());
                    json!(bytes(at.expect("a unit with a program of its own")))
                }
                _ => json!("yes"),
            };
            say(&json!({"answers": asked.iter().map(answer).collect::<Vec<_>>()}));
            continue;
        }
        if let Some(id) = request.get("taken") {
            assert!(hears_taken, "it did not ask for {request}");
            let at = ended.iter().position(|one| one == id).expect("a request that ended, and only once");
            ended.remove(at);
            of("edits-taken").for_each(|word| std::fs::write(&word[1], &word[2]).expect("a file"));
            continue;
        }
        for unit in request["run"]["units"].as_array().into_iter().flatten() {
            let name = unit["unit"].as_str().expect("its name");
            let (how, what) = how_of(name).split_once(':').expect("how and what");
            if hands_out {
                let what = match how {
                    "told" => plan.lines().next().unwrap_or_default().to_owned(),
                    "asks" => first_line(),
                    _ => what.to_owned(),
                };
                let whole = format!("{name}={how}:{what}");
                let mut worker = std::process::Command::new(std::env::current_exe().expect("this"));
                worker.args(["work", &whole]).envs(sets.iter().map(|word| (&word[1], &word[2])));
                if ["cut", "limited", "unbuilt"].contains(&how) {
                    let none = std::process::Stdio::null;
                    worker.stdin(none()).stdout(none());
                    let mut worker = (how != "unbuilt").then(|| worker.spawn().expect("a worker"));
                    let is_there = |file: &str| std::path::Path::new(file).exists();
                    let mut ended = || worker.as_mut().is_none_or(|one| one.try_wait().expect("its state").is_some());
                    while how == "limited" && !is_there("started") && !ended() {
                        std::thread::sleep(std::time::Duration::from_millis(5));
                    }
                    if let Some(worker) = &mut worker {
                        let _ = if how == "limited" { worker.kill() } else { Ok(()) };
                        assert!(!worker.wait().expect("its end").success(), "{name} came to its end");
                        // What it started goes on until then.
                        let _ = std::fs::remove_file("started");
                    }
                    say(&json!({"ran": {"unit": name, "ended": "failed", "outputs": {}}}));
                    continue;
                }
                let done = worker.output();
                let is_there = |file: &str| std::path::Path::new(file).exists();
                while how == "helped" && !(is_there("memory/wrote") && is_there("memory/back")) {
                    std::thread::sleep(std::time::Duration::from_millis(5));
                }
                let outputs: Value = serde_json::from_slice(&done.expect("a worker").stdout).expect("what it made");
                let claimed = (how == "claims").then(|| what.split(':').next().unwrap_or_default().to_owned());
                let files = match how {
                    "cache" | "peek" | "wait" | "waitcache" => json!(["memory", what]),
                    _ if what.contains("gone") => json!(["memory", "gone"]),
                    _ => json!(["memory"]),
                };
                let asked = if how == "asks" { json!([[{"own": ["line", "plan.txt"]}, what]]) } else { json!([]) };
                let parts = json!([{"files": files, "asked": asked}]);
                let mut ran = json!({"ran": {"unit": name, "ended": "done", "outputs": outputs, "parts": parts}});
                if let Some(file) = claimed {
                    ran["ran"]["own"] = json!({"changed": [file]});
                }
                if how == "peek" {
                    late.push(ran)
                } else {
                    say(&ran)
                }
                if ["leaves", "outlives", "makes", "makesearly", "makeslate"].contains(&how) {
                    std::fs::write("memory/said", "").expect("a file of its memory");
                    let is_done = || match how {
                        "outlives" => is_there("memory/alive"),
                        _ => is_there("memory/wrote") && is_there("memory/back"),
                    };
                    while !is_done() {
                        std::thread::sleep(std::time::Duration::from_millis(5));
                    }
                }
                continue;
            }
            // One that runs nothing, and one that says the same though something ran.
            if name == "runs_nothing" {
                let known = json!([[{"own": ["plan", "1"]}, "yes"]]);
                let ran =
                    json!({"unit": name, "ended": "done", "asked": known, "complete": true, "observed_by": "plug-in"});
                say(&json!({"ran": ran}));
                continue;
            }
            // A process of its own makes the marks of such a unit. If this one did, what it reads itself would count for each later
            // unit too, and so would the program of another one.
            let at = what.split(':').next().filter(|_| how == "after");
            let stands = at.map(bytes);
            let outputs = if at.is_some() {
                let whole = format!("{name}={how}:{what}");
                let me = std::env::current_exe().expect("this");
                let done =
                    std::process::Command::new(me).args(["alone", &whole]).output().expect("a process of its own");
                serde_json::from_slice(&done.stdout).expect("what it made")
            } else {
                mark("begin", name);
                let outputs = work(name, how, what);
                // One that forgets to say where it ends.
                if name != "open" {
                    mark("end", name);
                }
                outputs
            };
            let mut ran = json!({"unit": name, "ended": "done", "outputs": outputs});
            // What stands for the content of that file does not change here.
            if ["start", "warm"].contains(&how) {
                let asked = json!([[{"own": ["start", "prog"]}, "yes"]]);
                ran["parts"] = json!([{"files": ["prog"], "asked": asked, "start": true}]);
            }
            if let Some(at) = at {
                let (asked, after) =
                    (json!([[{"own": ["start", "prog"]}, "yes"]]), json!([[{"own": ["bytes", "prog"]}, stands]]));
                let mut parts = vec![json!({"files": [at], "asked": asked, "start": true, "after": after})];
                if what.ends_with(":memory") {
                    parts.push(json!({"files": ["store"], "asked": [], "by": [at]}));
                }
                ran["parts"] = json!(parts);
            }
            if ["by", "unless", "startby"].contains(&how) {
                let me = std::env::current_exe().expect("this").display().to_string();
                let named = what.split(':').next().expect("the programs").split(',');
                let programs: Vec<&str> = named.map(|one| if one == "me" { &me } else { one }).collect();
                ran["parts"] = match how {
                    "startby" => json!([{"files": ["prog"], "asked": [], "start": true, "by": programs}]),
                    "unless" => {
                        json!([{"files": ["store"], "asked": [], "by": programs, "unless": ["store/last"]}])
                    }
                    _ if what.starts_with("tools/") => {
                        json!([{"files": ["store"], "asked": [], "by": programs}, {"files": ["tools"], "asked": []}])
                    }
                    _ => json!([{"files": ["store"], "asked": [], "by": programs}]),
                };
            }
            // One that found nothing to do.
            if name == "skips" {
                ran["outputs"] = json!({"word": {"text": "skip"}});
            }
            // One that knows of something that nobody can see.
            if name == "claims" {
                (ran["complete"], ran["observed_by"]) = (json!(true), json!("plug-in"));
            }
            if name == "doubts" {
                ran["complete"] = json!("it asked a person");
            }
            say(&json!({"ran": ran}));
        }
        let done = json!({"done": request["run"]["id"]});
        ended.push(request["run"]["id"].clone());
        if late.is_empty() {
            say(&done);
        } else if late.len() == 1
            && late[0]["ran"].is_object()
            && request["run"]["units"].as_array().map(Vec::len) == Some(1)
        {
            late.push(done);
        } else {
            late.drain(..).for_each(|one| say(&one));
            say(&done);
        }
    }
}
