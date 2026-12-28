//! A plug-in that was written from `contract.md`, `README.md` and `message.rs` alone, in raw JSON.
//! It is honest: it notes each thing that it reads. `PROP_STYLE` changes how it says things, never what it says.
use model::*;
use serde_json::{Map, Value, json};
use std::collections::{BTreeMap, BTreeSet, HashMap};
use std::fs::{self, File};
use std::io::{BufRead, Write};
use std::os::unix::fs::{PermissionsExt, symlink};
use std::path::{Path, PathBuf};
use std::sync::{Arc, Mutex};

#[derive(Clone)]
struct Style {
    layers: bool,
    unit_layer: bool,
    names: bool,
    numbers: bool,
    facts: bool,
    first: bool,
    omit: bool,
    shared: bool,
    not_run: bool,
    sleep: u64,
    takes: usize,
    askers: bool,
    made: bool,
    gives: bool,
    seed: u64,
}

struct Out {
    names: HashMap<String, usize>,
    facts: HashMap<String, usize>,
    log: File,
    open: BTreeMap<u64, Vec<(String, Option<u64>)>>,
    skipped: BTreeSet<String>,
}

struct Plug {
    root: PathBuf,
    style: Style,
    out: Mutex<Out>,
    /// Its only memory of the project: where the definition of each unit was. `find` reads that file at each use and lists
    /// the units again where it no longer holds the unit; every answer reads the project as it is then. So all answers of
    /// a request are of the project after the edits before it, whatever the order of the questions, and nothing is brought
    /// up to date at "the units of the project" only (one look for each request, contract draft 23).
    paths: Mutex<HashMap<String, String>>,
}

/// One thing that a run read.
struct Note {
    question: Value,
    answer: Option<Value>,
    seen: String,
}
fn engine(question: Value, seen: String) -> Note {
    Note { question, answer: None, seen }
}

#[derive(Default)]
struct Own {
    answer: Value,
    value: Option<Value>,
    file: Option<String>,
    rests: Vec<Value>,
    layered: bool,
    by_asker: bool,
    first: Vec<Value>,
}

/// The answer to a question of the engine in the form that its README tells, from what the run saw in one look.
fn given(kind: &str, seen: &str) -> Option<String> {
    let bytes = |hex: &str| -> Option<Vec<u8>> {
        (0..hex.len()).step_by(2).map(|k| u8::from_str_radix(hex.get(k..k + 2)?, 16).ok()).collect()
    };
    match kind {
        "link" => Some(format!("link {}", String::from_utf8(bytes(seen.strip_prefix("to ")?)?).ok()?)),
        "program" => {
            let (path, digest) = seen.rsplit_once(' ')?;
            Some(format!("{path} {} x", digest.strip_prefix('x')?))
        }
        "dir" | "dir_without" | "others_in" => {
            let entry = |one: &str| {
                let kind = match one.get(..1)? {
                    "d" => "directory",
                    "f" => "file",
                    _ => "link",
                };
                Some((bytes(&one[1..])?, kind))
            };
            let mut all: Vec<(Vec<u8>, &str)> = seen.split(',').filter(|one| !one.is_empty()).map(entry).collect::<Option<_>>()?;
            all.sort();
            let mut list = vec![];
            for (name, kind) in all {
                for part in [&name[..], kind.as_bytes()] {
                    list.extend((part.len() as u64).to_le_bytes());
                    list.extend(part);
                }
            }
            Some(sha(&list))
        }
        _ => None,
    }
}

fn arr(v: &[&str]) -> String {
    json!(v).to_string()
}

impl Plug {
    fn at(&self, p: &str) -> PathBuf {
        self.root.join(p)
    }
    fn say(&self, line: &Value) {
        let mut out = std::io::stdout().lock();
        writeln!(out, "{line}").unwrap();
        out.flush().unwrap();
    }
    fn bad(&self, what: String) {
        let mut out = self.out.lock().unwrap();
        writeln!(out.log, "{}", json!({"bad": what})).unwrap();
    }
    fn find(&self, unit: &str) -> Option<(String, Value)> {
        if let Some(p) = self.paths.lock().unwrap().get(unit) {
            if let Ok(v) = serde_json::from_str::<Value>(&text(&self.at(p))) {
                if s(&v["unit"]) == unit {
                    return Some((p.clone(), v));
                }
            }
        }
        let mut all = definitions(&self.root, "units");
        for e in fs::read_dir(self.at("out")).into_iter().flatten().flatten() {
            all.extend(definitions(&self.root, &format!("out/{}/made", e.file_name().to_string_lossy())));
        }
        let mut paths = self.paths.lock().unwrap();
        for (p, v) in &all {
            paths.insert(s(&v["unit"]).to_owned(), p.clone());
        }
        drop(paths);
        all.into_iter().find(|(_, v)| s(&v["unit"]) == unit)
    }
    fn lines(&self, p: &str) -> Vec<String> {
        text(&self.at(p)).lines().map(str::to_owned).collect()
    }
    fn sorted(&self, d: &str) -> Vec<String> {
        let mut names: Vec<String> = fs::read_dir(self.at(d))
            .into_iter()
            .flatten()
            .flatten()
            .filter(|e| !e.file_type().unwrap().is_dir())
            .filter_map(|e| e.file_name().into_string().ok())
            .collect();
        names.sort();
        names
    }

    /// Today's answer to a question of the plug-in.
    fn own(&self, kind: &str, what: &str, asker: Option<&str>, values: Option<&HashMap<String, Value>>) -> Own {
        let w = serde_json::from_str::<Value>(what).map(|v| list(&v)).unwrap_or_default();
        let mut own = Own { layered: true, answer: json!(false), ..Own::default() };
        match kind {
            "def" => {
                if let Some((p, _)) = self.find(what) {
                    own.answer = json!(sha(text(&self.at(&p)).as_bytes()));
                    own.rests = vec![json!({"file": p})];
                } else {
                    own.layered = false;
                }
            }
            "line" => {
                if let Some(l) = self.lines(&w[1]).get(w[0].parse::<usize>().unwrap()) {
                    own.answer = json!(l);
                }
                own.rests = vec![json!({"file": w[1]})];
            }
            "words" => {
                let all: BTreeSet<String> = self.lines(what).into_iter().collect();
                own.value = Some(json!(all));
                own.answer = json!(serde_json::to_string(&all).unwrap());
                own.rests = vec![json!({"file": what})];
            }
            "grep" => {
                let files: Vec<String> = self.sorted(&w[1]).iter().map(|f| format!("{}/{f}", w[1])).collect();
                own.rests = vec![json!({"dir": w[1]})];
                own.rests.extend(files.iter().map(|f| self::own("words", f.as_str())));
                let missing = files.iter().map(|f| self::own("words", f.as_str()));
                if let Some(values) = values.filter(|_| self.style.first) {
                    own.first = missing.filter(|q| !values.contains_key(&q.to_string())).collect();
                }
                let hit: Vec<&String> = files.iter().filter(|f| self.lines(f).contains(&w[0])).collect();
                own.answer = json!(json!(hit).to_string());
                own.value = Some(json!(hit));
            }
            "search" => {
                for d in &w[1..] {
                    let p = format!("{d}/{}", w[0]);
                    own.rests.push(json!({"file": p}));
                    if self.at(&p).exists() {
                        own.answer = json!(format!("{d} {}", file(&self.at(&p))));
                        break;
                    }
                }
            }
            "par" => {
                own.answer = json!(format!("{}", text(&self.at(what)).len() % 2));
                own.layered = false;
            }
            "outline" => {
                own.rests = vec![if self.style.made { json!({"made": null}) } else { json!({"output": [w[1], "full"]}) }];
                if let Some(l) = self.lines(&format!("out/{}/full", w[2])).get(w[0].parse::<usize>().unwrap()) {
                    own.answer = json!(l);
                }
            }
            "concat" => {
                let mut all = String::new();
                own.rests.push(json!({"dir": what}));
                for f in self.sorted(what) {
                    let p = format!("{what}/{f}");
                    all.push_str(&format!("{f}\n{}\n", text(&self.at(&p))));
                    own.rests.push(json!({"file": p}));
                }
                own.answer = json!(sha(all.as_bytes()));
                own.file = Some(all);
            }
            "concat-line" => {
                own.rests = vec![self::own("concat", w[1].as_str())];
                if let Some(values) = values.filter(|_| std::env::var_os("FOUND").is_none()) {
                    own.first = own.rests.iter().filter(|q| !values.contains_key(&q.to_string())).cloned().collect();
                }
                let all = self.own("concat", &w[1], asker, None).file.unwrap();
                if let Some(l) = all.lines().nth(w[0].parse::<usize>().unwrap()) {
                    own.answer = json!(l);
                }
            }
            "view" => {
                let list = self.lines(&format!("askers/{what}"));
                own.answer = json!(list.join(","));
                own.value = Some(json!(list));
                own.rests = vec![json!({"file": format!("askers/{what}")})];
            }
            "sees" => match asker {
                Some(a) => {
                    own.rests = vec![self::own("view", a)];
                    own.value = Some(json!("")); // an answer without a value is not handed back for `first`
                    for d in self.lines(&format!("askers/{a}")) {
                        let p = format!("{d}/sym_{what}");
                        own.rests.push(json!({"file": p}));
                        if self.at(&p).is_file() {
                            own.answer = json!(format!("{d} {}", file(&self.at(&p))));
                            own.value = Some(json!(text(&self.at(&p))));
                            break;
                        }
                    }
                }
                None => {
                    own.by_asker = true;
                    own.rests = vec![json!({"dir": "src"})];
                    let mut all = String::new();
                    let mut dirs: Vec<_> = fs::read_dir(self.at("src")).unwrap().flatten().collect();
                    dirs.sort_by_key(|e| e.file_name());
                    for d in dirs.iter().filter(|d| d.path().is_dir()) {
                        let p = format!("src/{}/sym_{what}", d.file_name().to_str().unwrap());
                        all.push_str(&format!("{p} {};", file(&self.at(&p))));
                        own.rests.push(json!({"file": p}));
                    }
                    own.answer = json!(all);
                }
            },
            // What an asker sees of an output depends on its order. For all it is the whole output.
            "osees" => {
                let made = if self.style.made { json!({"made": null}) } else { json!({"output": [w[0], "full"]}) };
                let all = text(&self.at(&format!("out/{}/full", w[1])));
                own.rests = vec![made];
                match asker {
                    None => {
                        own.by_asker = true;
                        own.answer = json!(sha(all.as_bytes()));
                    }
                    Some(a) => {
                        own.rests.push(self::own("view", a));
                        let at = self.lines(&format!("askers/{a}")).len() % 3;
                        own.answer = all.lines().nth(at).map_or(json!(false), |l| json!(format!("{l} {at}")));
                    }
                }
            }
            "deep" => {
                own.rests = vec![self::own("sees", what)];
                own.by_asker = asker.is_none();
                let sees = self.own("sees", what, asker, None);
                if let Some(values) = values.filter(|_| asker.is_some() && self.style.first) {
                    own.first = own.rests.iter().filter(|q| !values.contains_key(&q.to_string())).cloned().collect();
                }
                // Coarse: the first letter of what is seen. For all it is what is seen as a whole.
                own.answer = match (asker, sees.value) {
                    (None, _) => sees.answer,
                    (_, None) => json!(false),
                    (_, Some(v)) => json!(s(&v).chars().take(1).collect::<String>()),
                };
                if own.answer == json!("") {
                    own.answer = json!("empty");
                }
            }
            _ => panic!("no such question: {kind}"),
        }
        own
    }

    fn unit(&self, d: &Value) -> Value {
        let mut u = Map::new();
        for k in ["unit", "needs", "asker", "makes", "beside", "time_ms"] {
            if !d[k].is_null() {
                u.insert(k.into(), d[k].clone());
            }
        }
        if d["view"] == json!(true) {
            u.insert("standpoint".into(), own("view", s(&d["asker"])));
        }
        Value::Object(u)
    }

    /// The questions that an operation asks whatever it finds, or nothing if they depend on what it finds.
    fn fixed(&self, op: &Value) -> Option<Vec<Value>> {
        let o = |n: usize| s(&op[n]).to_owned();
        let kind = o(0);
        Some(vec![match kind.as_str() {
            "file" | "dir" | "tree" | "link" => json!({kind: o(1)}),
            "fail_if" => json!({"file": o(1)}),
            "var" => json!({"variable": o(1)}),
            "prog" => json!({"program": o(1)}),
            "dir_without" => json!({"dir_without": [op[1], op[2]]}),
            "others_in" => json!({"others_in": [op[1], op[2]]}),
            "out" => json!({"output": [op[1], op[2]]}),
            "outfile" => json!({"file": format!("out/{}/{}", o(3), o(2))}),
            "outdir" => json!({"dir": format!("out/{}", o(3))}),
            "own" => own(&o(1), o(2)),
            _ => return None,
        }])
    }

    fn answer(&self, q: &Value, asker: Option<&str>, values: &HashMap<String, Value>) -> Value {
        let (kind, what) = q.as_object().unwrap().iter().next().unwrap();
        match kind.as_str() {
            "units" => {
                let at = what.as_str().map(|u| self.find(u).map_or("gone".into(), |(_, d)| s(&d["id"]).to_owned()));
                let (dir, mut rests) = match &at {
                    None => ("units".to_owned(), vec![json!({"dir": "units"})]),
                    Some(id) => (format!("out/{id}/made"), vec![json!({"output": [what, "made"]})]),
                };
                let listed = listing(&self.root, &dir);
                if at.is_none() {
                    // Each file that the listing named, also one that was no definition when it was read (half written,
                    // unreadable, gone since): the answer rests on it too, so it is asked again once the file is whole.
                    rests.extend(listed.iter().map(|(p, _)| json!({"file": p})));
                }
                let all: Vec<(String, Value)> = listed.into_iter().filter_map(|(p, d)| Some((p, d?))).collect();
                let value: Vec<Value> = all.iter().map(|(_, d)| self.unit(d)).collect();
                // Whether the unit is there is one more thing that this answer rests on, so it says nothing where it is gone.
                if self.style.unit_layer && at.as_deref() != Some("gone") {
                    json!({"value": value, "rests_on": self.named(&rests), "complete": true})
                } else {
                    json!({"value": value})
                }
            }
            "asks" => {
                let Some((p, d)) = self.find(s(what)) else {
                    self.bad(format!("asks of {what}, which has no definition"));
                    return Value::Null;
                };
                let mut asks = vec![own("def", s(what))];
                let mut complete = json!("it finds more while it runs");
                let ops = d["ops"].as_array().unwrap();
                let fixed: Vec<Option<Vec<Value>>> = ops.iter().map(|op| self.fixed(op)).collect();
                match s(&d["declare"]) {
                    "all" => {
                        asks.extend(fixed.iter().flatten().flatten().cloned());
                        if fixed.iter().all(Option::is_some) && d["group"].is_null() && d["gen"].is_null() {
                            complete = json!(true);
                        }
                    }
                    "some" => asks.extend(fixed.iter().step_by(2).flatten().flatten().cloned()),
                    _ => {}
                }
                let value = json!({"asks": asks, "complete": complete});
                if self.style.layers {
                    json!({"value": value, "rests_on": self.named(&[json!({"file": p})]), "complete": true})
                } else {
                    json!({"value": value})
                }
            }
            "may_keep" => match self.find(s(what)) {
                Some((_, d)) if d["keep"] == json!(false) => Value::Null,
                Some(_) => json!("yes"),
                None => {
                    self.bad(format!("may_keep of {what}, which has no definition"));
                    Value::Null
                }
            },
            "own" => {
                let (kind, of) = (s(&what[0]), s(&what[1]));
                let own = self.own(kind, of, asker, Some(values));
                if !own.first.is_empty() {
                    return json!({"first": self.named(&own.first)});
                }
                let mut say = json!({"answer": own.answer});
                if let Some(v) = own.value {
                    say["value"] = v;
                }
                if let Some(all) = own.file {
                    static NEXT: std::sync::atomic::AtomicUsize = std::sync::atomic::AtomicUsize::new(0);
                    let k = NEXT.fetch_add(1, std::sync::atomic::Ordering::Relaxed);
                    let dir = PathBuf::from(std::env::var("PROP_TMP").unwrap_or_else(|_| "/dev/shm".into()));
                    let at = dir.join(format!("value-{}-{k}", std::process::id()));
                    fs::write(&at, all).unwrap();
                    say["file"] = json!(at.to_str().unwrap());
                }
                if own.by_asker {
                    say["by_asker"] = json!(true);
                }
                if own.layered && self.style.layers {
                    say["rests_on"] = json!(self.named(&own.rests));
                    say["complete"] = json!(true);
                }
                if self.style.seed % 3 == 0 {
                    say["text"] = json!("a text");
                }
                say
            }
            _ => {
                self.bad(format!("the engine asks its own question {q}"));
                Value::Null
            }
        }
    }

    /// Gives numbers to questions if the style says so. The lines go out before the line that uses them.
    fn named(&self, questions: &[Value]) -> Vec<Value> {
        if !self.style.names {
            return questions.to_vec();
        }
        let mut out = self.out.lock().unwrap();
        let (mut new, mut say) = (vec![], vec![]);
        for q in questions {
            let next = out.names.len();
            let n = *out.names.entry(q.to_string()).or_insert_with(|| {
                new.push(q.clone());
                next
            });
            say.push(json!(n));
        }
        if !new.is_empty() {
            self.say(&json!({"names": new}));
        }
        say
    }

    fn asked(&self, notes: &[&Note]) -> Vec<Value> {
        let mut all = vec![];
        for n in notes {
            let one = match n.answer.clone().or_else(|| self.got(n)).as_ref() {
                None => n.question.clone(),
                Some(a) => json!([self.named(std::slice::from_ref(&n.question))[0], a]),
            };
            if !self.style.facts {
                all.push(one);
                continue;
            }
            let mut out = self.out.lock().unwrap();
            let next = out.facts.len();
            let k = *out.facts.entry(one.to_string()).or_insert_with(|| {
                self.say(&json!({"facts": [one]}));
                next
            });
            all.push(json!(k));
        }
        all
    }

    /// What a file is, and what it says, from one look at it.
    fn read_once(&self, p: &str) -> (String, String) {
        let p = self.at(p);
        let seen = file(&p);
        match fs::read(&p) {
            Ok(b) if seen.ends_with(&sha(&b)) => (seen, String::from_utf8_lossy(&b).into_owned()),
            Ok(b) => {
                let runs = fs::metadata(&p).is_ok_and(|m| m.permissions().mode() & 0o111 != 0);
                (format!("{}{}", if runs { "x" } else { "-" }, sha(&b)), String::from_utf8_lossy(&b).into_owned())
            }
            Err(_) if seen == "directory" => (seen, String::new()),
            Err(_) => ("absent".into(), String::new()),
        }
    }

    /// The answer that a run got for a file, as the README says it: nothing, or the digest of what it read. Not every
    /// plug-in says the digest, so this depends on the style.
    fn got(&self, n: &Note) -> Option<Value> {
        let (kind, of) = n.question.as_object()?.iter().next()?;
        if n.seen == "absent" {
            return self.style.gives.then_some(json!(false));
        }
        if self.style.gives && kind != "file" {
            return given(kind, &n.seen).map(|text| json!(text)).filter(|_| !of.is_null());
        }
        n.question.get("file")?;
        match n.seen.split_at_checked(1)? {
            ("x", digest) if self.style.omit && digest.len() == 64 => Some(json!(format!("{digest} x"))),
            ("-", digest) if self.style.omit && digest.len() == 64 => Some(json!(digest)),
            _ => None,
        }
    }

    fn op(&self, op: &Value, asker: Option<&str>, notes: &mut Vec<Note>, parts: &mut Vec<(String, Note)>, fails: &mut bool) -> String {
        let o = |n: usize| s(&op[n]).to_owned();
        let kind = o(0);
        let q = self.fixed(op).map(|q| q[0].clone());
        let p = self.at(&o(1));
        let seen = match kind.as_str() {
            "file" => file(&p),
            "fail_if" => {
                let (seen, said) = self.read_once(&o(1));
                *fails |= said.contains("boom");
                seen
            }
            "dir" => dir(&p, &[]),
            "tree" => tree(&p),
            "link" => link(&p),
            "dir_without" => dir(&p, &list(&op[2])),
            "others_in" => others(&p, &list(&op[2])),
            "var" => std::env::var(o(1)).map_or("absent".into(), |v| format!("={v}")),
            "prog" => program(&o(1), &self.root),
            "out" => {
                let name = match o(2).as_str() {
                    "small" | "small_file" => "small.txt".into(),
                    other => other.to_owned(),
                };
                tree(&self.at(&format!("out/{}/{name}", o(3))))
            }
            "outfile" => file(&self.at(&format!("out/{}/{}", o(3), o(2)))),
            "outdir" => dir(&self.at(&format!("out/{}", o(3))), &[]),
            "own" => {
                let a = self.own(&o(1), &o(2), asker, None).answer;
                notes.push(Note { question: q.unwrap(), answer: Some(a.clone()), seen: a.to_string() });
                return a.to_string();
            }
            "part" => {
                let what = arr(&[&o(2), &o(1)]);
                let a = self.own("line", &what, asker, None).answer;
                let seen = a.to_string();
                parts.push((o(1), Note { question: own("line", what), answer: Some(a), seen: seen.clone() }));
                return seen;
            }
            "follow" => {
                let mut all = String::new();
                let mut at = o(1);
                for _ in 0..4 {
                    let (seen, said) = self.read_once(&at);
                    notes.push(engine(json!({"file": at}), seen.clone()));
                    all.push_str(&seen);
                    match said.lines().next().and_then(|l| l.strip_prefix("see ")).map(str::to_owned) {
                        Some(next) => at = next,
                        None => break,
                    }
                }
                return all;
            }
            "all_of" => {
                let seen = tree(&self.at(&format!("out/{}/made", o(2))));
                notes.push(engine(json!({"output": [op[1], "made"]}), seen.clone()));
                let mut all = seen;
                for (_, d) in definitions(&self.root, &format!("out/{}/made", o(2))) {
                    let seen = tree(&self.at(&format!("out/{}/full", s(&d["id"]))));
                    notes.push(engine(json!({"output": [d["unit"], "full"]}), seen.clone()));
                    all.push_str(&seen);
                }
                return all;
            }
            _ => panic!("no such operation: {op}"),
        };
        notes.push(engine(q.unwrap(), seen.clone()));
        // The path of a program is part of the engine's answer, and this work does not use it.
        if kind == "prog" { seen.rsplit(' ').next().unwrap().to_owned() } else { seen }
    }

    fn run(self: Arc<Self>, id: u64, units: Vec<Value>) {
        let mut rng = Rng(self.style.seed ^ id);
        let mut groups: BTreeMap<String, String> = BTreeMap::new();
        let mut worked = false;
        for u in &units {
            let name = s(&u["unit"]).to_owned();
            // It reads its definition once, so that what it notes is what it works from.
            let said = self.find(&name).map(|(p, _)| text(&self.at(&p))).unwrap_or_default();
            let Ok(d) = serde_json::from_str::<Value>(&said) else {
                self.bad(format!("run of {name:?}, which has no definition"));
                self.say(&json!({"ran": {"unit": name, "ended": "failed", "word": "no definition"}}));
                continue;
            };
            if self.style.not_run && worked && rng.odds(20) && self.out.lock().unwrap().skipped.insert(name.clone()) {
                self.say(&json!({"ran": {"unit": name, "ended": "not_run", "word": "another one ended the process"}}));
                continue;
            }
            for need in list(&d["needs"]) {
                if units.iter().any(|u| s(&u["unit"]) == need) {
                    self.bad(format!("{name} and {need}, which it needs, are in one request"));
                }
            }
            worked = true;
            let asker = d["asker"].as_str();
            let home = format!("out/{}", s(&d["id"]));
            if let Some(p) = u["outputs"]["full"]["path"].as_str() {
                let was = text(Path::new(p));
                let (head, rest) = was.split_once('\n').unwrap_or(("", ""));
                if !Path::new(p).is_absolute() || head != sha(rest.as_bytes()) {
                    self.bad(format!("the earlier output of {name:?} at {p} is not what the run left there"));
                }
            }
            let mut all = String::new();
            let (mut notes, mut parts) = (vec![], vec![]);
            let def = json!(sha(said.as_bytes()));
            all.push_str(&format!("def {def}\n"));
            notes.push(Note { question: own("def", name.as_str()), seen: def.to_string(), answer: Some(def) });
            let mut fails = false;
            for op in d["ops"].as_array().unwrap() {
                let slow = std::env::var("PROP_SLOW").ok().and_then(|v| v.parse::<u64>().ok()).unwrap_or(0) * 250;
                if self.style.sleep + slow > 0 {
                    std::thread::sleep(std::time::Duration::from_micros(rng.below((self.style.sleep + slow) as usize) as u64));
                }
                let seen = self.op(op, asker, &mut notes, &mut parts, &mut fails);
                all.push_str(&format!("{} {}\n", op[0], sha(seen.as_bytes())));
            }
            let mut shared = vec![];
            if let Some(g) = d["group"].as_str() {
                let p = format!("setup/{g}");
                let seen = file(&self.at(&p));
                all.push_str(&format!("setup {seen}\n"));
                let note = engine(json!({"file": p}), seen);
                if self.style.shared {
                    let key = format!("{}-{id}-{g}", std::process::id());
                    if groups.insert(g.to_owned(), note.seen.clone()).is_none() {
                        let asked = self.asked(&[&note]);
                        self.say(&json!({"shared": {"name": key, "asked": asked}}));
                    }
                    shared.push(key);
                    parts.push((String::new(), note));
                } else {
                    notes.push(note);
                }
            }
            let mut made: Vec<Value> = vec![];
            if let Some(g) = d["gen"].as_str() {
                let (seen, said) = self.read_once(g);
                notes.push(engine(json!({"file": g}), seen.clone()));
                all.push_str(&format!("gen {seen}\n"));
                made = said.lines().filter_map(|l| serde_json::from_str(l).ok()).collect();
            }
            // Do the work: write the outputs.
            let sum = sha(all.as_bytes());
            let n = u64::from_str_radix(&sum[..12], 16).unwrap();
            let home_at = self.at(&home);
            let _ = fs::remove_dir_all(&home_at);
            let _ = fs::remove_file(&home_at);
            let slow = std::env::var("PROP_SLOW").ok().and_then(|v| v.parse().ok()).unwrap_or(0);
            if slow > 0 {
                std::thread::sleep(std::time::Duration::from_millis(rng.below(slow) as u64));
            }
            let mut outputs = Map::new();
            if !fails {
                fs::create_dir_all(&home_at).unwrap();
                fs::write(home_at.join("full"), format!("{}\n{all}", sha(all.as_bytes()))).unwrap();
                if n % 5 == 0 {
                    fs::set_permissions(home_at.join("full"), fs::Permissions::from_mode(0o755)).unwrap();
                }
                fs::write(home_at.join("small.txt"), format!("{}", n % 3)).unwrap();
                outputs.insert("full".into(), json!({"path": format!("{home}/full")}));
                outputs.insert("small".into(), json!({"text": format!("{}", n % 3)}));
                outputs.insert("small_file".into(), json!({"path": format!("{home}/small.txt")}));
                if d["tree"] == json!(true) {
                    let t = home_at.join("tree");
                    fs::create_dir_all(t.join("sub dir")).unwrap();
                    fs::write(t.join(format!("a{}", n % 3)), "same").unwrap();
                    fs::write(t.join("sub dir/x"), format!("{}", n % 5)).unwrap();
                    symlink(format!("a{}", n % 3), t.join("link")).unwrap();
                    if n % 2 == 0 {
                        fs::create_dir(t.join("empty")).unwrap();
                    }
                    if n % 4 < 2 {
                        fs::set_permissions(t.join("sub dir/x"), fs::Permissions::from_mode(0o755)).unwrap();
                    }
                    outputs.insert("tree".into(), json!({"path": format!("{home}/tree")}));
                }
                if d["makes"] == json!(true) {
                    fs::create_dir_all(home_at.join("made")).unwrap();
                    for (k, m) in made.iter().enumerate() {
                        fs::write(home_at.join(format!("made/{k}.json")), m.to_string()).unwrap();
                    }
                    outputs.insert("made".into(), json!({"path": format!("{home}/made")}));
                }
            }
            // A run can leave a file whose name depends on what it read, so another result has another name.
            if d["vary"] == json!(true) && !fails {
                fs::write(home_at.join(format!("v{}", n % 3)), "").unwrap();
                outputs.insert("vary".into(), json!({"path": format!("{home}/v{}", n % 3)}));
            }
            // Tell it.
            let all_known = s(&d["declare"]) == "all"
                && d["group"].is_null()
                && d["gen"].is_null()
                && d["ops"].as_array().unwrap().iter().all(|op| self.fixed(op).is_some());
            let reads: BTreeMap<String, &str> = notes
                .iter()
                .chain(parts.iter().map(|p| &p.1))
                .map(|n| (n.question.to_string(), n.seen.as_str()))
                .collect();
            let vouch = d["vouch"] != json!(false);
            let skip = d["skip"] == json!(true);
            let log = json!({"ran": name, "why": u["why"], "reads": reads, "failed": fails,
                "usable": !fails && !skip && vouch && d["keep"] != json!(false), "newest": u["outputs"]});
            let omit = all_known && self.style.omit;
            let said: Vec<&Note> = if omit { vec![] } else { notes.iter().collect() };
            let mut ran = json!({"unit": name, "ended": if fails { "failed" } else { "done" }, "outputs": outputs,
                "asked": self.asked(&said), "took_ms": rng.below(9)});
            if !omit && !skip {
                ran["complete"] = json!(true);
            } else if skip {
                ran["complete"] = json!("it skipped itself");
            }
            if vouch {
                ran["observed_by"] = json!("plug-in");
            }
            let parted: Vec<Value> = parts
                .iter()
                .filter(|(f, _)| !f.is_empty())
                .map(|(f, n)| json!({"files": [f], "asked": self.asked(&[n])}))
                .collect();
            if !parted.is_empty() {
                ran["parts"] = json!(parted);
            }
            if !shared.is_empty() {
                ran["shared"] = json!(shared);
            }
            // The README: before a `ran` line that names an output, wait until the clock of each output's file system has
            // moved past the unit's last write, so that an output with the time of the line or a later one changed after it.
            let paths: Vec<PathBuf> = (ran["outputs"].as_object().into_iter().flatten())
                .filter_map(|(_, o)| o["path"].as_str())
                .map(|p| self.at(p))
                .collect();
            // PLANT=nowait, a control only: the plug-in does not wait, so that a run shows where the check can see that.
            if !paths.is_empty() && std::env::var("PLANT").as_deref() != Ok("nowait") {
                settle(&paths);
            }
            // It is done with the unit only now: a request that comes while it waits is still beside this one.
            {
                let mut out = self.out.lock().unwrap();
                writeln!(out.log, "{log}").unwrap();
                if let Some(open) = out.open.get_mut(&id) {
                    open.retain(|(u, _)| *u != name);
                }
            }
            self.say(&json!({"ran": ran}));
        }
        self.out.lock().unwrap().open.remove(&id);
        self.say(&json!({"done": id}));
    }
}

fn main() {
    // A panic on the thread of a run ends the plug-in, as one on the main thread does. Else the plug-in lives on without
    // that run, never says that it ended, and the engine waits for it for good. Not with PROP_NODUTY: there the
    // plug-in is to work on after the engine is gone.
    if std::env::var_os("PROP_NODUTY").is_none() {
        let default = std::panic::take_hook();
        std::panic::set_hook(Box::new(move |info| {
            default(info);
            std::process::exit(101);
        }));
    }
    let seed: u64 = std::env::var("PROP_STYLE").ok().and_then(|v| v.parse().ok()).unwrap_or(0);
    let mut r = Rng(seed);
    let style = Style {
        layers: r.odds(80),
        unit_layer: r.odds(70),
        names: r.odds(50),
        numbers: r.odds(50),
        facts: r.odds(50),
        first: r.odds(60) && std::env::var_os("FOUND").is_none(),
        omit: r.odds(50),
        shared: r.odds(70),
        not_run: r.odds(30),
        sleep: if r.odds(30) { 400 } else { 0 },
        takes: if r.odds(40) { 1 } else { 1 + r.below(8) },
        askers: r.odds(50),
        made: r.odds(60),
        gives: r.odds(60),
        seed,
    };
    let log = std::env::var("PROP_LOG").unwrap_or("/dev/null".into());
    let log = File::options().create(true).append(true).open(log).unwrap();
    let plug = Arc::new(Plug {
        root: std::env::current_dir().unwrap(),
        style: style.clone(),
        out: Mutex::new(Out {
            names: HashMap::new(),
            facts: HashMap::new(),
            log,
            open: BTreeMap::new(),
            skipped: BTreeSet::new(),
        }),
        paths: Mutex::new(HashMap::new()),
    });
    // Version 2: the list of units rests on every file that the listing named. A new version, so that no answer kept by
    // version 1, which may rest on too little, is used again (the engine's README).
    plug.say(&json!({"plugin": {"speaks": 3, "name": "prop", "version": "2", "takes": style.takes,
        "numbers": style.numbers, "askers": style.askers}}));
    let mut theirs: Vec<Value> = vec![];
    let mut threads = vec![];
    let (tx, lines) = std::sync::mpsc::channel();
    std::thread::spawn(move || {
        for line in std::io::stdin().lock().lines() {
            tx.send(line.unwrap()).unwrap();
        }
        // The README: stop all work at once when the input ends. The engine is gone then.
        if std::env::var_os("PROP_NODUTY").is_none() {
            std::process::exit(0);
        }
    });
    for line in lines {
        let request: Value = serde_json::from_str(&line).unwrap();
        let (kind, of) = request.as_object().unwrap().iter().next().unwrap();
        let full = |v: &Value| v.as_u64().map_or_else(|| v.clone(), |n| theirs[n as usize].clone());
        match kind.as_str() {
            "names" => theirs.extend(of.as_array().unwrap().iter().cloned()),
            "answer" => {
                let open = plug.out.lock().unwrap().open.len();
                if open >= style.takes {
                    plug.bad(format!("an `answer` while {open} requests are open, of {}", style.takes));
                }
                let asker = of["asker"].as_str();
                let mut values = HashMap::new();
                for h in of["values"].as_array().unwrap() {
                    let q = full(&h["question"]);
                    if let Some(o) = q.get("own") {
                        let now = plug.own(s(&o[0]), s(&o[1]), asker, None);
                        let was = match h["file"].as_str() {
                            Some(f) => json!(text(Path::new(f))),
                            None => h["value"].clone(),
                        };
                        let now = now.file.map(|f| json!(f)).or(now.value).unwrap_or(Value::Null);
                        if was != now {
                            plug.bad(format!("a value that is not good any more: {q} for {asker:?}: {was}, now {now}"));
                        }
                    }
                    values.insert(q.to_string(), h["value"].clone());
                }
                let answers: Vec<Value> =
                    of["questions"].as_array().unwrap().iter().map(|q| plug.answer(&full(q), asker, &values)).collect();
                plug.say(&json!({"answers": answers}));
            }
            "answer_many" => {
                let open = plug.out.lock().unwrap().open.len();
                if open >= style.takes || !style.askers {
                    plug.bad(format!("an `answer_many` while {open} requests are open, of {}, askers {}", style.takes, style.askers));
                }
                let mut answers: Vec<Value> = vec![];
                for one in of.as_array().unwrap() {
                    let (asker, none) = (one["asker"].as_str(), HashMap::new());
                    answers.extend(one["questions"].as_array().unwrap().iter().map(|q| plug.answer(&full(q), asker, &none)));
                }
                plug.say(&json!({"answers": answers}));
            }
            "run" => {
                let id = of["id"].as_u64().unwrap();
                let units = of["units"].as_array().unwrap().clone();
                let mut out = plug.out.lock().unwrap();
                let limits = units.iter().map(|u| (s(&u["unit"]).to_owned(), None)).collect();
                out.open.insert(id, limits);
                let open = out.open.len();
                drop(out);
                for u in &units {
                    let beside = plug.find(s(&u["unit"])).and_then(|(_, d)| d["beside"].as_u64());
                    if let Some(o) = plug.out.lock().unwrap().open.get_mut(&id) {
                        for x in o.iter_mut().filter(|x| x.0 == s(&u["unit"])) {
                            x.1 = beside;
                        }
                    }
                }
                let out = plug.out.lock().unwrap();
                let tight = out.open.values().flatten().filter_map(|x| x.1).min();
                drop(out);
                if tight.is_some_and(|t| open as u64 > t) || open > style.takes {
                    plug.bad(format!("BESIDE {open} requests are open; the limits are {tight:?} and {}", style.takes));
                }
                let plug = plug.clone();
                if style.takes == 1 {
                    plug.run(id, units);
                } else {
                    threads.push(std::thread::spawn(move || plug.run(id, units)));
                }
            }
            _ => plug.bad(format!("a request that is not in the messages: {line}")),
        }
    }
    for t in threads {
        t.join().unwrap();
    }
}
