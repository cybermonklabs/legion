//! A plug-in for the random search of the load (`tests/load_search.rs`). It loads its project before it answers, as a
//! pipeline tool does, and vouches for its units: its answers rest on the load, except those of a unit that says `free`.
//! With `--load` its first line names a load program: itself with the argument `load`, which loads the project in the
//! same way, answers the same questions, and runs no unit. Each kind of thing that a load can read is a source of the
//! param of a unit. With the argument `expect` it prints what each unit would write if it ran now, as JSON: each unit with
//! its output and its second output, or null where it writes none.
//!
//! `pipeline.txt` has a line `unit=param;word;…` for each unit. A unit writes its param and `in/<unit>.txt` to
//! `out/<unit>.txt`, and asks for its param and for that file. Its param holds its whole line, and what each source gave.
//! The words:
//! - `needs:<unit>`: it needs that unit;
//! - `fails`: it fails where `fail/<unit>` is there;
//! - `writes`: it writes its param to `gen/<unit>.txt` too, a second output;
//! - `says`: the plug-in says where it writes (`writes` of the unit): `out/<unit>.txt`, and `gen/<unit>.txt` with
//!   `writes`. Without it, a unit that has no result yet writes where nobody waits for it;
//! - `makes`: it makes a unit `<unit>.<item>` for each line `item=param` of `map.txt`, which fails where `fail/<item>` is
//!   there;
//! - `pause`: where `pause.txt` is there, its run removes it, writes `state/paused`, and waits until `go` is there, which
//!   it removes: so a test can edit while a run goes on;
//! - `via`: its param rests on the load only through another answer, about its base (`{"own": ["base", <unit>]}`);
//! - `free`: none of its answers rests on the load. Its param rests on `pipeline.txt`, of which it has the words that the
//!   plug-in read at its start, and on the file, directory or variable of each source, which it reads when the question
//!   comes or when it runs (a unit that it makes rests on `map.txt`). With `rand` the answer says that it is not all, so it
//!   is never a layer;
//! - each source of its param, read at the load (`e:`) or when the question comes (`q:`), as a load reads what a question
//!   needs: `lazy` (`params/<unit>.txt`), `out:<unit>` (the output of another unit, needed or not), `opt:<name>`
//!   (`opt/<name>.txt`, which may be missing), `dir:<name>` (the names in `dirs/<name>`), `q:gen` (the names in `gen`, of
//!   those that the units that this one needs write there), `var` (the variable `V`), `varfile` (`vars/v-<V>.txt`), `hid`
//!   (`state/hidden.txt`, which the load leaves out: the client hands it), `hidfile` (the file
//!   `vars/<what state/hidden.txt says>.txt`: what the client hands names what the load reads, as a tool loads the file
//!   that its input names), `stdin:file:<name>` and `stdin:pipe:<name>` (what `/bin/sh -c cat` prints with
//!   `stdin/<name>.txt` as its standard input, opened by the load, or written into a pipe by it), `child:<name>` (what
//!   `/bin/sh -c 'cat child/<name>.txt'` prints, with the descriptors of the load), `rand` (another text in each process,
//!   so that two loads never agree; the same for one unit in one process), and `cache:<name>` (`code/<name>.txt`
//!   backwards, by way of `cache/<name>`, which the load writes and reads in the next run where it is of the same code, as
//!   Python's compiled files).
//!
//! At its start the load also reads each path of `looks.txt`, the names in a directory or what is in a file, and uses
//! none of it: so it reads where the units of the run write before they do. It leaves out `state` and each line of
//! `leaves.txt`. Each start of the load adds a line to `state/loads.log`, and each answer of the plug-in itself about a
//! param a line to `state/asked.log`. Each start of the plug-in adds `start <pid> <found>` to `state/events.log`, and each
//! run of a unit `ran <unit> <pid> <what it wrote to out/<unit>.txt, in hexadecimal, or ->`. Both hold a shared lock on
//! `state/alive.lock` while they live. Where `crash/<unit>` is there, the plug-in removes it and ends at once when it is
//! asked to run that unit.
//!
//! Where `hold.txt` is there, the plug-in keeps from its start until its end what a tool with a pool keeps: it waits for a
//! lock on `state/hold.lock` (30 s at most, then it ends with an error), hands it to a worker that sleeps, and makes a
//! temporary directory of its own in `TMPDIR`, or in `state/tmp` where it has none. `<found>` is how many entries that
//! directory had, else `-`. The worker's process ID goes to `state/workers.log`. Where `mute.txt` is there, a start whose
//! engine already started it once (`state/greeted` holds the process ID of the engine) says nothing.

use serde_json::{Value, json};
use std::collections::BTreeMap;
use std::fs::{self, File};
use std::io::{BufRead, Write, stdin, stdout};
use std::path::{Path, PathBuf};
use std::process::{Child, Command, Stdio};
use std::sync::Mutex;
use std::time::{Duration, Instant, SystemTime};

fn say(reply: &Value) {
    let mut out = stdout().lock();
    writeln!(out, "{reply}").and_then(|()| out.flush()).expect("the engine reads");
}

/// What is in a file, or `-` where nothing is.
fn text(path: &str) -> String {
    fs::read_to_string(path).unwrap_or_else(|_| "-".to_owned())
}

/// Adds a line to a log in `state`.
fn log(name: &str, line: &str) {
    let log = fs::OpenOptions::new().create(true).append(true).open(format!("state/{name}"));
    writeln!(log.expect("its log"), "{line}").expect("its log");
}

/// Where `state/hook-<name>` is there: removes it, writes `state/at-<name>`, and waits until `state/go-<name>` is there,
/// which it removes. So a test can edit at that moment. Where that does not come within a minute, it fails, so that no test
/// goes on beside its moment. The load leaves `state` out.
fn wait_at(name: &str) {
    if fs::remove_file(format!("state/hook-{name}")).is_err() {
        return;
    }
    fs::write(format!("state/at-{name}"), "").expect("its state");
    let began = Instant::now();
    while fs::remove_file(format!("state/go-{name}")).is_err() {
        assert!(began.elapsed() < Duration::from_secs(60), "state/go-{name} did not come within a minute");
        std::thread::sleep(Duration::from_millis(2));
    }
}

/// Bytes in hexadecimal.
fn hex(bytes: &[u8]) -> String {
    bytes.iter().map(|byte| format!("{byte:02x}")).collect()
}

/// The names in a directory, or `-` where none is.
fn names(path: &str) -> Vec<String> {
    let Ok(entries) = fs::read_dir(path) else { return vec!["-".to_owned()] };
    let mut all: Vec<String> =
        entries.flatten().map(|entry| entry.file_name().to_string_lossy().into_owned()).collect();
    all.sort();
    all
}

/// What `/bin/sh -c <script>` prints, with this standard input, or with these bytes on a pipe.
fn shell(script: &str, input: Stdio, piped: Option<String>) -> String {
    let child = Command::new("/bin/sh").args(["-c", script]).stdin(input).stdout(Stdio::piped()).spawn();
    let Ok(mut child) = child else { return "no shell".to_owned() };
    if let (Some(bytes), Some(mut pipe)) = (piped, child.stdin.take()) {
        let _ = pipe.write_all(bytes.as_bytes());
    }
    child.wait_with_output().map_or("no output".to_owned(), |done| String::from_utf8_lossy(&done.stdout).into_owned())
}

/// Another text in each process, the same for one unit in one process: the answer to its param and its run agree.
fn nonce(unit: &str) -> String {
    static GIVEN: Mutex<BTreeMap<String, String>> = Mutex::new(BTreeMap::new());
    let mut given = GIVEN.lock().expect("one thread");
    let since = SystemTime::now().duration_since(SystemTime::UNIX_EPOCH).unwrap_or_default().as_nanos();
    let new = format!("<rand {since} {} {}>", std::process::id(), given.len());
    given.entry(unit.to_owned()).or_insert(new).clone()
}

/// `code/<name>.txt` backwards, from `cache/<name>` where that is of the same code, and else made and written there. With
/// `keep` false it writes nothing.
fn cached(name: &str, keep: bool) -> String {
    let code = text(&format!("code/{name}.txt"));
    let path = format!("cache/{name}");
    let head = format!("{}:{code}\n", code.len());
    if let Some(value) = fs::read_to_string(&path).ok().and_then(|kept| kept.strip_prefix(&head).map(str::to_owned)) {
        return value;
    }
    let value: String = code.chars().rev().collect();
    let temp = format!("cache/.{name}.{}", std::process::id());
    if keep && fs::create_dir_all("cache").and_then(|()| fs::write(&temp, format!("{head}{value}"))).is_ok() {
        let _ = fs::rename(&temp, &path);
    }
    value
}

/// Waits until the clock of the file system of these files moved after their last change, as each plug-in does before it
/// says that a unit ended (`incremental::clock::settle`, which this does not link: a smaller program has a shorter digest).
fn settle(written: &[PathBuf]) {
    use std::os::unix::fs::{MetadataExt, OpenOptionsExt};
    let changed = |there: &fs::Metadata| (there.ctime(), there.ctime_nsec());
    for path in written {
        let (Ok(there), Some(dir)) = (fs::metadata(path), path.parent()) else { continue };
        let began = std::time::Instant::now();
        loop {
            let unnamed = fs::OpenOptions::new().write(true).mode(0o600).custom_flags(libc::O_TMPFILE).open(dir);
            match unnamed.and_then(|file| file.metadata()) {
                Ok(now) if changed(&now) > changed(&there) => break,
                Ok(_) if began.elapsed() < std::time::Duration::from_secs(3) => {
                    std::thread::sleep(std::time::Duration::from_micros(500));
                }
                _ => {
                    std::thread::sleep(std::time::Duration::from_millis(10));
                    break;
                }
            }
        }
    }
}

struct Unit {
    name: String,
    param: String,
    words: Vec<String>,
}

impl Unit {
    fn has(&self, word: &str) -> bool {
        self.words.iter().any(|one| one == word)
    }

    fn needs(&self) -> impl Iterator<Item = &str> {
        self.words.iter().filter_map(|word| word.strip_prefix("needs:"))
    }
}

/// The value of one source of the param of a unit, without its `e:` or `q:`. With `keep` false it writes nothing.
fn source(units: &[Unit], word: &str, unit: &str, keep: bool) -> String {
    let (kind, of) = word.split_once(':').unwrap_or((word, ""));
    let variable = std::env::var("V");
    match kind {
        "lazy" => text(&format!("params/{unit}.txt")),
        "out" => text(&format!("out/{of}.txt")),
        "opt" => text(&format!("opt/{of}.txt")),
        "dir" => names(&format!("dirs/{of}")).join(","),
        "gen" => {
            let writes = |name: &str| units.iter().any(|one| one.name == name && one.has("writes"));
            let needs: Vec<&str> = units.iter().filter(|one| one.name == unit).flat_map(Unit::needs).collect();
            let of_needs =
                |name: &String| name.strip_suffix(".txt").is_some_and(|name| needs.contains(&name) && writes(name));
            names("gen").into_iter().filter(of_needs).collect::<Vec<_>>().join(",")
        }
        "var" => variable.unwrap_or_else(|_| "-".to_owned()),
        "varfile" => text(&format!("vars/v-{}.txt", variable.unwrap_or_default())),
        "hid" => text("state/hidden.txt"),
        "hidfile" => text(&format!("vars/{}.txt", text("state/hidden.txt"))),
        "stdin" => match of.split_once(':') {
            Some(("file", name)) => match File::open(format!("stdin/{name}.txt")) {
                Ok(file) => shell("cat", Stdio::from(file), None),
                Err(_) => "-".to_owned(),
            },
            Some((_, name)) => shell("cat", Stdio::piped(), Some(text(&format!("stdin/{name}.txt")))),
            None => "?".to_owned(),
        },
        "child" => shell(&format!("cat child/{of}.txt 2>/dev/null || echo -"), Stdio::inherit(), None),
        "rand" => nonce(unit),
        "cache" => cached(of, keep),
        _ => format!("no source {kind}"),
    }
}

/// What the value of one source rests on, where it does not rest on the load: the file, directory or variable that it
/// read. `None` for `rand`, which rests on nothing that can be named.
fn grounds(word: &str, unit: &str) -> Option<Vec<Value>> {
    let (kind, of) = word.split_once(':').unwrap_or((word, ""));
    let file = |path: String| json!({"file": path});
    let variable = std::env::var("V").unwrap_or_default();
    Some(match kind {
        "lazy" => vec![file(format!("params/{unit}.txt"))],
        "out" => vec![file(format!("out/{of}.txt"))],
        "opt" => vec![file(format!("opt/{of}.txt"))],
        "dir" => vec![json!({"dir": format!("dirs/{of}")})],
        // The control with the listing as a question of the engine: the param reads no `gen`, the run lists it.
        "gen" => vec![],
        "var" => vec![json!({"variable": "V"})],
        "varfile" => vec![json!({"variable": "V"}), file(format!("vars/v-{variable}.txt"))],
        "hid" => vec![file("state/hidden.txt".to_owned())],
        "hidfile" => vec![file("state/hidden.txt".to_owned()), file(format!("vars/{}.txt", text("state/hidden.txt")))],
        "stdin" => vec![file(format!("stdin/{}.txt", of.split_once(':').map_or(of, |(_, name)| name)))],
        "child" => vec![file(format!("child/{of}.txt"))],
        "cache" => vec![file(format!("code/{of}.txt"))],
        _ => return None,
    })
}

/// The project as the load read it.
struct Loaded {
    units: Vec<Unit>,
    /// The items of the unit that makes others, with their params.
    items: Vec<(String, String)>,
    /// What each source read at the load gave, by unit and by the number of the word.
    early: BTreeMap<(String, usize), String>,
}

impl Loaded {
    fn new() -> Self {
        Self::read(true)
    }

    /// The project, with each source of `e:` read now where `early_too` is set.
    fn read(early_too: bool) -> Self {
        let line = |line: &str| {
            let (name, rest) = line.split_once('=')?;
            let mut words = rest.split(';').map(str::to_owned);
            let param = words.next().unwrap_or_default();
            Some(Unit { name: name.trim().to_owned(), param, words: words.filter(|word| !word.is_empty()).collect() })
        };
        let units: Vec<Unit> = text("pipeline.txt").lines().filter_map(line).collect();
        let item = |line: &str| line.split_once('=').map(|(item, param)| (item.to_owned(), param.to_owned()));
        let items = fs::read_to_string("map.txt").unwrap_or_default().lines().filter_map(item).collect();
        let mut early = BTreeMap::new();
        for unit in units.iter().filter(|_| early_too) {
            for (number, word) in unit.words.iter().enumerate() {
                if let Some(word) = word.strip_prefix("e:") {
                    early.insert((unit.name.clone(), number), source(&units, word, &unit.name, true));
                }
            }
        }
        // Read before the units write there, and used for nothing.
        for path in fs::read_to_string("looks.txt").unwrap_or_default().lines().filter(|line| !line.is_empty()) {
            let _ = if Path::new(path).is_dir() { names(path).join(",") } else { text(path) };
        }
        Self { units, items, early }
    }

    fn unit(&self, name: &str) -> Option<&Unit> {
        self.units.iter().find(|unit| unit.name == name)
    }

    /// The unit that makes others, and the item of this unit where it is one of those.
    fn item(&self, name: &str) -> Option<(&Unit, &(String, String))> {
        let maker = self.units.iter().find(|unit| unit.has("makes"))?;
        let item = name.strip_prefix(&maker.name)?.strip_prefix('.')?;
        Some((maker, self.items.iter().find(|(one, _)| one == item)?))
    }

    /// Whether no answer about this unit rests on the load: it says `free`, or its maker does.
    fn is_free(&self, name: &str) -> bool {
        match self.item(name) {
            Some((maker, _)) => maker.has("free"),
            None => self.unit(name).is_some_and(|unit| unit.has("free")),
        }
    }

    /// The param of a unit, with each source read now where `now` is set, and else those with `e:` as the load read them.
    /// With `keep` false it writes nothing.
    fn param_read(&self, name: &str, now: bool, keep: bool) -> Option<String> {
        if let Some((_, (item, param))) = self.item(name) {
            return Some(format!("{item}={param}"));
        }
        let unit = self.unit(name)?;
        let mut all = vec![format!("{}[{}]", unit.param, unit.words.join(";"))];
        for (number, word) in unit.words.iter().enumerate() {
            match (word.strip_prefix("e:"), word.strip_prefix("q:")) {
                (Some("gen"), _) | (_, Some("gen")) => all.push("gen by its run".to_owned()),
                (Some(_), _) if !now => {
                    all.push(self.early.get(&(name.to_owned(), number)).cloned().unwrap_or_default())
                }
                (Some(word), _) | (_, Some(word)) => all.push(source(&self.units, word, name, keep)),
                _ => {}
            }
        }
        Some(all.join("|"))
    }

    /// The param of a unit as the plug-in answers it and runs it: a free unit reads each source now.
    fn param(&self, name: &str) -> Option<String> {
        self.param_read(name, self.is_free(name), true)
    }

    /// The names in `gen` that its run lists and writes into its output, where it lists `gen`.
    fn listed(&self, name: &str) -> String {
        let lists = self.unit(name).is_some_and(|unit| unit.has("e:gen") || unit.has("q:gen"));
        if lists { format!("\ngen: {}", source(&self.units, "gen", name, false)) } else { String::new() }
    }

    /// What the param of a free unit rests on, or `None` where that cannot be named.
    fn free_grounds(&self, name: &str) -> Option<Vec<Value>> {
        if self.item(name).is_some() {
            return Some(vec![json!({"file": "map.txt"})]);
        }
        let unit = self.unit(name)?;
        let mut all = vec![json!({"file": "pipeline.txt"})];
        for word in &unit.words {
            if let Some(word) = word.strip_prefix("e:").or_else(|| word.strip_prefix("q:")) {
                all.extend(grounds(word, name)?);
            }
        }
        Some(all)
    }

    /// The file whose presence fails this unit, where it can fail.
    fn fails(&self, name: &str) -> Option<String> {
        if let Some((_, (item, _))) = self.item(name) {
            return Some(format!("fail/{item}"));
        }
        self.unit(name).filter(|unit| unit.has("fails")).map(|_| format!("fail/{name}"))
    }

    fn units(&self, maker: &Value) -> Value {
        if let Some(maker) = maker.as_str() {
            let is_maker = self.unit(maker).is_some_and(|unit| unit.has("makes"));
            let made =
                self.items.iter().filter(|_| is_maker).map(|(item, _)| json!({"unit": format!("{maker}.{item}")}));
            return json!(made.collect::<Vec<_>>());
        }
        let unit = |unit: &Unit| {
            let mut one =
                json!({"unit": unit.name, "needs": unit.needs().collect::<Vec<_>>(), "makes": unit.has("makes")});
            if unit.has("says") {
                let mut writes = vec![format!("out/{}.txt", unit.name)];
                writes.extend(unit.has("writes").then(|| format!("gen/{}.txt", unit.name)));
                one["writes"] = json!(writes);
            }
            one
        };
        json!(self.units.iter().map(unit).collect::<Vec<_>>())
    }

    /// The answer to a question. The plug-in itself notes each question about a param that it answers.
    fn answer(&self, question: &Value, note: bool) -> Value {
        let full = |key: &str, what: Value| json!({key: what, "rests_on": [{"load": "project"}], "complete": true});
        let free = |key: &str, what: Value| json!({key: what, "rests_on": [], "complete": true});
        if let Some(maker) = question.get("units") {
            return full("value", self.units(maker));
        }
        let of = |key: &str| question.get(key).and_then(Value::as_str).filter(|unit| self.is_free(unit));
        if question.get("asks").is_some() {
            return if of("asks").is_some() { free("value", json!({})) } else { full("value", json!({})) };
        }
        if question.get("may_keep").is_some() {
            return if of("may_keep").is_some() { free("answer", json!("yes")) } else { full("answer", json!("yes")) };
        }
        let own = question.get("own").and_then(Value::as_array);
        if let Some([kind, unit]) = own.map(Vec::as_slice) {
            let unit = unit.as_str().unwrap_or_default();
            let param = self.param(unit).map_or(json!(false), |param| json!(param));
            // A fault on purpose, which the search has to find: the param of this unit otherwise, once.
            let planted = kind == "param"
                && fs::read_to_string("state/plant-once").is_ok_and(|planted| planted == unit)
                && fs::remove_file("state/plant-once").is_ok();
            let param = if planted { json!(format!("{param} planted")) } else { param };
            let via = self.unit(unit).is_some_and(|one| one.has("via"));
            if kind == "param" && note {
                log("asked.log", unit);
            }
            // With `via`, the param rests only on the answer about its base, and that one on the load or on what it read.
            if kind == "param" && via {
                return json!({"answer": param, "rests_on": [{"own": ["base", unit]}], "complete": true});
            }
            if (kind == "param" || kind == "base") && self.is_free(unit) {
                return match self.free_grounds(unit) {
                    Some(grounds) => json!({"answer": param, "rests_on": grounds, "complete": true}),
                    None => json!({"answer": param, "complete": "it is another text in each process"}),
                };
            }
            if kind == "param" || kind == "base" {
                return full("answer", param);
            }
        }
        json!(null)
    }
}

/// A shared lock on `state/alive.lock` for as long as this program lives.
fn alive() -> File {
    fs::create_dir_all("state").expect("its state");
    let lock = fs::OpenOptions::new().create(true).append(true).open("state/alive.lock").expect("its lock");
    lock.lock_shared().expect("its lock");
    lock
}

/// What the plug-in keeps from its start where `hold.txt` is there: its worker, and its temporary directory.
static HELD: Mutex<Option<(Child, PathBuf)>> = Mutex::new(None);

/// Waits for the lock that a worker of an older process may still hold, takes it, makes a temporary directory, and gives
/// the lock to a new worker, which holds it until it is killed. Gives how many entries that directory had.
fn hold() -> usize {
    let lock = fs::File::options().create(true).truncate(false).write(true).open("state/hold.lock").expect("a lock");
    let began = Instant::now();
    while lock.try_lock().is_err() {
        if began.elapsed() > Duration::from_secs(30) {
            eprintln!("loadgen: state/hold.lock is still held after 30 s: a worker of an old process lives on");
            std::process::exit(3);
        }
        std::thread::sleep(Duration::from_millis(10));
    }
    let temporary = std::env::var_os("TMPDIR").map_or(PathBuf::from("state/tmp"), PathBuf::from);
    let mine = temporary.join(format!("loadgen-{}", std::process::id()));
    let found = fs::read_dir(&mine).map_or(0, Iterator::count);
    fs::create_dir_all(&mine).expect("its directory");
    fs::write(mine.join("mine.txt"), std::process::id().to_string()).expect("its directory");
    let worker = Command::new("sleep")
        .arg("600")
        .stdin(Stdio::from(lock))
        .stdout(Stdio::null())
        .stderr(Stdio::null())
        .spawn()
        .expect("a worker");
    log("workers.log", &worker.id().to_string());
    *HELD.lock().expect("one thread") = Some((worker, mine));
    found
}

/// Ends the worker and removes the temporary directory, where the plug-in keeps them. It never panics, as the panic hook
/// calls it too.
fn let_go() {
    if let Some((mut worker, mine)) = HELD.try_lock().ok().and_then(|mut held| held.take()) {
        let _ = worker.kill();
        let _ = worker.wait();
        let _ = fs::remove_dir_all(mine);
    }
}

fn hello(load: Option<Value>) {
    let mut hello = json!({"speaks": 3, "name": "loadgen", "version": "1"});
    if let Some(load) = load {
        hello["load"] = load;
    }
    say(&json!({"plugin": hello}));
}

fn answers(loaded: &Loaded, request: &Value, note: bool) -> Option<Value> {
    let asked = request["answer"]["questions"].as_array()?;
    Some(json!({"answers": asked.iter().map(|one| loaded.answer(one, note)).collect::<Vec<_>>()}))
}

/// The load program: it answers and runs nothing.
fn load_alone() {
    let _alive = alive();
    log("loads.log", "load");
    wait_at("load-program");
    let loaded = Loaded::new();
    wait_at("load-program-read");
    hello(None);
    for request in stdin().lock().lines() {
        let request: Value = serde_json::from_str(&request.expect("a line")).expect("a request");
        say(&answers(&loaded, &request, false).expect("only questions"));
    }
}

/// What each unit would write if it ran now, each source read now, and nothing written.
fn expect() {
    let loaded = Loaded::read(false);
    let mut all = serde_json::Map::new();
    let maker = loaded.units.iter().find(|unit| unit.has("makes")).map(|unit| unit.name.clone());
    let made = maker.iter().flat_map(|maker| loaded.items.iter().map(move |(item, _)| format!("{maker}.{item}")));
    for name in loaded.units.iter().map(|unit| unit.name.clone()).chain(made) {
        let param = loaded.param_read(&name, true, false).unwrap_or_default();
        let out = format!("{param}\n{}{}", text(&format!("in/{name}.txt")), loaded.listed(&name));
        let writes = loaded.unit(&name).is_some_and(|unit| unit.has("writes"));
        all.insert(name, json!([out, writes.then_some(param)]));
    }
    println!("{}", Value::Object(all));
}

/// Runs one unit, and says how it ended.
fn run(loaded: &Loaded, name: &str) -> Value {
    if fs::remove_file(format!("crash/{name}")).is_ok() {
        let_go();
        std::process::exit(1);
    }
    if loaded.unit(name).is_some_and(|unit| unit.has("pause")) && fs::remove_file("pause.txt").is_ok() {
        fs::write("state/paused", "").expect("its state");
        let began = std::time::Instant::now();
        while fs::remove_file("go").is_err() && began.elapsed() < std::time::Duration::from_secs(60) {
            std::thread::sleep(std::time::Duration::from_millis(2));
        }
    }
    let param = loaded.param(name).unwrap_or_default();
    let input = format!("in/{name}.txt");
    let mut asked = vec![json!([{"own": ["param", name]}, param]), json!({"file": input})];
    let listed = loaded.listed(name);
    if !listed.is_empty() {
        asked.push(json!({"dir": "gen"}));
    }
    let fails = loaded.fails(name);
    let failed = fails.as_ref().is_some_and(|path| Path::new(path).exists());
    asked.extend(fails.map(|path| json!({"file": path})));
    let mut outputs = json!({});
    let mut wrote = "-".to_owned();
    if !failed {
        let out = format!("out/{name}.txt");
        let content = format!("{param}\n{}{listed}", text(&input));
        fs::create_dir_all("out").expect("out");
        fs::write(&out, &content).expect("out");
        wrote = hex(content.as_bytes());
        outputs["out"] = json!({"path": out});
        let mut written = vec![PathBuf::from(&out)];
        if loaded.unit(name).is_some_and(|unit| unit.has("writes")) {
            let generated = format!("gen/{name}.txt");
            fs::create_dir_all("gen").expect("gen");
            fs::write(&generated, &param).expect("gen");
            outputs["gen"] = json!({"path": generated});
            written.push(PathBuf::from(&generated));
        }
        settle(&written);
    }
    log("events.log", &format!("ran {name} {} {wrote}", std::process::id()));
    let ended = if failed { "failed" } else { "done" };
    json!({"ran": {"unit": name, "ended": ended, "outputs": outputs, "asked": asked, "complete": true,
        "observed_by": "plug-in"}})
}

fn main() {
    let arguments: Vec<String> = std::env::args().skip(1).collect();
    match arguments.first().map(String::as_str) {
        Some("load") => return load_alone(),
        Some("expect") => return expect(),
        _ => {}
    }
    let _alive = alive();
    if Path::new("mute.txt").exists() {
        // A plug-in that says which plug-in it is at the first start in a run and never after: it waits until its input
        // ends.
        let engine = std::os::unix::process::parent_id().to_string();
        if text("state/greeted") == engine {
            return stdin().lock().lines().for_each(drop);
        }
        fs::write("state/greeted", engine).expect("its state");
    }
    let this = std::env::current_exe().expect("this").display().to_string();
    let mut leaves_out = vec!["state".to_owned()];
    let leaves = fs::read_to_string("leaves.txt").unwrap_or_default();
    leaves_out.extend(leaves.lines().filter(|line| !line.is_empty()).map(str::to_owned));
    let word = json!({"command": [this, "load"], "leaves_out": leaves_out});
    hello(arguments.iter().any(|one| one == "--load").then_some(word));
    // Where its engine is gone, a write to it fails, and the plug-in ends with a panic: it lets go of what it keeps first.
    let panicked = std::panic::take_hook();
    std::panic::set_hook(Box::new(move |info| {
        let_go();
        panicked(info);
    }));
    let found = Path::new("hold.txt").exists().then(hold).map_or("-".to_owned(), |found| found.to_string());
    log("events.log", &format!("start {} {found}", std::process::id()));
    wait_at("before-load");
    let loaded = Loaded::new();
    wait_at("after-load");
    for request in stdin().lock().lines() {
        let request: Value = serde_json::from_str(&request.expect("a line")).expect("a request");
        if let Some(answers) = answers(&loaded, &request, true) {
            say(&answers);
            continue;
        }
        for unit in request["run"]["units"].as_array().into_iter().flatten() {
            say(&run(&loaded, unit["unit"].as_str().expect("its name")));
        }
        say(&json!({"done": request["run"]["id"]}));
    }
    let_go();
}
