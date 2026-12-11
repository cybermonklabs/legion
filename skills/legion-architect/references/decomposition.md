# Decomposing a tree

Read this before you read a child's handoff, create or adopt children, review a child's spec, split work across repositories, record a wait on other work, or attach architecture components.

## Reading the tree

Read your own issue (`read_record`), its criteria, its children and their handoffs:
`dispatch handoff-read --issue <child> --phase <plan|implement|test|review>`, with `--version <n>` for an earlier one.

## Adopting children

Release a child a person created at once and as it is: `legion({ op: "release_children", issues: ["ACME-41", "ACME-42"] })`.
The answer names `released`, `started` and `held`, each held child with what it waits on.
A child in `released` alone starts with no step of yours, once its design gate opens or a rank decision covering it finds a free slot.
A refused release is answered as `skill://legion-architect/references/release-refusals.md` says.

## Creating children

Read `skill://legion-architect/references/creating-children.md` before you create a child issue.

## Reviewing a child's spec

No person reads a child's spec: review every version of it and of its Verification document, whoever wrote it, before the child's work goes on with that version.

1. Read the child's spec and its Verification document, at the versions you review, against your own spec (a root's at its approved version, a child's at the version its parent approved).
   Refuse gaps that break the rule in `skill://legion-worker/references/results.md#what-a-result-is`.
   Report first if the text omits why data cannot be recovered.
   Ask whether the version serves each requirement of your spec that it names, narrows or contradicts any, adds scope your spec does not ask for, and whether each fact it states holds in the code, the docs or a read-only command.
   Use a reader (`plan-reviewer`, `plan-gap-analyst`) where the reading needs one.

2. Approve or request changes, with a reason either way.

3. Post one `dispatch comment` on the child, its first line exactly this (`<verdict>` is `approved` or `changes requested`), its second line `Verification document v<m>`;
   then tell the child's architect with `envoy_publish`:

   ```text
   Spec review of version <n> of the spec of the child issue that <what it delivers> (dispatch://<child key>), by the architect of the parent issue that <what it delivers> (dispatch://<parent key>): <verdict>
   ```

As the child's architect: tell the architect above you of each new version, naming each document and its version;
tell your workers of it only after its approving comment; answer `changes requested` with a new version.
A decision only a person can make goes to the architect above you, never into your spec.

## Across repositories

An issue may have as many pull requests as its work needs, and a fix in another repository can be one of them, linked on the issue (`dispatch issue-update --issue <KEY> --external-link <url>`).
The issue's work ends when none of its pull requests is open.
Plan the number and size of an issue's pull requests to ship as fast as the repository allows.
Release a child that builds on another repository's change only after that pull request merges, never by `--blocked-by`, which starts it at the blocker's close, and name the merged commit in its task (`gh api repos/<owner>/<repo>/pulls/<n> --jq .merge_commit_sha`);
for a repository that pins the other one by commit (a lock file or dependency pin), the pin is that merged commit.
Your `gh` reads every repository your App is installed on (`-R owner/repo`).

## Recording a wait on other work

Link a wait on a sibling's code in the same repository by `blocked_by` as `skill://dispatch`, "Choosing what to work on", says, or, where deployment instructions allow, stack on its unmerged branch.
A blocker closes when its Dispatch issue is `done`, normally after merge and closing checks, with the production check if configured; Legion then starts the issue.
Cross-repository code follows "Across repositories" above.

A wait only another change's deploy needs, where one deployment's deploy workflows apply both, takes no `blocked_by` link or start, merge or acceptance hold: the dependent starts at once and merges when its work is done.
Other deploys keep their routes; a data dependency within the existing credential authority boundary orders these.
Keep a reviewed scoped provider or secret-store read: real preview, missing-value handling, secret marking, one mechanism in preview and update, only existing credential-preview skips.
No publication stack or broader producer-state or key access replaces it; future or unlisted reads keep the boundary, and a common store or plain output grants nothing.
An ordering read checks the actual resource property, not a literal or code marker: while stale, preview still reads it and only update refuses it until the producer applies, with no fake value or missing-resource fallback.

A separately reviewed stack reference within that boundary is permitted across programs, never required, with a required getter such as `GetStringOutput`: an absent output is unknown at preview and refused at update.
The producer exports the actual property: outputs can change even when an update fails.
For a new producer, code waits keep their rules; the deployment initializes its empty stack, as an authorized identity with the declared secrets provider, before each dependent preview they permit, stacked work included.
That preview has only reviewed reads, no stack write, every resource declared and no fake value.
Report missing initialization as a deploy-workflow defect, as `skill://legion-worker/references/findings.md` says, adding no hold: the red preview is its symptom.

A real scoped read whose preview fails on an absent resource keeps the read and failure, with no unknown value, read skip, omitted resource, broader access, CI waiver, deploy-only link, park, scheduled wait, merge or acceptance hold, or defect-closure gate.
Record and investigate the actual program or workflow defect by that route; if the producer's deploy turns preview green, ordinary CI and merge rules may merge the dependent, proving no preview independence.
The defect stays open until an authorized repair passes the real preview with the resource still absent.
Research the concrete path before escalating a concrete design, scope, authority or check choice; a hypothetical supplies none.

Two changes of one program need no read where one update orders them: the second builds on the first's code by the code rules; Pulumi orders by an input, else `dependsOn`.
If the second needs the first applied in an earlier, successful update, report it as a deploy-workflow defect by that route, with no hold.
A reported defect's fix is its own delivery; ordinary CI, not the fix, decides the dependent's merge, and the dependent's acceptance does not wait on it.

## A root with no code of its own

When every change lands through children, the root's implementer opens its pull request on an empty commit.
Plan no code for the root, and create no child only to give it a commit.

## Architecture components

A project's components are the `.dispatch/architecture/` files Dispatch imports from its source repositories (`skill://dispatch`).

- They exist: attach the root before you decompose, so every child inherits them:
  `dispatch issue-update --issue <root> --components-json '{"mode":"explicit","ids":[…]}'`.

- They do not: the root's first pull request writes `.dispatch/architecture/<id>.md` for each planned component (front matter `title`, `parent`, `depends_on`, `external`;
  no `paths`) in the repository that holds it, with an id no other source uses.
  Leave the root on `inherit` until it merges (an earlier attach answers `400 COMPONENTS_INPUT`), then run `dispatch architecture-sync --project <KEY>` and attach.

- Give a child its own `--components-json` only for a narrower set, and `{"mode":"none","reason":"…"}` when it changes no code a component describes.
