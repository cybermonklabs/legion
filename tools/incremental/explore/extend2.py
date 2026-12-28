"""Second extension, after extend.py: the plug-in gives, in some styles, the answer that its run got for each kind of question,
in the form that the README tells, and it asks `others_in`. Run once."""
import pathlib


def edit(name, pairs):
    p = pathlib.Path(__file__).parent / "src" / name
    s = p.read_text()
    for a, b in pairs:
        assert s.count(a) == 1, (name, s.count(a), a)
        s = s.replace(a, b)
    p.write_text(s)


edit("plug.rs", [
    ("    askers: bool,\n    made: bool,\n    seed: u64,\n}", "    askers: bool,\n    made: bool,\n    gives: bool,\n    seed: u64,\n}"),
    ("        made: r.odds(60),\n", "        made: r.odds(60),\n        gives: r.odds(60),\n"),
    ('''        n.question.get("file")?;
        match n.seen.split_at_checked(1)? {
            _ if n.seen == "absent" => Some(json!(false)),
''', '''        let (kind, of) = n.question.as_object()?.iter().next()?;
        if n.seen == "absent" {
            return self.style.gives.then_some(json!(false));
        }
        if self.style.gives && kind != "file" {
            return given(kind, &n.seen).map(|text| json!(text)).filter(|_| !of.is_null());
        }
        n.question.get("file")?;
        match n.seen.split_at_checked(1)? {
'''),
    ("fn arr(v: &[&str]) -> String {", '''/// The answer to a question of the engine in the form that its README tells, from what the run saw in one look.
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

fn arr(v: &[&str]) -> String {'''),
    ('''            "dir_without" => json!({"dir_without": [op[1], op[2]]}),
''', '''            "dir_without" => json!({"dir_without": [op[1], op[2]]}),
            "others_in" => json!({"others_in": [op[1], op[2]]}),
'''),
    ('''            "dir_without" => dir(&p, &list(&op[2])),
''', '''            "dir_without" => dir(&p, &list(&op[2])),
            "others_in" => others(&p, &list(&op[2])),
'''),
])
edit("model.rs", [
    ('''/// All below a path, itself included. A link is seen as a link.
''', '''/// The same, where a directory that is not there has no names.
pub fn others(path: &Path, without: &[String]) -> String {
    match dir(path, without) {
        none if none == "absent" && fs::symlink_metadata(path).is_err() => String::new(),
        some => some,
    }
}

/// All below a path, itself included. A link is seen as a link.
'''),
])
edit("prop.rs", [
    ('''                6 => json!(["dir_without", dir(r), ["e0", "made"]]),
''', '''                6 if r.odds(50) => json!(["dir_without", dir(r), ["e0", "made"]]),
                6 => json!(["others_in", if r.odds(50) { dir(r) } else { "in/d7".to_owned() }, ["e0", "made"]]),
'''),
    ('''            "dir_without" => dir(&self.w.join(s(&of[0])), &list(&of[1])),
''', '''            "dir_without" => dir(&self.w.join(s(&of[0])), &list(&of[1])),
            "others_in" => others(&self.w.join(s(&of[0])), &list(&of[1])),
'''),
])
