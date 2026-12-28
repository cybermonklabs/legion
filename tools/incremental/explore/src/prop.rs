//! The property: after each random edit, a run with the old store gives what a run from nothing gives.
//! `prop <seed> <steps> [<lo-hi units>]` prints one line for each seed, and the first difference in full.
use model::*;
use serde_json::{Value, json};
use std::collections::{BTreeMap, BTreeSet};
use std::fs;
use std::os::unix::fs::{PermissionsExt, symlink};
use std::path::{Path, PathBuf};
use std::process::{Command, Stdio};
use std::time::{Duration, SystemTime};

pub const WORDS: [&str; 9] = ["alpha", "beta", "gamma", "delta", "see in/f1", "see in/f2", "x y", "ünï", "alpha"];

pub struct World {
    pub base: PathBuf,
    pub w: PathBuf,
    pub store: PathBuf,
    pub vars: BTreeMap<String, String>,
    pub next: usize,
    pub undo: Vec<Vec<(PathBuf, Option<Thing>)>>,
    pub history: BTreeMap<String, Vec<(BTreeMap<String, String>, bool)>>,
    pub engine: PathBuf,
    pub plug: PathBuf,
    pub style: u64,
}

#[derive(Clone)]
pub enum Thing {
    File(Vec<u8>, u32),
    Link(PathBuf),
}

pub fn content(r: &mut Rng) -> String {
    let mut s = String::new();
    for _ in 0..1 + r.below(5) {
        s.push_str(if r.odds(2) { "boom" } else { r.pick(&WORDS) });
        s.push('\n');
    }
    s
}

fn write(p: &Path, c: &str) {
    fs::create_dir_all(p.parent().unwrap()).unwrap();
    fs::write(p, c).unwrap();
}

/// All paths below a directory that are files or links, relative to it.
pub fn files(at: &Path, rel: &str, all: &mut Vec<String>) {
    for e in fs::read_dir(at.join(rel)).into_iter().flatten().flatten() {
        let r = if rel.is_empty() { e.file_name().into_string().unwrap() } else { format!("{rel}/{}", e.file_name().to_str().unwrap()) };
        let t = e.file_type().unwrap();
        if t.is_dir() {
            files(at, &r, all);
        } else {
            all.push(r);
        }
    }
}

fn dirs(at: &Path, top: &str) -> Vec<String> {
    let mut all = vec![top.to_owned()];
    let mut f = vec![];
    files(at, top, &mut f);
    for e in fs::read_dir(at.join(top)).into_iter().flatten().flatten() {
        if e.file_type().unwrap().is_dir() {
            all.push(format!("{top}/{}", e.file_name().to_str().unwrap()));
        }
    }
    all
}

impl World {
    pub fn new(base: PathBuf, seed: u64) -> World {
        let _ = fs::remove_dir_all(&base);
        fs::create_dir_all(&base).unwrap();
        let exe = std::env::current_exe().unwrap();
        World {
            w: base.join("w"),
            store: base.join("store"),
            base,
            vars: BTreeMap::new(),
            next: 0,
            undo: vec![],
            history: BTreeMap::new(),
            engine: std::env::var("ENGINE")
                .map(PathBuf::from)
                .unwrap_or_else(|_| "/work/tmp/engine/tester/target-r3/release/incremental-engine".into()),
            plug: exe.with_file_name("plug"),
            style: seed,
        }
    }

    pub fn inputs(&self) -> Vec<String> {
        let mut all = vec![];
        for top in ["in", "src", "askers", "setup", "gen", "bin"] {
            files(&self.w, top, &mut all);
        }
        all
    }

    fn op(&mut self, r: &mut Rng, asker: Option<&str>) -> Value {
        let ins = self.inputs();
        let ins: Vec<&String> = ins.iter().filter(|p| p.starts_with("in/")).collect();
        let f = || -> String { String::new() };
        let _ = f;
        let file = |r: &mut Rng| -> String {
            if r.odds(15) || ins.is_empty() { format!("in/no{}", r.below(3)) } else { r.pick(&ins).to_string() }
        };
        let ds = dirs(&self.w, "in");
        let dir = |r: &mut Rng| r.pick(&ds).clone();
        let n = || 0;
        let _ = n;
        let srcs = ["a", "b", "c"];
        loop {
            let v = match r.below(19) {
                0 | 1 => json!(["file", file(r)]),
                2 => json!(["fail_if", file(r)]),
                3 => json!(["dir", dir(r)]),
                4 => json!(["tree", dir(r)]),
                5 => json!(["link", if r.odds(50) { "in/l0".to_owned() } else { file(r) }]),
                6 if r.odds(50) => json!(["dir_without", dir(r), ["e0", "made"]]),
                6 => json!(["others_in", if r.odds(50) { dir(r) } else { "in/d7".to_owned() }, ["e0", "made"]]),
                7 => json!(["var", format!("PV_{}", r.below(3))]),
                8 => json!(["prog", format!("t{}", r.below(3))]),
                9 => json!(["own", "line", json!([format!("{}", r.below(4)), file(r)]).to_string()]),
                10 => json!(["own", "words", file(r)]),
                11 => json!(["own", "grep", json!([r.pick(&WORDS), dir(r)]).to_string()]),
                12 => json!(["own", "search", json!(["e1", dir(r), dir(r)]).to_string()]),
                13 => json!(["own", "par", file(r)]),
                14 => json!(["own", "concat-line", json!([format!("{}", r.below(6)), dir(r)]).to_string()]),
                15 => json!(["part", file(r), format!("{}", r.below(3))]),
                16 => json!(["follow", file(r)]),
                17 if asker.is_some() => json!(["own", "sees", r.pick(&srcs)]),
                18 if asker.is_some() => json!(["own", "deep", r.pick(&srcs)]),
                _ => continue,
            };
            return v;
        }
    }

    fn defs(&self) -> Vec<(String, Value)> {
        definitions(&self.w, "units")
    }

    pub fn unit(&mut self, r: &mut Rng, made: bool) -> Value {
        self.next += 1;
        let k = self.next;
        let name = match k % 4 {
            0 => format!("u{k}"),
            1 => format!("unit {k}"),
            2 => format!("ü{k}"),
            _ => format!("u/{k}"),
        };
        let name = if made { format!("made {k}") } else { name };
        let asker = if r.odds(35) { Some(format!("a{}", r.below(2))) } else { None };
        let mut d = json!({"unit": name, "id": format!("i{k}")});
        let mut ops = vec![];
        if !made {
            let defs = self.defs();
            let mut needs = BTreeSet::new();
            for _ in 0..r.below(4) {
                if defs.is_empty() {
                    break;
                }
                let (_, n) = r.pick(&defs);
                if needs.insert(s(&n["unit"]).to_owned()) {
                    ops.push(self.read_of(r, n, asker.as_deref()));
                }
            }
            if !needs.is_empty() {
                d["needs"] = json!(needs);
            }
        }
        for _ in 0..1 + r.below(4) {
            ops.push(self.op(r, asker.as_deref()));
        }
        d["ops"] = json!(ops);
        if let Some(a) = &asker {
            d["asker"] = json!(a);
            if r.odds(60) {
                d["view"] = json!(true);
            }
        }
        if r.odds(4) {
            d["keep"] = json!(false);
        }
        if r.odds(4) {
            d["vouch"] = json!(false);
        }
        if r.odds(3) {
            d["skip"] = json!(true);
        }
        if r.odds(20) {
            d["tree"] = json!(true);
        }
        if std::env::var_os("VARY").is_some() && r.odds(35) {
            d["vary"] = json!(true);
        }
        if r.odds(20) {
            d["group"] = json!(format!("g{}", r.below(2)));
        }
        d["declare"] = json!(*r.pick(&["all", "all", "some", "none"]));
        if r.odds(5) {
            d["beside"] = json!(1 + r.below(3));
        }
        if !made && r.odds(8) {
            d["makes"] = json!(true);
            d["gen"] = json!(format!("gen/{k}"));
            let mut lines = String::new();
            for _ in 0..r.below(4) {
                lines.push_str(&self.made_line(r));
                lines.push('\n');
            }
            write(&self.w.join(format!("gen/{k}")), &lines);
        }
        d
    }

    fn read_of(&self, r: &mut Rng, n: &Value, asker: Option<&str>) -> Value {
        let (u, id) = (n["unit"].clone(), n["id"].clone());
        if asker.is_some() && r.odds(50) {
            return json!(["own", "osees", json!([u, id]).to_string()]);
        }
        match if n["vary"] == json!(true) && r.odds(40) { 9 } else { r.below(8) } {
            9 => json!(["outdir", u, "", id]),
            0 => json!(["outfile", u, "full", id]),
            1 => json!(["own", "outline", json!([format!("{}", r.below(4)), u, id]).to_string()]),
            2 if n["tree"] == json!(true) => json!(["out", u, "tree", id]),
            3 if n["makes"] == json!(true) => json!(["all_of", u, id]),
            4 if n["makes"] == json!(true) => json!(["out", u, "made", id]),
            5 => json!(["out", u, "small", id]),
            6 => json!(["out", u, "small_file", id]),
            _ => json!(["out", u, "full", id]),
        }
    }

    pub fn made_line(&mut self, r: &mut Rng) -> String {
        self.unit(r, true).to_string()
    }

    pub fn generate(&mut self, r: &mut Rng, lo: usize, hi: usize) {
        let w = self.w.clone();
        for k in 0..6 {
            write(&w.join(format!("in/f{k}")), &content(r));
        }
        for k in 0..3 {
            for j in 0..r.below(4) {
                write(&w.join(format!("in/d{k}/e{j}")), &content(r));
            }
            fs::create_dir_all(w.join(format!("in/d{k}"))).unwrap();
        }
        write(&w.join("in/sp ace/f"), &content(r));
        symlink("f1", w.join("in/l0")).unwrap();
        for k in 0..3 {
            for x in ["a", "b", "c"] {
                if r.odds(50) {
                    write(&w.join(format!("src/s{k}/sym_{x}")), &content(r));
                }
            }
            fs::create_dir_all(w.join(format!("src/s{k}"))).unwrap();
        }
        for a in 0..2 {
            write(&w.join(format!("askers/a{a}")), &self.order(r));
        }
        for g in 0..2 {
            write(&w.join(format!("setup/g{g}")), &content(r));
        }
        for t in 0..2 {
            write(&w.join(format!("bin/t{t}")), &content(r));
            fs::set_permissions(w.join(format!("bin/t{t}")), fs::Permissions::from_mode(0o755)).unwrap();
        }
        fs::create_dir_all(w.join("units")).unwrap();
        for _ in 0..lo + r.below(hi - lo + 1) {
            let d = self.unit(r, false);
            let k = self.next;
            write(&w.join(format!("units/{k}.json")), &d.to_string());
        }
        for v in 0..3 {
            if r.odds(50) {
                self.vars.insert(format!("PV_{v}"), format!("{}", r.below(3)));
            }
        }
    }

    fn order(&self, r: &mut Rng) -> String {
        let mut all: Vec<String> = (0..4).map(|k| format!("src/s{k}")).collect();
        for k in (1..all.len()).rev() {
            all.swap(k, r.below(k + 1));
        }
        all.truncate(1 + r.below(4));
        all.join("\n") + "\n"
    }

    fn save(&self, p: &Path) -> Option<Thing> {
        let m = fs::symlink_metadata(p).ok()?;
        if m.is_symlink() {
            return Some(Thing::Link(fs::read_link(p).unwrap()));
        }
        if m.is_dir() {
            return None;
        }
        Some(Thing::File(fs::read(p).unwrap(), m.permissions().mode()))
    }

    pub fn put(p: &Path, t: &Option<Thing>) {
        if let Ok(m) = fs::symlink_metadata(p) {
            if m.is_dir() {
                fs::remove_dir_all(p).unwrap();
            } else {
                fs::remove_file(p).unwrap();
            }
        }
        match t {
            None => {}
            Some(Thing::File(c, mode)) => {
                fs::create_dir_all(p.parent().unwrap()).unwrap();
                fs::write(p, c).unwrap();
                fs::set_permissions(p, fs::Permissions::from_mode(*mode)).unwrap();
            }
            Some(Thing::Link(to)) => {
                fs::create_dir_all(p.parent().unwrap()).unwrap();
                symlink(to, p).unwrap();
            }
        }
    }

}

fn swap(a: &Path, b: &Path) {
    let between = a.with_file_name("between");
    fs::rename(a, &between).unwrap();
    fs::rename(b, a).unwrap();
    fs::rename(&between, b).unwrap();
}

impl World {
    /// One random edit. Returns what it did.
    pub fn edit(&mut self, r: &mut Rng) -> String {
        let w = self.w.clone();
        let ins = self.inputs();
        let defs = self.defs();
        let mut saved: Vec<(PathBuf, Option<Thing>)> = vec![];
        let mut keep = |s: &World, p: &Path, saved: &mut Vec<(PathBuf, Option<Thing>)>| {
            saved.push((p.to_owned(), s.save(p)));
        };
        // A blind edit of a definition could make a unit that no honest plug-in lists.
        let blind: Vec<String> = ins.iter().filter(|p| !p.starts_with("gen/")).cloned().collect();
        let pick = r.pick(&blind).clone();
        let p = w.join(&pick);
        let what = match r.below(30) {
            0..=3 => {
                keep(self, &p, &mut saved);
                if fs::symlink_metadata(&p).unwrap().is_symlink() {
                    let _ = fs::remove_file(&p);
                }
                let mut c = text(&p);
                match r.below(4) {
                    0 => c = content(r),
                    1 => c.push_str(&format!("{}\n", r.pick(&WORDS))),
                    2 => {
                        let mut l: Vec<&str> = c.lines().collect();
                        if !l.is_empty() {
                            l.remove(r.below(l.len()));
                        }
                        c = l.iter().map(|l| format!("{l}\n")).collect();
                    }
                    // the same size, in place
                    _ => {
                        let mut b = c.into_bytes();
                        if let Some(x) = b.iter_mut().find(|x| x.is_ascii_lowercase()) {
                            *x = if *x == b'z' { b'a' } else { *x + 1 };
                        }
                        c = String::from_utf8(b).unwrap();
                    }
                }
                fs::write(&p, c).unwrap();
                format!("change {pick}")
            }
            4 => {
                let ds: Vec<String> = ["in", "src"].iter().flat_map(|t| dirs(&w, t)).collect();
                let at = w.join(r.pick(&ds)).join(*r.pick(&["e1", "n x", "sym_a", "sym_b", "e0", "f9"]));
                keep(self, &at, &mut saved);
                if at.is_dir() {
                    return "nothing".into();
                }
                let _ = fs::remove_file(&at);
                fs::write(&at, content(r)).unwrap();
                format!("add {}", at.display())
            }
            5 | 6 => {
                keep(self, &p, &mut saved);
                fs::remove_file(&p).unwrap();
                format!("delete {pick}")
            }
            7 => {
                let ds: Vec<String> = ["in", "src"].iter().flat_map(|t| dirs(&w, t)).collect();
                let to = w.join(r.pick(&ds)).join(*r.pick(&["e1", "renamed", "sym_c", "f0"]));
                if to == p || to.is_dir() {
                    return "nothing".into();
                }
                keep(self, &p, &mut saved);
                keep(self, &to, &mut saved);
                fs::rename(&p, &to).unwrap();
                format!("rename {pick} to {}", to.display())
            }
            8 => {
                let t = SystemTime::now();
                let f = fs::File::options().write(true).open(&p);
                if let Ok(f) = f {
                    f.set_modified(t).unwrap();
                }
                format!("touch {pick}")
            }
            9 => {
                // the same bytes, a new inode
                keep(self, &p, &mut saved);
                let t = self.save(&p);
                World::put(&p, &t);
                format!("rewrite {pick}")
            }
            10 => {
                keep(self, &p, &mut saved);
                if let Some(m) = fs::metadata(&p).ok().filter(|m| m.is_file()) {
                    let mode = m.permissions().mode() ^ 0o111;
                    fs::set_permissions(&p, fs::Permissions::from_mode(mode)).unwrap();
                }
                format!("chmod {pick}")
            }
            11 => {
                let l = w.join("in/l0");
                keep(self, &l, &mut saved);
                let _ = fs::remove_file(&l);
                symlink(*r.pick(&["f1", "f2", "no0", "d0"]), &l).unwrap();
                "relink in/l0".into()
            }
            12 => {
                let a = w.join(format!("askers/a{}", r.below(2)));
                keep(self, &a, &mut saved);
                fs::write(&a, self.order(r)).unwrap();
                format!("reorder {}", a.display())
            }
            13 => {
                let gens: Vec<&String> = ins.iter().filter(|p| p.starts_with("gen/")).collect();
                if gens.is_empty() {
                    return "nothing".into();
                }
                let g = w.join(r.pick(&gens));
                keep(self, &g, &mut saved);
                let mut l: Vec<String> = text(&g).lines().map(str::to_owned).collect();
                if r.odds(50) && !l.is_empty() {
                    l.remove(r.below(l.len()));
                } else {
                    l.push(self.made_line(r));
                }
                fs::write(&g, l.iter().map(|l| format!("{l}\n")).collect::<String>()).unwrap();
                format!("made units in {}", g.display())
            }
            14 => {
                let v = format!("PV_{}", r.below(3));
                saved.push((PathBuf::from(format!("${v}")), self.vars.get(&v).map(|x| Thing::File(x.clone().into_bytes(), 0))));
                if r.odds(30) {
                    self.vars.remove(&v);
                } else {
                    self.vars.insert(v.clone(), format!("{}", r.below(3)));
                }
                format!("variable {v}")
            }
            // The engine cannot tell such an edit from what a unit writes at that moment, so not while it works.
            15 | 16 if RACING.load(std::sync::atomic::Ordering::Relaxed) => return "nothing".into(),
            15 | 16 => {
                // edit an output by hand
                let mut outs = vec![];
                files(&w, "out", &mut outs);
                if outs.is_empty() {
                    return "nothing".into();
                }
                let o = w.join(r.pick(&outs));
                if r.odds(50) {
                    let _ = fs::remove_file(&o);
                    format!("delete output {}", o.display())
                } else {
                    let _ = fs::remove_file(&o);
                    let _ = fs::write(&o, "by hand\n");
                    format!("edit output {}", o.display())
                }
            }
            17 | 18 => {
                let d = self.unit(r, false);
                let at = w.join(format!("units/{}.json", self.next));
                keep(self, &at, &mut saved);
                fs::write(&at, d.to_string()).unwrap();
                format!("add unit {}", d["unit"])
            }
            19 => {
                if defs.len() < 3 {
                    return "nothing".into();
                }
                let (at, gone) = r.pick(&defs).clone();
                for (p, mut d) in defs.clone() {
                    let before = d.clone();
                    if p == at {
                        keep(self, &w.join(&p), &mut saved);
                        fs::remove_file(w.join(&p)).unwrap();
                        continue;
                    }
                    let gone_name = s(&gone["unit"]).to_owned();
                    if let Some(n) = d["needs"].as_array_mut() {
                        n.retain(|x| s(x) != gone_name);
                    }
                    let id = s(&gone["id"]).to_owned();
                    d["ops"].as_array_mut().unwrap().retain(|op| !op.to_string().contains(&format!("\"{id}\"")) && !op.to_string().contains(&format!("{id}\\\"")));
                    if d != before {
                        keep(self, &w.join(&p), &mut saved);
                        fs::write(w.join(&p), d.to_string()).unwrap();
                    }
                }
                format!("remove unit {}", gone["unit"])
            }
            20..=23 => {
                if defs.is_empty() {
                    return "nothing".into();
                }
                let k = r.below(defs.len());
                let (p, mut d) = defs[k].clone();
                keep(self, &w.join(&p), &mut saved);
                let what = match r.below(9) {
                    0 if k > 0 => {
                        let (_, n) = &defs[r.below(k)];
                        let mut needs = list(&d["needs"]);
                        if !needs.contains(&s(&n["unit"]).to_owned()) {
                            needs.push(s(&n["unit"]).to_owned());
                        }
                        d["needs"] = json!(needs);
                        let read = self.read_of(r, n, d["asker"].as_str());
                        d["ops"].as_array_mut().unwrap().push(read);
                        "add a need"
                    }
                    1 => {
                        let op = self.op(r, d["asker"].as_str());
                        d["ops"].as_array_mut().unwrap().push(op);
                        "add a read"
                    }
                    2 => {
                        let ops = d["ops"].as_array_mut().unwrap();
                        if !ops.is_empty() {
                            let i = r.below(ops.len());
                            if ops[i][0] != "out" && ops[i][0] != "outfile" && ops[i][0] != "outdir" && ops[i][0] != "all_of" && !ops[i].to_string().contains("outline") && !ops[i].to_string().contains("osees") {
                                ops.remove(i);
                            }
                        }
                        "drop a read"
                    }
                    3 => {
                        d["keep"] = json!(d["keep"] == json!(false));
                        "flip keep"
                    }
                    4 => {
                        d["declare"] = json!(*r.pick(&["all", "some", "none"]));
                        "declare"
                    }
                    5 => {
                        d["vouch"] = json!(d["vouch"] == json!(false));
                        "flip vouch"
                    }
                    6 => {
                        d["group"] = if d["group"].is_null() { json!("g0") } else { Value::Null };
                        "flip group"
                    }
                    7 => {
                        d["salt"] = json!(r.below(4));
                        "salt"
                    }
                    _ => {
                        d["skip"] = json!(d["skip"] != json!(true));
                        "flip skip"
                    }
                };
                fs::write(w.join(&p), d.to_string()).unwrap();
                format!("{what} of {}", d["unit"])
            }
            24 => {
                let g = w.join(format!("setup/g{}", r.below(2)));
                keep(self, &g, &mut saved);
                fs::write(&g, content(r)).unwrap();
                format!("setup {}", g.display())
            }
            25..=27 => {
                let Some(last) = self.undo.pop() else { return "nothing".into() };
                for (p, t) in last.iter().rev() {
                    let ps = p.to_str().unwrap();
                    if let Some(v) = ps.strip_prefix('$') {
                        match t {
                            Some(Thing::File(x, _)) => self.vars.insert(v.into(), String::from_utf8(x.clone()).unwrap()),
                            _ => self.vars.remove(v),
                        };
                    } else if let Some((a, b)) = ps.strip_prefix('#').and_then(|p| p.split_once('#')) {
                        swap(&w.join(a), &w.join(b));
                    } else {
                        World::put(p, t);
                    }
                }
                return "undo".into();
            }
            28 => {
                // the clock goes back: new bytes of the same size in place, and the old time
                let Ok(m) = fs::symlink_metadata(&p) else { return "nothing".into() };
                if m.is_symlink() {
                    return "nothing".into();
                }
                keep(self, &p, &mut saved);
                let t = m.modified().unwrap();
                let mut b = fs::read(&p).unwrap();
                if let Some(x) = b.iter_mut().find(|x| x.is_ascii_lowercase()) {
                    *x = if *x == b'z' { b'a' } else { *x + 1 };
                }
                fs::write(&p, b).unwrap();
                fs::File::options().write(true).open(&p).unwrap().set_modified(t).unwrap();
                format!("same size and old time {pick}")
            }
            29 => {
                // two directories change places, with all that is in them
                let (a, b) = *r.pick(&[("in/d0", "in/d1"), ("in/d1", "in/d2"), ("src/s0", "src/s1")]);
                if !w.join(a).is_dir() || !w.join(b).is_dir() {
                    return "nothing".into();
                }
                swap(&w.join(a), &w.join(b));
                saved.push((PathBuf::from(format!("#{a}#{b}")), None));
                format!("swap {a} and {b}")
            }
            _ => "nothing".into(),
        };
        if !saved.is_empty() {
            self.undo.push(saved);
        }
        what
    }

    /// What a question of the engine finds in the workspace now, looked up without the engine.
    pub fn look(&self, q: &str) -> Option<String> {
        let q: Value = serde_json::from_str(q).unwrap();
        let (k, of) = q.as_object().unwrap().iter().next().unwrap();
        let p = self.w.join(s(of));
        Some(match k.as_str() {
            "file" => file(&p),
            "link" => link(&p),
            "dir" => dir(&p, &[]),
            "tree" => tree(&p),
            "dir_without" => dir(&self.w.join(s(&of[0])), &list(&of[1])),
            "others_in" => others(&self.w.join(s(&of[0])), &list(&of[1])),
            "variable" => self.vars.get(s(of)).map_or("absent".into(), |v| format!("={v}")),
            "program" => program_in(s(of), &self.w, &format!("{}:/usr/bin:/bin", self.w.join("bin").display())),
            _ => return None,
        })
    }

    fn tool(&self, args: &[&str], bad: &mut Vec<String>, want: i32) {
        let o = Command::new(&self.engine).args(args).output().unwrap();
        if o.status.code() != Some(want) {
            bad.push(format!("{args:?}: {:?} {}", o.status, String::from_utf8_lossy(&o.stderr)));
        }
    }

    /// Which units of the project have a newest record in this store that says that an output has the time of the line
    /// that said that the unit ended (the plug-in did not wait for the clock: contract draft 25, the engine's
    /// `clock::UNWAITED`, which `check` lists as "unwaited"), or a later one (it changed after the line), and what the
    /// check saw: "some" units with a record, "none", or "no unit" to look at. A seed whose looks all saw "none" saw
    /// nothing; its caller fails it. A unit whose name starts with `-` cannot be named to `show` and is left out; one
    /// whose plug-in said it skipped itself keeps that reason.
    pub fn unwaited(&self, store: &Path, bad: &mut Vec<String>) -> (&'static str, Vec<(String, String)>) {
        let mut dirs = vec!["units".to_owned()];
        for e in fs::read_dir(self.w.join("out")).into_iter().flatten().flatten() {
            dirs.push(format!("out/{}/made", e.file_name().to_string_lossy()));
        }
        let mut units: Vec<String> = vec![];
        for d in dirs {
            let named = definitions(&self.w, &d).into_iter().map(|(_, d)| s(&d["unit"]).to_owned());
            units.extend(named.filter(|u| !u.starts_with('-')));
        }
        let o = Command::new(&self.engine).arg("show").arg("--store").arg(store).args(&units).output().unwrap();
        if !o.status.success() {
            bad.push(format!("show: {:?} {}", o.status, String::from_utf8_lossy(&o.stderr)));
            return ("none", vec![]);
        }
        let (mut newest, mut unwaited) = (BTreeSet::new(), vec![]);
        for record in String::from_utf8_lossy(&o.stdout).lines().filter_map(|l| serde_json::from_str::<Value>(l).ok()) {
            let (unit, complete) = (s(&record["unit"]).to_owned(), s(&record["complete"]).to_owned());
            if newest.insert(unit.clone()) && complete.contains("the line that says that its unit ended") {
                unwaited.push((unit, complete));
            }
        }
        (if units.is_empty() { "no unit" } else if newest.is_empty() { "none" } else { "some" }, unwaited)
    }

    pub fn engine(&self, w: &Path, store: &Path, jobs: usize, log: &Path, extra: &[&str]) -> (i32, String, String) {
        let jobs = jobs.to_string();
        let mut all = vec!["--jobs", jobs.as_str()];
        all.extend(extra);
        self.with(w, store, "run", &all, log)
    }

    pub fn with(&self, w: &Path, store: &Path, verb: &str, extra: &[&str], log: &Path) -> (i32, String, String) {
        let mut c = Command::new(&self.engine);
        c.arg(verb).arg("--store").arg(store).arg("--root").arg(w);
        c.args(extra);
        c.arg("--").arg(&self.plug);
        c.env_clear();
        c.env("PATH", format!("{}:/usr/bin:/bin", w.join("bin").display()));
        c.env("PROP_LOG", log).env("PROP_STYLE", self.style.to_string()).env("PROP_TMP", self.base.join("tmp"));
        c.envs(std::env::var_os("PROP_NODUTY").map(|v| ("PROP_NODUTY", v)));
        // The run from nothing is judge, so it never has the planted fault.
        if let Some(fault) = std::env::var_os("PLANT").filter(|_| !store.to_str().unwrap().contains("fresh")) {
            c.env("PLANT", fault);
        }
        for (k, v) in &self.vars {
            c.env(k, v);
        }
        c.current_dir(&self.base).stdin(Stdio::null());
        fs::create_dir_all(self.base.join("tmp")).unwrap();
        let child = c.stdout(Stdio::piped()).stderr(Stdio::piped()).spawn().unwrap();
        let id = child.id();
        let (tx, rx) = std::sync::mpsc::channel();
        std::thread::spawn(move || tx.send(child.wait_with_output().unwrap()));
        let out = match rx.recv_timeout(Duration::from_secs(120)) {
            Ok(o) => o,
            Err(_) => {
                let _ = Command::new("kill").arg("-9").arg(id.to_string()).status();
                let o = rx.recv().unwrap();
                return (-9, String::from_utf8_lossy(&o.stdout).into(), "the engine hung".into());
            }
        };
        (out.status.code().unwrap_or(-1), String::from_utf8_lossy(&out.stdout).into(), String::from_utf8_lossy(&out.stderr).into())
    }
}

/// `unit -> (kind, rest)` from what `run` printed.
pub fn ends(out: &str) -> BTreeMap<String, (String, String)> {
    let mut all = BTreeMap::new();
    for l in out.lines() {
        if l.len() < 10 || !l.is_char_boundary(10) {
            continue;
        }
        let (kind, rest) = l.split_at(10);
        let (unit, why) = rest.split_once(": ").unwrap_or((rest, ""));
        let unit = unit.strip_suffix(')').and_then(|u| u.rsplit_once(" (")).map_or(unit, |u| u.0);
        all.insert(unit.to_owned(), (kind.trim().to_owned(), why.to_owned()));
    }
    all
}

pub fn copy_inputs(from: &Path, to: &Path) {
    let _ = fs::remove_dir_all(to);
    fs::create_dir_all(to).unwrap();
    let mut all = vec![];
    files(from, "", &mut all);
    for p in all.iter().filter(|p| !p.starts_with("out/")) {
        let t = World { base: PathBuf::new(), w: PathBuf::new(), store: PathBuf::new(), vars: BTreeMap::new(), next: 0, undo: vec![], history: BTreeMap::new(), engine: PathBuf::new(), plug: PathBuf::new(), style: 0 }.save(&from.join(p));
        World::put(&to.join(p), &t);
    }
    for d in ["in", "src", "askers", "setup", "gen", "bin", "units"] {
        for x in dirs(from, d) {
            fs::create_dir_all(to.join(x)).unwrap();
        }
    }
}

/// The outputs of a run from nothing must be in the workspace, byte for byte.
pub fn compare(fresh: &Path, w: &Path) -> Vec<String> {
    let mut bad = vec![];
    for e in fs::read_dir(fresh.join("out")).into_iter().flatten().flatten() {
        let n = e.file_name();
        let (a, b) = (tree(&fresh.join("out").join(&n)), tree(&w.join("out").join(&n)));
        if a != b {
            bad.push(format!("out/{}: fresh {} workspace {}", n.to_string_lossy(), &a[..a.len().min(200)], &b[..b.len().min(200)]));
        }
    }
    bad
}

static RACING: std::sync::atomic::AtomicBool = std::sync::atomic::AtomicBool::new(false);

impl World {
    /// Starts the engine and does not wait for it.
    fn started(&self, w: &Path, store: &Path, jobs: usize) -> std::process::Child {
        let mut c = Command::new(&self.engine);
        c.arg("run").arg("--store").arg(store).arg("--root").arg(w).arg("--jobs").arg(jobs.to_string());
        c.arg("--").arg(&self.plug).env_clear();
        c.env("PATH", format!("{}:/usr/bin:/bin", w.join("bin").display()));
        c.env("PROP_LOG", "/dev/null").env("PROP_STYLE", self.style.to_string()).env("PROP_TMP", self.base.join("tmp"));
        c.envs(["PLANT", "PROP_SLOW"].iter().filter_map(|n| Some((n, std::env::var_os(n)?))));
        c.envs(&self.vars).current_dir(&self.base).stdin(Stdio::null()).stdout(Stdio::null()).stderr(Stdio::piped());
        c.spawn().unwrap()
    }
}

impl World {
    /// Starts the engine, kills it after so many milliseconds, and says how far it was.
    fn killed(&self, w: &Path, store: &Path, jobs: usize, after_ms: u64, group: bool) -> &'static str {
        use std::os::unix::process::CommandExt;
        let mut c = Command::new(&self.engine);
        c.arg("run").arg("--store").arg(store).arg("--root").arg(w).arg("--jobs").arg(jobs.to_string());
        c.arg("--").arg(&self.plug).env_clear();
        c.env("PATH", format!("{}:/usr/bin:/bin", w.join("bin").display()));
        c.env("PROP_LOG", "/dev/null").env("PROP_STYLE", self.style.to_string()).env("PROP_TMP", self.base.join("tmp"));
        c.envs(["PLANT", "PROP_SLOW", "PROP_NODUTY"].iter().filter_map(|n| Some((n, std::env::var_os(n)?))));
        c.envs(&self.vars).current_dir(&self.base).stdin(Stdio::null()).stdout(Stdio::null()).stderr(Stdio::null());
        let mut child = c.process_group(0).spawn().unwrap();
        std::thread::sleep(Duration::from_millis(after_ms));
        if child.try_wait().unwrap().is_some() {
            return "it had ended";
        }
        let id = if group { format!("-{}", child.id()) } else { child.id().to_string() };
        Command::new("/usr/bin/kill").args(["-9", "--", &id]).status().unwrap();
        child.wait().unwrap();
        // With PROP_NODUTY the plug-in of an engine killed alone works on, and may write an output while the next engine
        // runs, which that engine rightly takes as written after its unit's `ran` line. Wait until each process of the
        // group has ended (prop is their subreaper then), so that the check of the wait blames no plug-in for another's.
        if !group && std::env::var_os("PROP_NODUTY").is_some() {
            while unsafe { libc::waitpid(-(child.id() as i32), std::ptr::null_mut(), 0) } > 0 {}
        }
        "while it ran"
    }

    /// Damages one thing in the store. Not a withdrawal, which is never only a loss of time.
    fn damage(&self, r: &mut Rng) -> Option<String> {
        let mut all = vec![];
        for part in ["records", "objects"] {
            files(&self.store, part, &mut all);
        }
        all.sort();
        files(&self.store, "layers", &mut all);
        all.push("stamps".to_owned());
        let which = if r.odds(30) { all[all.len() - 1 - r.below(2)].clone() } else { r.pick(&all).clone() };
        let p = self.store.join(&which);
        let mut bytes = fs::read(&p).ok()?;
        let how = match r.below(5) {
            0 if !bytes.is_empty() => {
                let k = r.below(bytes.len());
                bytes[k] ^= 1 << r.below(8);
                "a flipped bit"
            }
            1 => {
                bytes.truncate(r.below(bytes.len() + 1));
                "a cut end"
            }
            2 => {
                fs::remove_file(&p).unwrap();
                return Some(format!("the loss of {which}"));
            }
            3 => {
                let from = self.store.join(r.pick(&all));
                bytes = fs::read(from).unwrap_or_default();
                "another file in place of"
            }
            _ => {
                bytes = b"foreign\n".to_vec();
                "foreign bytes in place of"
            }
        };
        fs::write(&p, bytes).unwrap();
        Some(if how.ends_with(" of") { format!("{how} {which}") } else { format!("{how} of {which}") })
    }
}

fn main() {
    let a: Vec<String> = std::env::args().collect();
    let seed: u64 = a[1].parse().unwrap();
    let steps: usize = a[2].parse().unwrap();
    let (lo, hi) = a.get(3).and_then(|x| x.split_once('-')).map_or((5, 40), |(l, h)| (l.parse().unwrap(), h.parse().unwrap()));
    let base = PathBuf::from(std::env::var("PROP_DIR").unwrap_or("/work/tmp/engine/tester/scratch".into())).join(format!("s{seed}"));
    let mut world = World::new(base.clone(), seed);
    // With PROP_NODUTY a plug-in outlives its killed engine; it is then prop's child, so that `killed` can wait for it.
    if std::env::var_os("PROP_NODUTY").is_some() {
        unsafe { libc::prctl(libc::PR_SET_CHILD_SUBREAPER, 1) };
    }
    let mut r = Rng(seed);
    world.generate(&mut r, lo, hi);
    let mut counts: BTreeMap<String, usize> = BTreeMap::new();
    let mut needless: BTreeMap<String, usize> = BTreeMap::new();
    let mut always: BTreeMap<String, usize> = BTreeMap::new();
    let mut reasons: BTreeMap<String, usize> = BTreeMap::new();
    let mut edits = vec![];
    for step in 0..steps {
        let what = if step == 0 { "start".to_owned() } else { world.edit(&mut r) };
        edits.push(what.clone());
        let jobs = 1 + r.below(8);
        if std::env::var("ONE_STYLE").is_err() {
            world.style = r.next();
        }
        let mut side = vec![];
        let (wd, sd) = (world.w.clone(), world.store.clone());
        let none = base.join("nolog");
        let mut said = None;
        match r.below(24) {
            0 => { let _ = fs::remove_file(sd.join("layers")); let _ = fs::remove_dir_all(sd.join("layers")); edits.push("no layers".into()); }
            1 => { let _ = fs::remove_file(sd.join("stamps")); let _ = fs::remove_dir_all(sd.join("stamps")); edits.push("no stamps".into()); }
            2 | 3 if std::env::var("MODE").unwrap_or_default().contains("DAMAGE") => {}
            2 => { world.tool(&["collect", "--store", sd.to_str().unwrap(), "--days", "0"], &mut side, 0); world.history.clear(); edits.push("collect 0 days".into()); }
            3 => { world.tool(&["collect", "--store", sd.to_str().unwrap()], &mut side, 0); edits.push("collect".into()); }
            4 => { world.tool(&["withdraw", "--store", sd.to_str().unwrap(), "--off"], &mut side, 0);
                   world.tool(&["withdraw", "--store", sd.to_str().unwrap(), "--on"], &mut side, 0); edits.push("off and on".into()); }
            5..=8 => {
                let before = tree(&wd);
                said = Some(world.with(&wd, &sd, "status", &[], &none).1);
                if before != tree(&wd) { side.push("status changed the workspace".to_owned()); }
            }
            // Its inputs are copied now, and the race comes later, so the two could not be compared.
            9 | 10 if step > 0 && !std::env::var("MODE").unwrap_or_default().contains("RACE") => {
                // another workspace with the same content and the same store
                let other = base.join("other");
                copy_inputs(&wd, &other);
                let (c, o, x) = world.engine(&other, &sd, jobs, &base.join("olog"), &[]);
                edits.push(format!("another workspace: exit {c}"));
                if c == 2 { side.push(format!("another workspace: {o} {x}")); }
            }
            _ => {}
        }
        let log = base.join("log");
        let _ = fs::remove_file(&log);
        let mode = std::env::var("MODE").unwrap_or_default();
        let mut tally = |what: String| *counts.entry(what).or_default() += 1;
        let (wd, sd) = (world.w.clone(), world.store.clone());
        let mut disrupted: Vec<String> = vec![];
        if mode.contains("KILL") {
            // KILL1 ends the engine alone, and what its plug-in does goes on; KILLG ends both.
            for _ in 0..1 + r.below(3) {
                let shift = 4 + r.below(5);
                let after = r.below(1 << shift);
                let left = world.killed(&wd, &sd, jobs, after as u64, mode.contains("KILLG"));
                tally(format!("killed: {left}"));
            }
        }
        if mode.contains("FULL") {
            // The store is a small file system of its own. It gets full while the engine works, and has place again later.
            if step == 0 {
                fs::create_dir_all(&sd).unwrap();
                assert!(Command::new("mount").args(["-t", "tmpfs", "-o", "size=6m", "tmpfs"]).arg(&sd).status().unwrap().success());
            }
            let _ = fs::write(sd.join("filler"), vec![0; 7 << 20]);
            let size = fs::metadata(sd.join("filler")).unwrap().len();
            let place = [0, 4, 8, 16, 40, 100, 300][r.below(7)] << 10;
            fs::File::options().write(true).open(sd.join("filler")).unwrap().set_len(size.saturating_sub(place)).unwrap();
            let (c, _, x) = world.engine(&wd, &sd, jobs, &none, &[]);
            let why = if x.contains("No space left") { "no space left" } else { "" };
            tally(format!("{:3} KiB of place in the store: exit {c} {why}", place >> 10));
            fs::remove_file(sd.join("filler")).unwrap();
        }
        if mode.contains("RACE") && step > 0 {
            // Somebody edits the project while the engine works. The quiet run after it has to be right again.
            // Without reuse every unit runs, so an edit meets one that is at work.
            let all_run = r.odds(60);
            if all_run {
                world.tool(&["withdraw", "--store", sd.to_str().unwrap(), "--off"], &mut side, 0);
            }
            let child = world.started(&wd, &sd, jobs);
            RACING.store(true, std::sync::atomic::Ordering::Relaxed);
            for _ in 0..1 + r.below(5) {
                std::thread::sleep(Duration::from_millis(r.below(70) as u64));
                edits.push(format!("DURING THE RUN: {}", world.edit(&mut r)));
            }
            RACING.store(false, std::sync::atomic::Ordering::Relaxed);
            // The deadline of `with`: a run that never ends is a finding with its seed and step, not a hang of prop.
            let id = child.id();
            let (tx, rx) = std::sync::mpsc::channel();
            std::thread::spawn(move || tx.send(child.wait_with_output().unwrap()));
            let (o, hung) = match rx.recv_timeout(Duration::from_secs(120)) {
                Ok(o) => (o, false),
                Err(_) => {
                    let _ = Command::new("kill").arg("-9").arg(id.to_string()).status();
                    (rx.recv().unwrap(), true)
                }
            };
            if all_run {
                world.tool(&["withdraw", "--store", sd.to_str().unwrap(), "--on"], &mut side, 0);
            }
            let said = String::from_utf8_lossy(&o.stderr).replace(base.to_str().unwrap(), "");
            let why = said.lines().find(|l| l.contains("incremental:") || l.contains("panicked")).unwrap_or("");
            let short: String = why.chars().filter(|c| !c.is_ascii_digit()).take(70).collect();
            tally(format!("edited while it ran: exit {:?} {short}", o.status.code()));
            if hung {
                side.push(format!("the engine hung in a run with edits (seed {seed} step {step}): killed after 120 s; {why}"));
            }
            // Each panic counts, under the name of whose it is: one in plug.rs or in model.rs, its library, is the
            // plug-in's. A race in which the plug-in died tested little, and an engine panic after it must not hide.
            for l in said.lines().filter(|l| l.contains("panicked at")) {
                let ours = ["src/plug.rs", "src/model.rs"].iter().any(|f| l.contains(f));
                side.push(format!("{} panicked in a run with edits: {l}", if ours { "the plug-in" } else { "the engine" }));
            }
            // The wait before `ran` (contract draft 25). Nothing edits an output while the engine works (edits 15 and 16
            // wait for the race to end), so a newest record that says that an output has the time of its unit's line, or
            // changed after it, is a plug-in that did not wait or wrote late, or the engine's fault. A file system whose
            // clock does not serve keeps nothing.
            let (saw, unwaited) = world.unwaited(&sd, &mut side);
            tally(format!("after a run with edits, units with a record: {saw}"));
            for (unit, why) in unwaited {
                tally("after a run with edits, unwaited records".to_owned());
                side.push(format!("the newest record of {unit:?} after a run with edits (seed {seed} step {step}): {why}"));
            }
            if said.contains("nothing here can be kept") {
                tally("a run with edits: the engine says that a clock does not serve, so nothing there can be kept".to_owned());
            }
        }
        if mode.contains("READONLY") && step > 0 {
            let set = |mode: &str| Command::new("chmod").args(["-R", mode]).arg(&sd).status().unwrap();
            set("a-w");
            let (c, _, x) = world.engine(&wd, &sd, jobs, &none, &[]);
            tally(format!("read-only store: exit {c}: {}", x.replace(base.to_str().unwrap(), "").chars().take(60).collect::<String>()));
            set("u+w");
        }
        if mode.contains("DAMAGE") && step > 0 {
            for _ in 0..1 + r.below(3) {
                if let Some(what) = world.damage(&mut r) {
                    disrupted.push(what);
                }
            }
        }
        let stop = std::sync::Arc::new(std::sync::atomic::AtomicBool::new(false));
        let mut beside = vec![];
        if mode.contains("COLLECT") {
            let (stop, sd, engine) = (stop.clone(), sd.clone(), world.engine.clone());
            let days = if mode.contains("COLLECT30") || r.odds(50) { "30" } else { "0" };
            beside.push(std::thread::spawn(move || {
                let mut bad = vec![];
                while !stop.load(std::sync::atomic::Ordering::Relaxed) {
                    let o = Command::new(&engine).args(["collect", "--days", days, "--store"]).arg(&sd).output().unwrap();
                    if !o.status.success() {
                        bad.push(format!("collect beside a run: {}", String::from_utf8_lossy(&o.stderr)));
                    }
                }
                bad
            }));
        }
        if mode.contains("WITHDRAW") {
            let (stop, sd, engine, mut r2) = (stop.clone(), sd.clone(), world.engine.clone(), Rng(r.next()));
            let units: Vec<String> = world.history.keys().cloned().collect();
            beside.push(std::thread::spawn(move || {
                let mut bad = vec![];
                let mut say = |args: &[&str]| {
                    let o = Command::new(&engine).args(args).arg("--store").arg(&sd).output().unwrap();
                    if !o.status.success() {
                        bad.push(format!("{args:?} beside a run: {}", String::from_utf8_lossy(&o.stderr)));
                    }
                    String::from_utf8_lossy(&o.stdout).into_owned()
                };
                for _ in 0..1 + r2.below(4) {
                    std::thread::sleep(Duration::from_millis(r2.below(25) as u64));
                    if stop.load(std::sync::atomic::Ordering::Relaxed) {
                        break;
                    }
                    if units.is_empty() || r2.odds(50) {
                        say(&["withdraw", "--off", "--why", "a test"]);
                        say(&["withdraw", "--on"]);
                    } else {
                        let unit = r2.pick(&units).clone();
                        if unit.starts_with('-') {
                            continue;
                        }
                        let shown = say(&["show", &unit]);
                        if let Some(v) = shown.lines().next().and_then(|l| serde_json::from_str::<Value>(l).ok()) {
                            say(&["withdraw", "--record", s(&v["id"]), "--why", "a test"]);
                        }
                    }
                }
                bad
            }));
        }
        let second = if mode.contains("TWO") {
            let other = base.join("second");
            copy_inputs(&wd, &other);
            Some((other, false))
        } else if mode.contains("SAME") {
            Some((wd.clone(), true))
        } else {
            None
        };
        if let Some((other, _)) = &second {
            let me = World { base: world.base.clone(), w: other.clone(), store: sd.clone(), vars: world.vars.clone(), next: 0,
                undo: vec![], history: BTreeMap::new(), engine: world.engine.clone(), plug: world.plug.clone(), style: r.next() };
            let (other, sd, log2) = (other.clone(), sd.clone(), base.join("log2"));
            let wait = r.below(30) as u64;
            beside.push(std::thread::spawn(move || {
                std::thread::sleep(Duration::from_millis(wait));
                let (c, _, x) = me.engine(&other, &sd, jobs, &log2, &[]);
                if c == 2 && x.contains("another engine works in") {
                    vec!["REFUSED".to_owned()]
                } else if c == 2 || c < 0 {
                    vec![format!("the second engine: exit {c}: {x}")]
                } else {
                    vec![]
                }
            }));
        }
        let (mut code, mut out, mut err) = world.engine(&wd, &sd, jobs, &log, &[]);
        stop.store(true, std::sync::atomic::Ordering::Relaxed);
        for b in beside {
            let said = b.join().unwrap();
            if said == ["REFUSED"] {
                tally("the second engine was refused".into());
            } else {
                side.extend(said);
            }
        }
        if code == 2 && mode.contains("SAME") && err.contains("another engine works in") {
            tally("the first engine was refused, because the second was there before".into());
            (code, out, err) = world.engine(&wd, &sd, jobs, &log, &[]);
        }
        if code == 2 && mode.contains("COLLECT") && err.contains("/store/records/") && err.contains("No such file") {
            tally("collect beside a run stopped the engine: a record was gone when it was read".into());
            (code, out, err) = world.engine(&wd, &sd, jobs, &log, &[]);
        }
        if code == 2 && !disrupted.is_empty() {
            // It said that it cannot go on. Take the damaged things away, as a person would, and go on.
            tally(format!("damage stopped the engine: {}: {}", disrupted.join("; "), err.replace(base.to_str().unwrap(), "").chars().take(110).collect::<String>()));
            for d in &disrupted {
                let p = sd.join(d.split_once(" of ").unwrap().1);
                let _ = fs::remove_dir_all(&p);
                let _ = fs::remove_file(&p);
            }
            (code, out, err) = world.engine(&wd, &sd, jobs, &log, &[]);
        }
        for d in &disrupted {
            edits.push(format!("damage: {d}"));
            let part = d.split_once(" of ").unwrap();
            tally(format!("damage: {} of {}", part.0, part.1.split('/').next().unwrap()));
        }
        let mut left = vec![];
        files(&wd, "", &mut left);
        if let Some(l) = left.iter().find(|l| l.contains(".incremental-")) {
            tally("a scratch file of the engine stays in the workspace".into());
            fs::remove_file(wd.join(l)).unwrap();
        }
        if let Some((other, same)) = second.filter(|(_, same)| !same) {
            let _ = same;
            let fresh2 = base.join("fresh2");
            copy_inputs(&wd, &fresh2);
            let s2 = base.join("fresh2-store");
            let _ = world.engine(&fresh2, &s2, jobs, &none, &[]);
            side.extend(compare(&fresh2, &other).into_iter().map(|b| format!("the second workspace: {b}")));
            for d in [&fresh2, &s2, &other] {
                fs::remove_dir_all(d).unwrap();
            }
        }
        let fresh = base.join("fresh");
        copy_inputs(&world.w, &fresh);
        let fstore = base.join("fresh-store");
        let _ = fs::remove_dir_all(&fstore);
        let flog = base.join("flog");
        let (fcode, fout, ferr) = world.engine(&fresh, &fstore, 1 + r.below(8), &flog, &[]);
        let _ = fs::remove_file(&flog);
        let (e, fe) = (ends(&out), ends(&fout));
        let mut bad = compare(&fresh, &world.w);
        bad.append(&mut side);
        if base.join("other").exists() {
            bad.extend(compare(&fresh, &base.join("other")).into_iter().map(|b| format!("another workspace: {b}")));
            for l in text(&base.join("olog")).lines() {
                let v: Value = serde_json::from_str(l).unwrap();
                if let Some(b) = v.get("bad") {
                    if s(b).starts_with("BESIDE") {
                        continue;
                    }
                    if mode.contains("DAMAGE") && s(b).contains("/store/objects/") {
                        continue;
                    }
                    bad.push(format!("the plug-in says in the other workspace: {b}"));
                } else {
                    let reads = v["reads"].as_object().unwrap().iter().map(|(k, v)| (k.clone(), s(v).to_owned())).collect();
                    let h = world.history.entry(s(&v["ran"]).to_owned()).or_default();
                    h.insert(0, (reads, v["usable"] == json!(true)));
                }
            }
            let _ = fs::remove_dir_all(base.join("other"));
            let _ = fs::remove_file(base.join("olog"));
        }
        if let Some(said) = said {
            for (u, (k, why)) in ends(&said) {
                let did = e.get(&u).map_or("nothing", |x| x.0.as_str());
                *counts.entry(format!("status {k}: {did}")).or_default() += 1;
                let good = match k.as_str() {
                    "holds" => did == "kept",
                    "restores" => did == "restored",
                    "runs" => did == "ran" || did == "failed",
                    _ => true,
                };
                if !good && mode.is_empty() {
                    bad.push(format!("status said {k} of {u} ({why}), and the run: {:?}", e.get(&u)));
                }
            }
        }
        if r.odds(10) {
            if std::env::var("SNAP").is_ok() {
                let snap = base.with_extension(format!("snap{step}"));
                let _ = Command::new("cp").arg("-a").arg(&base).arg(&snap).status();
                fs::write(snap.join("style"), world.style.to_string()).unwrap();
            }
            let jobs = if std::env::var("CHECK_JOBS").is_ok() { "8" } else { "1" };
            let (c, o, x) = world.with(&world.w, &world.store, "check", &["--rerun", "3", "--jobs", jobs], &base.join("clog"));
            *counts.entry(format!("check: exit {c}")).or_default() += 1;
            let real = o.lines().filter(|l| !l.contains("\"now\":null")).count();
            if o.lines().count() > real {
                *counts.entry("check says null, which the plug-in never says".into()).or_default() += 1;
            }
            // Known at ee5af51b513: a check that takes a unit which another one makes ends with this error.
            let is_known = std::env::var_os("KNOWN_MADE").is_some() && x.contains("there is no unit made ");
            if is_known {
                *counts.entry("check: ended, because it took a unit that another one makes".into()).or_default() += 1;
            }
            if c != 0 && !x.contains("nothing was checked") && !is_known {
                bad.push(format!("check: {o} {x}"));
            }
        }
        let mut all_defs = definitions(&world.w, "units");
        for (_, d) in all_defs.clone() {
            all_defs.extend(definitions(&world.w, &format!("out/{}/made", s(&d["id"]))));
        }
        for (_, d) in &all_defs {
            let never = d["keep"] == json!(false) || d["vouch"] == json!(false) || d["skip"] == json!(true);
            if let Some((k, _)) = e.get(s(&d["unit"])).filter(|x| never && (x.0 == "kept" || x.0 == "restored")) {
                bad.push(format!("{} is {k}, and may never be", d["unit"]));
            }
        }
        let class = |k: &str| match k {
            "kept" | "restored" | "ran" => "good",
            o => if o == "failed" { "failed" } else { "no run" },
        };
        for (u, (k, _)) in &fe {
            let mine = e.get(u).map(|x| class(&x.0));
            if mine != Some(class(k)) {
                bad.push(format!("{u}: fresh {k}, workspace {:?}", e.get(u)));
            }
        }
        for u in e.keys() {
            if !fe.contains_key(u) {
                bad.push(format!("{u}: only in the workspace run"));
            }
        }
        if code != fcode {
            bad.push(format!("exit {code} and fresh {fcode}"));
        }
        if code == 2 || fcode == 2 || code < 0 {
            bad.push(format!("the engine failed: {err} / {ferr}"));
        }
        for l in text(&log).lines().chain(text(&base.join("flog-bad")).lines()) {
            let v: Value = serde_json::from_str(l).unwrap();
            if let Some(b) = v.get("bad") {
                if s(b).starts_with("BESIDE") {
                    *counts.entry("beside broken".into()).or_default() += 1;
                    continue;
                }
                if mode.contains("DAMAGE") && s(b).contains("/store/objects/") {
                    *counts.entry("a damaged object was handed out as the earlier output".into()).or_default() += 1;
                    continue;
                }
                bad.push(format!("the plug-in says: {b}"));
                continue;
            }
            let u = s(&v["ran"]).to_owned();
            let reads: BTreeMap<String, String> =
                v["reads"].as_object().unwrap().iter().map(|(k, v)| (k.clone(), s(v).to_owned())).collect();
            let usable = v["usable"] == json!(true);
            let kind = e.get(&u).map(|x| x.1.clone()).unwrap_or_default();
            let kind = kind.split(" was ").next().unwrap().to_owned();
            let mut h = world.history.remove(&u).unwrap_or_default();
            if let Some(k) = h.iter().position(|(r, us)| *r == reads && *us && usable) {
                let class = format!("{} ({})", if k == 0 { "same as newest" } else { "same as an older one" }, kind.chars().take(90).collect::<String>());
                // The plug-in did not say what a known question rests on, nor what its run got: the README says that this costs a run.
                if class.contains("nobody can tell if {\"own\"") {
                    *counts.entry("a run because the plug-in left something out".into()).or_default() += 1;
                    h[k].1 = false;
                    h[k].1 = false;
                } else {
                    *needless.entry(class).or_default() += 1;
                }
                if std::env::var("SHOW").is_ok() {
                    println!("NEEDLESS seed {seed} step {step} {u} (record {k} of mine): {}\n   after {:?}", v["why"], &edits[edits.len().saturating_sub(5)..]);
                }
            }
            if h.first().is_some_and(|(r, _)| *r == reads) && !usable {
                let class = format!("always runs ({})", kind.chars().take(70).collect::<String>().replace(&u, "U"));
                *always.entry(class).or_default() += 1;
            }
            if let (Some(q), Some((old, _))) = (v["why"]["changed"].get("question"), h.first()) {
                let q = q.to_string();
                let now = reads.get(&q).cloned().or_else(|| world.look(&q));
                let truth = match (old.get(&q), now) {
                    (Some(a), Some(b)) if *a == b && v["why"]["changed"]["now"].is_null() => "not known, so never equal",
                    (Some(a), Some(b)) if *a == b && !mode.is_empty() => "not counted: another engine wrote records too",
                    // A record that is stated anew is the newest again, so the reason may be about an older run of mine.
                    (Some(a), Some(b)) if *a == b && h.iter().any(|(r, _)| r.get(&q).is_some_and(|c| *c != b)) => {
                        "true of an older run, whose record may have been stated anew"
                    }
                    (Some(a), Some(b)) if *a == b => {
                        bad.push(format!("{u} ran because {q} changed, which it did not: {}", v["why"]));
                        "false"
                    }
                    (Some(_), Some(_)) => "true",
                    (None, _) if q.contains("asks") || q.contains("may_keep") => "about the unit",
                    (None, _) => "not in my notes of the newest run",
                    (_, None) => "own question, asked before and not now",
                };
                *reasons.entry(truth.into()).or_default() += 1;
            } else {
                if std::env::var("SHOW").is_ok() && v["why"].to_string().contains("miss something: {") {
                    println!("MISS seed {seed} step {step} {u}: {}\n   after {:?}", v["why"], &edits[edits.len().saturating_sub(5)..]);
                }
                let w = if v["why"].to_string().contains("changed while it ran") {
                    "the newest record says that an input changed while it ran".to_owned()
                } else {
                    v["why"].to_string().chars().take(60).collect()
                };
                *reasons.entry(w).or_default() += 1;
            }
            h.insert(0, (reads, usable && v["failed"] != json!(true)));
            h.truncate(40);
            world.history.insert(u, h);
        }
        for l in text(&base.join("clog")).lines() {
            let v: Value = serde_json::from_str(l).unwrap();
            if v.get("bad").is_none() {
                let reads = v["reads"].as_object().unwrap().iter().map(|(k, v)| (k.clone(), s(v).to_owned())).collect();
                let good = v["usable"] == json!(true) && v["failed"] != json!(true);
                world.history.entry(s(&v["ran"]).to_owned()).or_default().insert(0, (reads, good));
            }
        }
        let _ = fs::remove_file(base.join("clog"));
        for (_, (k, _)) in &e {
            *counts.entry(k.clone()).or_default() += 1;
        }
        if !bad.is_empty() {
            println!("seed {seed} step {step} style {}: {} differences after edits", world.style, bad.len());
            for x in &edits[edits.len().saturating_sub(6)..] {
                println!("  edit: {x}");
            }
            for b in bad.iter().take(12) {
                println!("  {b}");
            }
            println!("  workspace run:\n{}", out.lines().map(|l| format!("    {l}")).collect::<Vec<_>>().join("\n"));
            println!("  stderr: {err}");
            println!("  fresh stderr: {ferr}");
            std::process::exit(1);
        }
    }
    // A check that looked and found no record after any run of the seed saw nothing, so it cannot have passed.
    let none = counts.contains_key("after a run with edits, units with a record: none");
    if none && !counts.contains_key("after a run with edits, units with a record: some") {
        println!("seed {seed}: after no run with edits did a unit have a record, so the clock check saw nothing; {counts:?}");
        std::process::exit(1);
    }
    println!("seed {seed}: {steps} steps clean; {counts:?}; needless {needless:?}; {always:?}; reasons {reasons:?}");
    let _ = fs::remove_dir_all(&base);
}
