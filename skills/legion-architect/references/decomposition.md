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

When an issue must wait on a sibling's code in the same repository, set its `blocked_by` list as `skill://dispatch`, "Choosing what to work on", says.
A blocker's close is its Dispatch issue reaching `done`.
In the normal merged workflow, this follows merge and closing checks, including the production check where configured.
That link fits code waits, never a wait on the blocker's deploy alone.
Legion starts the issue once its blockers close.

Where the deployment instructions allow it, a branch stacked on the sibling's unmerged branch takes the place of that link.
Such a branch waits on the sibling's merge, never on its deploy.
For cross-repository code, follow "Across repositories" above.

A wait that only another change's deploy needs, where the deploy workflows of one deployment apply both changes, takes no `blocked_by` link and holds no start, merge or acceptance.
The dependent's work starts at once and merges when its own work is done.

The order comes from a data dependency, the standard Pulumi pattern:

1. The producer's change creates the resource the dependent needs, or adds the output the dependent reads.
   The producer computes an output it adds from the resource's own output properties, such as an instance's machine type.
   Never use a literal or a code marker: Pulumi keeps a new output even when the update that registered it failed.

2. The dependent program reads the value through a stack reference to the producer's stack.
   It reads it with a getter that refuses a missing value, such as `GetStringOutput`.
   It checks that the value is the one it needs.
   Refuse a wrong value only when `ctx.DryRun()`, the SDK's preview test, is false.

The dependent's preview passes before the producer deploys: a missing output is unknown at preview and refused at update.
The dependent's update fails until the producer has deployed, and a later deploy run applies it.
Nothing else holds it.

For a new producer program, code waits keep their rules.

- The deployment creates the new program's empty stack before every dependent pull-request preview those rules permit.
  This includes a preview on a branch stacked on the producer's unmerged code.
  It creates that stack with an authorized identity and the producer's declared secrets provider.
  The dependent's preview identity gets only the reads it needs, and no stack write.

- The dependent declares every resource at the preview, and reads the absent output as unknown.
  It refuses the missing output at the update until the producer applies.
  It never omits a resource from the preview, supplies a fake value, or adds a hold for the deploy.

- Where the deployment did not create that empty stack, the dependent's preview fails on the missing stack.
  Report the missing initialization as a defect of the deploy workflow, as `skill://legion-worker/references/findings.md` says.
  Add no hold for the deploy: the red preview is that defect's symptom, not a hold you add.

Two changes of one program need no stack reference where one update can order them.
The second builds on the first's code by the rules for code.
Pulumi orders the update by its dependencies: an input, or `dependsOn` where no input shows the order.
Where the second needs the first applied in an earlier, successful update, that order belongs to the deploy workflow alone.
Report it as a defect of the deploy workflow, as `skill://legion-worker/references/findings.md` says, and add no hold for the deploy.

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
