//! TESTER (Legion INFRA-3663 independent check; a private worktree, never for delivery): ctx-memory's
//! own read of the envelopes the Envoy listener stored on JetStream for one GitHub delivery. The case
//! file that `TESTER_CASE` names holds the delivery as GitHub sent it (`raw`), the stored envelopes
//! (`stored`: subject and the exact bytes), and what ctx should do (`expect`): `projection`, build the
//! record from the envelope with no GitHub read; `marker`, read the named object from GitHub once;
//! `rest`, fall back to the repository's REST feed. The record ctx builds is compared with the
//! record ctx's own builder makes from the object GitHub sent. A run with no `TESTER_CASE` passes.

use std::fmt::Write as _;
use std::sync::{Arc, Mutex};

use axum::{extract::RawQuery, http::StatusCode, routing::post, Router};
use chrono::{TimeDelta, Timelike};

use super::super::bus::Store;
use super::super::records::{comment_built, issue_built, review_comment_built, Built};
use super::fixtures::*;

const CHILD: &str = "CTX_TEST_GITHUB_EVENTS_NOW";

fn stamp(time: DateTime<Utc>) -> String {
    time.to_rfc3339_opts(chrono::SecondsFormat::Secs, true)
}

fn case() -> Result<Value> {
    let path = std::env::var("TESTER_CASE").context("TESTER_CASE names no case file")?;
    Ok(serde_json::from_str(&std::fs::read_to_string(path)?)?)
}

fn fake_page(rows: &[Value], query: &str, sql: &str) -> Result<String> {
    let url = reqwest::Url::parse(&format!("http://example.invalid/?{query}"))?;
    let params: BTreeMap<_, _> = url.query_pairs().collect();
    let from = params.get("param_last_w").context("missing time lower bound")?;
    let after = params.get("param_last_s").context("missing subject lower bound")?;
    let to = params.get("param_to").context("missing upper bound")?;
    let limit = sql
        .split_once(" LIMIT ")
        .and_then(|(_, tail)| tail.split_whitespace().next())
        .context("missing page limit")?
        .parse()?;
    let mut selected = Vec::new();
    for row in rows {
        let at = row.get("written_at_text").and_then(Value::as_str).context("row time")?;
        let subject = row.get("subject").and_then(Value::as_str).context("row subject")?;
        if (at, subject) > (from.as_ref(), after.as_ref())
            && at <= to.as_ref()
            && params
                .iter()
                .any(|(key, prefix)| key.starts_with("param_owner") && subject.starts_with(prefix.as_ref()))
        {
            selected.push(((at, subject), row));
        }
    }
    selected.sort_by_key(|(key, _)| *key);
    let mut text = String::new();
    for (_, row) in selected.into_iter().take(limit) {
        writeln!(text, "{row}")?;
    }
    Ok(text)
}

/// The object ctx builds the delivery's record from, its record kind and its item number.
fn object_of(event: &str, raw: &Value) -> Result<(Value, &'static str, u64)> {
    let action = raw.get("action").and_then(Value::as_str).unwrap_or_default();
    // TESTER: a number GitHub sends as a JSON number; a forged string of digits is read the same,
    // as the listener's marker names it.
    let number = |path: &str| raw.pointer(path).and_then(whole).unwrap_or(0);
    Ok(match event {
        "issues" => (raw["issue"].clone(), "issue", number("/issue/number")),
        "issue_comment" => (raw["comment"].clone(), "comment", number("/issue/number")),
        "pull_request_review_comment" => (raw["comment"].clone(), "review-comment", number("/pull_request/number")),
        "sub_issues" if action.starts_with("parent_issue_") => (raw["sub_issue"].clone(), "issue", number("/sub_issue/number")),
        "sub_issues" => (raw["parent_issue"].clone(), "issue", number("/parent_issue/number")),
        other => return Err(anyhow!("no record kind for {other}")),
    })
}

fn whole(value: &Value) -> Option<u64> {
    value.as_u64().or_else(|| value.as_str().and_then(|text| text.parse().ok()))
}

fn built(kind: &str, object: &Value, subject: &Repo, number: u64, end: DateTime<Utc>) -> Built {
    match kind {
        "issue" => issue_built(object, subject, "github", end),
        "comment" => comment_built(object, subject, "github", number, end),
        _ => review_comment_built(object, subject, "github", number, end),
    }
}

fn exercise(case: &Value, now: DateTime<Utc>) -> Result<()> {
    let label = case["label"].as_str().unwrap_or_default();
    let event = case["event"].as_str().unwrap_or_default();
    let expect = case["expect"].as_str().unwrap_or_default();
    let raw = &case["raw"];
    let full = raw.pointer("/repository/full_name").and_then(Value::as_str).context("raw repository")?;
    let (owner, name) = full.split_once('/').context("raw full_name")?;
    let mut subject = repo(owner, name);
    subject.id = raw.pointer("/repository/id").and_then(Value::as_u64).unwrap_or(0);
    let stream = stream_id(&subject);
    let cursor = stamp(now - TimeDelta::minutes(5));
    let mut request = request(BTreeMap::from([(stream.clone(), cursor.clone())]))?;
    request.window_end = now - TimeDelta::minutes(3);
    let git = FakeGithub {
        repos: BTreeMap::from([(42, vec![subject.clone()])]),
        ..FakeGithub::default()
    };
    let base = api_base();
    git.page(&issues_url(&base, &subject, &cursor), page(Vec::new()));
    git.page(&head_url(&base, &subject), page(Vec::new()));
    // TESTER: a marker case's REST answer is the object of the whole delivery (`rest`), which holds
    // the fields the marked delivery lacked, so the record shows that ctx read it.
    let source = match (expect, case.get("rest")) {
        ("marker", Some(rest)) if rest.is_object() => rest,
        _ => raw,
    };
    let (mut object, kind, number) = object_of(event, source)?;
    let id = object.get("id").and_then(whole).unwrap_or(0);
    // TESTER: GitHub's REST answer names the object by a JSON number.
    if id != 0 {
        object["id"] = json!(id);
    }
    let lookup = match kind {
        "issue" => format!("{base}/repos/{owner}/{name}/issues/{number}"),
        "comment" => format!("{base}/repos/{owner}/{name}/issues/comments/{id}"),
        _ => format!("{base}/repos/{owner}/{name}/pulls/comments/{id}"),
    };
    git.page(&lookup, page(vec![object.clone()]));
    let config = config(vec![42], 60, 0);
    let first = run_reading(&git, &request, &config, &Store::load()?)?;
    let first_reads = git.get_log.borrow().clone();
    let mut next = next_request(&request, &first)?;
    next.window_end = now;
    git.page(&issues_url(&base, &subject, &stamp(request.window_end)), page(Vec::new()));
    let second = run_reading(&git, &next, &config, &Store::load()?);
    let reads: Vec<String> = git.get_log.borrow().iter().skip(first_reads.len()).cloned().collect();
    let records = match &second {
        Ok(outcome) => serde_json::to_value(&outcome.records)?,
        Err(error) => json!({"error": format!("{error:#}")}),
    };
    let want = match built(kind, &object, &subject, number, now) {
        Built::Record(record) => json!([serde_json::to_value(*record)?]),
        Built::Held => json!("held"),
        Built::Skip => json!("skip"),
    };
    let (warnings, error, streams) = match &second {
        Ok(outcome) => (
            serde_json::to_value(&outcome.warnings)?,
            json!(outcome.error),
            serde_json::to_value(&outcome.streams)?,
        ),
        Err(_) => (Value::Null, Value::Null, Value::Null),
    };
    println!(
        "TESTER-CTX {}",
        json!({"label": label, "mode": case["mode"], "expect": expect, "first_reads": first_reads, "github_reads": reads,
            "records": records, "want": want, "records_equal_want": records == want, "warnings": warnings, "error": error, "streams": streams})
    );
    match expect {
        "projection" => {
            assert!(reads.is_empty(), "{label}: ctx read GitHub {reads:?}, want no read");
            assert_eq!(records, want, "{label}: the record ctx built from the stored envelope");
        }
        "marker" => {
            assert_eq!(reads, vec![lookup.clone()], "{label}: ctx's GitHub reads, want the named object once");
            assert_eq!(records, want, "{label}: the record ctx built from the object it read");
        }
        "rest" => {
            assert!(reads.iter().any(|url| url.contains("/issues?")), "{label}: ctx read {reads:?}, want the REST feed");
        }
        // TESTER: a deletion ctx applies from the envelope alone: no GitHub read and no record.
        "deleted" => {
            assert!(reads.is_empty(), "{label}: ctx read GitHub {reads:?}, want no read");
            assert_eq!(records, json!([]), "{label}: ctx's records of a deletion");
        }
        // TESTER: a body GitHub does not send; the TESTER-CTX line records what ctx did.
        "observe" => {}
        other => return Err(anyhow!("unknown expectation {other}")),
    }
    Ok(())
}

#[test]
fn tester_envelopes() -> Result<()> {
    if std::env::var("TESTER_CASE").is_err() {
        return Ok(());
    }
    let case = case()?;
    if let Ok(now) = std::env::var(CHILD) {
        return exercise(&case, at(&now)?);
    }
    let now = Utc::now().with_nanosecond(0).context("rounding the test clock")?;
    let written = (now - TimeDelta::minutes(2)).format("%Y-%m-%d %H:%M:%S%.3f").to_string();
    let rows: Vec<Value> = case["stored"]
        .as_array()
        .context("stored")?
        .iter()
        .map(|stored| json!({"subject": stored["subject"], "written_at_text": written, "body": stored["data"]}))
        .collect();
    let newest = format!(
        "{}\n",
        json!({"newest": (now - TimeDelta::seconds(90)).format("%Y-%m-%d %H:%M:%S%.3f").to_string(),
            "oldest": (now - TimeDelta::hours(1)).format("%Y-%m-%d %H:%M:%S%.3f").to_string()})
    );
    let rows = Arc::new(rows);
    let sent = Arc::new(Mutex::new(Vec::<String>::new()));
    let runtime = tokio::runtime::Builder::new_multi_thread().worker_threads(1).enable_all().build()?;
    let listener = runtime.block_on(tokio::net::TcpListener::bind("127.0.0.1:0"))?;
    let url = format!("http://{}/", listener.local_addr()?);
    let seen = Arc::clone(&sent);
    let server = Router::new().route(
        "/",
        post(move |RawQuery(query): RawQuery, sql: String| {
            let oldest = newest.clone();
            let rows = Arc::clone(&rows);
            let seen = Arc::clone(&seen);
            async move {
                let query = query.unwrap_or_default();
                if let Ok(mut seen) = seen.lock() {
                    seen.push(sql.clone());
                }
                if sql.contains("maxOrNull(written_at)") {
                    (StatusCode::OK, oldest)
                } else if sql.contains("events.github_lane") && sql.contains("ORDER BY written_at, subject") {
                    fake_page(&rows, &query, &sql)
                        .map_or_else(|error| (StatusCode::BAD_REQUEST, error.to_string()), |page| (StatusCode::OK, page))
                } else {
                    (StatusCode::BAD_REQUEST, String::new())
                }
            }
        }),
    );
    runtime.spawn(async move { axum::serve(listener, server).await });
    let mut command = std::process::Command::new(std::env::current_exe()?);
    command.args([
        "--exact",
        &format!("{}::tester_envelopes", module_path!().trim_start_matches("ctx_memory::")),
        "--nocapture",
    ]);
    command
        .env(CHILD, stamp(now))
        .env("CTX_GITHUB_EVENTS_URL", url)
        .env_remove("CTX_GITHUB_EVENTS_PROXY")
        .env_remove("CTX_GITHUB_EVENTS_AUDIENCE")
        .env_remove("CTX_GITHUB_EVENTS_ADDRESS")
        .env_remove("CTX_GITHUB_EVENTS");
    let output = command.output()?;
    let stdout = String::from_utf8(output.stdout)?;
    let stderr = String::from_utf8(output.stderr)?;
    for line in stdout.lines().filter(|line| line.starts_with("TESTER-CTX ")) {
        println!("{line}");
    }
    assert!(output.status.success() && stdout.contains("1 passed"), "{stdout}{stderr}");
    Ok(())
}
