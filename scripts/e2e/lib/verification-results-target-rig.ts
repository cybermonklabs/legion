// The per-run fixture every case group of the target process proof
// (verification-results-targets.ts) takes: the proof-owned work directory and captured fixtures,
// the actual action under its strict stand-ins (verification-results-target-action.ts), the
// pull-request heads it publishes through the real bus, the verdicts it reads back over HTTP and
// through the real `dispatch results`, and the deliberate semantic inputs it feeds the action.
import { execFileSync } from "node:child_process";
import { mkdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { equalEvidence } from "../ci-target-results-compare";
import { proofRepository } from "./verification-results-actions";
import {
  type ActionResult,
  type ActionRun,
  prepareAction,
  producerWords,
  type Relay,
  relayOf,
} from "./verification-results-target-action";
import { checksSchema, type Proof } from "./verification-results-target-common";

interface Expected {
  execution?: string;
  base?: string;
  terminal?: string;
  test?: string;
  configuration?: string;
}
interface BundleOptions {
  status?: string;
  execution?: string;
  flags?: string;
  external?: boolean;
}
interface SelectionOptions {
  configuration?: string;
  selected?: boolean;
  external?: boolean;
  /** A fault of the selection's relay: another sender, or another record of its producer. */
  relay?: (relay: Relay) => Relay;
  /** The producer the snapshot names in its own words, where they are not its record's. */
  words?: (relay: Relay) => Relay["producer"];
  /** Dispatch is to refuse the write (ActionResult.refused). */
  refused?: boolean;
}

export interface TargetRig {
  readonly proof: Proof;
  readonly root: string;
  readonly work: string;
  readonly fixtures: string;
  readonly fakes: string;
  readonly actionRun: ActionRun;
  readonly headFor: (issue: string, head: string) => Promise<void>;
  readonly outcome: (
    issue: string,
    id: string,
    head: string,
    want: string,
    expected?: Expected
  ) => Promise<void>;
  readonly bundle: (label: string, options?: BundleOptions) => string;
  readonly selection: (
    label: string,
    head: string,
    atBase: string,
    options?: SelectionOptions
  ) => Promise<ActionResult>;
  /** The next selection's relay, from the counter selection numbers its own by. */
  readonly relay: () => Relay;
}

export function createTargetRig(
  proof: Proof,
  { root, work, fixtures, binary }: { root: string; work: string; fixtures: string; binary: string }
): TargetRig {
  const { fakes, actionRun } = prepareAction(proof, root, work, binary);
  return {
    proof,
    root,
    work,
    fixtures,
    fakes,
    actionRun,
    ...pullRequestVerdicts(proof),
    ...semanticInputs(root, work, actionRun),
  };
}

/** Publishes each issue's pull-request head once, and reads a check's derived CI answer at a head
 *  from the results route and from the real `dispatch results`. */
function pullRequestVerdicts(proof: Proof): Pick<TargetRig, "headFor" | "outcome"> {
  const publishedHeads = new Set<string>();
  async function headFor(issue: string, head: string): Promise<void> {
    const key = `${issue}/${head}`;
    if (publishedHeads.has(key)) return;
    const number = 8642 + publishedHeads.size;
    const now = new Date().toISOString();
    const url = `https://github.com/${proofRepository}/pull/${number}`;
    const pull = {
      number,
      html_url: url,
      state: "open",
      merged: false,
      title: `${issue} target proof`,
      body: `Proves ${issue}.`,
      updated_at: now,
      head: { sha: head, ref: `legion/${issue}`, repo: { full_name: proofRepository } },
      base: { ref: "main", repo: { full_name: proofRepository } },
    };
    const seeded = await fetch(`${proof.githubUrl}/__proof/pull`, {
      method: "PUT",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ number, pull }),
    });
    if (!seeded.ok) throw new Error(`pull fixture setup: ${seeded.status}`);
    await proof.publishPullRequest(
      {
        action: "opened",
        base_ref: "main",
        body: pull.body,
        head_ref: pull.head.ref,
        head_repo: proofRepository,
        head_sha: head,
        kind: "pr",
        merged: "false",
        number: String(number),
        repo: proofRepository,
        title: pull.title,
        updated_at: now,
        url,
      },
      proofRepository
    );
    const deadline = Date.now() + 30_000;
    while (
      (await proof.sql(
        `select count(*) from pull_request_heads where repo='${proofRepository}' and number=${number} and issue_key='${issue}' and head_sha='${head}'`
      )) !== "1"
    ) {
      if (Date.now() >= deadline)
        throw new Error(`${issue}: pull-request head event did not settle`);
      await Bun.sleep(50);
    }
    publishedHeads.add(key);
  }
  async function outcome(
    issue: string,
    id: string,
    head: string,
    want: string,
    expected?: Expected
  ): Promise<void> {
    await headFor(issue, head);
    const body = checksSchema.parse(
      await proof.asSession("GET", `/api/v1/issues/${issue}/results?at=${head}`)
    );
    const check = body.checks.find((row) => row.block_id === id);
    if (!check?.ci) throw new Error(`${id}: no derived CI answer`);
    equalEvidence(`${id} state`, check.ci.state, want);
    equalEvidence(`${id} head`, check.ci.commit, head);
    equalEvidence(`${id} pass stands`, check.pass_stands.answer === "yes", want === "pass");
    const printed = await proof.resultsCommand(issue, head);
    const verdictLine = printed.split("\n").find((line) => line.startsWith(`- ${id} (`));
    const verdict = want === "no_result" ? "no result" : want;
    if (
      !printed.includes(head) ||
      !printed.includes(check.ci.target ?? "") ||
      !verdictLine?.includes(`): ${verdict}${want === "no_result" ? ":" : " at "}`)
    )
      throw new Error(
        `${id}: real dispatch results omitted its head, target or ${want}: ${printed}`
      );
    if (expected?.test) equalEvidence(`${id} exact case`, check.ci.test, expected.test);
    if (want === "pass") {
      if (expected?.execution)
        equalEvidence(`${id} execution`, check.ci.execution, [expected.execution]);
      if (expected?.base)
        equalEvidence(`${id} immediate base`, check.ci.selection_base, expected.base);
      if (expected?.terminal)
        equalEvidence(`${id} terminal source`, check.ci.source_commit, expected.terminal);
      if (expected?.configuration && !printed.includes(`configuration ${expected.configuration}`))
        throw new Error(`${id}: CLI omitted exact configuration`);
    }
    console.log(`   ${id}: ${want} at ${head}; ${check.ci.detail}`);
  }
  return { headFor, outcome };
}

/** Writes the semantic Bazel invocations and selection snapshots, numbered from one counter so
 *  each gets its own directory and tested tree, and invokes the action with each snapshot as its
 *  relay sends it: ci.yaml's selection-report job, with the changes job of the same run and
 *  attempt as the snapshot's producer. */
function semanticInputs(
  root: string,
  work: string,
  actionRun: ActionRun
): Pick<TargetRig, "bundle" | "selection" | "relay"> {
  let bundleNumber = 0;
  function bundle(
    label: string,
    { status = "PASSED", execution = "executed", flags = "", external = false }: BundleOptions = {}
  ): string {
    const path = join(work, `semantic-invocation-${++bundleNumber}`);
    mkdirSync(path);
    // Deliberate semantic inputs, not claimed to be captured cache/runner behavior.
    const id = {
      label,
      configuration: { id: "opaque-checksum-not-a-config-name" },
      run: 1,
      shard: 1,
      attempt: 1,
    };
    writeFileSync(
      join(path, "bep.json"),
      [
        {
          id: { targetConfigured: { label } },
          configured: { targetKind: "sh_test rule", tag: external ? ["external"] : [] },
        },
        {
          id: { testResult: id },
          testResult: {
            status,
            cachedLocally: execution === "reused-local",
            executionInfo: { cachedRemotely: execution === "reused-remote" },
          },
        },
        {
          id: { testSummary: { label, configuration: id.configuration } },
          testSummary: { overallStatus: status, runCount: 1, shardCount: 1, totalRunCount: 1 },
        },
      ]
        .map((row) => `${JSON.stringify(row)}\n`)
        .join("")
    );
    // The same declared-flags reader the Bazel wrapper/selector uses; names never come from the
    // opaque checksum, unit, check-run display name, directory, leg or shard.
    execFileSync(
      "bash",
      [
        join(root, ".github/scripts/bazel-target-capture.sh"),
        path,
        ...flags.split(/\s+/).filter(Boolean),
      ],
      {
        cwd: root,
        env: { PATH: process.env.PATH, PYTHONDONTWRITEBYTECODE: "1" },
        encoding: "utf8",
      }
    );
    return path;
  }
  async function selection(
    label: string,
    head: string,
    atBase: string,
    {
      configuration = "",
      selected = false,
      external = false,
      relay: fault = (relay) => relay,
      words,
      refused,
    }: SelectionOptions = {}
  ): Promise<ActionResult> {
    const path = join(work, `semantic-selection-${++bundleNumber}.json`);
    const tree = (86420000 + bundleNumber).toString(16).padStart(40, "0");
    const relay = fault(relayOf(bundleNumber));
    const snapshot = {
      commit: head,
      tested_tree: tree,
      base: atBase,
      configuration,
      universe: [{ label, tags: external ? ["external"] : [] }],
      reached: selected ? [label] : [],
      not_selected: selected ? [] : [label],
      producer: producerWords(words?.(relay) ?? relay.producer),
    };
    writeFileSync(path, JSON.stringify([snapshot]));
    return actionRun({ selection: path, relay, head, tree, base: atBase, refused });
  }
  return { bundle, selection, relay: () => relayOf(++bundleNumber) };
}
