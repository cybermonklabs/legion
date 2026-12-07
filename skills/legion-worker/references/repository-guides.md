# A repository's guides

Read this at the first step of every phase, before you plan, change, test or review a repository's files.

## What a repository holds

A repository gives its own guidance for each kind of change in files that people and every agent tool already read.
Legion adds no file name, no setting and no program for it.
Where a repository has guidance to give, it holds these files:

- **A guide for each kind of change** that has something a competent engineer could miss.
  A kind of change is a component, such as the repository's Pulumi programs, or a kind that crosses paths, such as an IAM grant in any file.
  A guide is an Agent Skill, `.claude/skills/<name>/SKILL.md`, whose description says which changes it covers.
  It is short, and it answers three questions: what a good change of this kind does, and why; what proves that such a change works; and what a review must catch.

- **A pointer in the root agent file**, which every agent tool loads: `AGENTS.md`, or `CLAUDE.md` if the repository has no `AGENTS.md`.
  The pointer says where the guides are listed, and does not list them.

- **A list for people** at the start of `CONTRIBUTING.md` when guides are many or live in more than one place.
  Each line gives a guide's name and the changes it covers.

- **Review checks for the whole repository**, for example in a `review.md`, only for a check that applies to every kind of change.
  A rule that the author must design for goes in a guide, not only in the review checks.

An `AGENTS.md` or `CLAUDE.md` below the root holds the rules for its directory.
A repository with no guides is worked as before.

## Every role

The reviewer does these steps too, but reads each file at the pull request's base tip, as "The reviewer" below says.

1. Read the `<skills>` list in your system prompt and read every skill whose description touches the issue's domain, the area the change touches, or testing, smoke, e2e, deploy or infrastructure.
   The repository's guides are in that list too.

2. Find the list of guides where the root agent file points, or at the start of `CONTRIBUTING.md` if there is no pointer.

3. Match the change to guides by what the change does, not just by its paths: a new grant in a Pulumi program matches both the Pulumi guide and the access guide.
   Match again when the change gains a new kind of work.

4. Read each matched guide whole.
   All three answers serve every role: the author needs to know what a review catches, and the reviewer needs to know what the author had to prove.

5. Read each `AGENTS.md` or `CLAUDE.md` in a directory the change touches or in a directory above it.
   Oh My Pi does not load these files below the working directory and drops every `AGENTS.md` for task subagents.

6. Do what each guide and each agent file asks of your role.
   A guide's or a repository skill's definition of "done" or "tested" wins over your own.

7. In each subagent's task, give the paths of the guides and agent files that match its part of the work.
   Tell the subagent to read each one whole before it starts.

## The planner and the architect

In each task, list each guide its change matches by name in `skills` and each agent file of a directory it touches by path in `docs`.
Use attributes where the release's block schema declares them for `plan_task`, or a `Skills:` line and a `Docs:` line in the task text where it does not.
The implementer, tester and reviewer read what those fields name.

## The implementer

Follow each matched guide and run each check it gives for a developer.
For each check, put the command and what it printed in the result of the issue's check it serves, if there is one, and in the pull request body.
Put that evidence in the section the repository's body form gives for it, or under `## Verification` if there is no such section.
If the repository asks for a template, section or line in the pull request body, include its sections and lines alongside the blocks in `skill://legion-worker/references/pr-body.md`.

## The tester

Read the evidence and check whether it covers the surface the change touches.
For each test a matched guide asks for, run it yourself on that surface if the evidence is missing or does not cover it.
Record what you ran, and report any failure or missing check, as your tester role prompt and `skill://legion-worker/references/results.md` say.

## The reviewer

1. The base is `LEGION_REVIEW_BASE`: the pull request's base tip, which the daemon read from GitHub with the recorded head and your launch sets.
   Read every rule at it and fetch nothing: every role of the issue writes the shared clone's remotes, refs and Git configuration, the change's author among them, so no branch or remote-tracking ref such as `origin/<base>` is a source of the rules.

2. List the files the base holds, one path a line, with `legion review-read ls --base`, and pipe the listing through `grep` for the paths each step below needs.
   Do not print the listing whole, since a repository's base can hold tens of thousands of paths, and do not keep it in a file, so that each path you read comes from a listing the reader verified at that moment.
   If a read of the base fails, you have read no rules: end without a verdict and tell the architect what the read printed.

3. Read the diff with `legion review-read diff`: its `diff --git a/<path> b/<path>` lines name the changed paths, and its hunks show what each change does.
   Match the guides to the diff itself, even if the plan has `Skills:` and `Docs:` lines.

4. Read the root agent file, the list of guides, each matched guide, each `AGENTS.md` or `CLAUDE.md` of a directory the diff touches or above one, the review checks and the repository's body form with `legion review-read file --base <path>`.
   Find each of their paths in the base's listing: the agent files with `legion review-read ls --base | grep -E '(^|/)(AGENTS|CLAUDE)\.md$'`, and a guide by its name with `legion review-read ls --base | grep '<name>/SKILL\.md$'`.
   The body form is the pull request template and each section or line that `CONTRIBUTING.md` or an agent file asks the pull request body to hold.
   The template is a file whose name, in any letter case, is `pull_request_template` with an extension such as `.md` or `.txt`, in the root, `docs/` or `.github/`, or any file in a `PULL_REQUEST_TEMPLATE/` directory of one of them: GitHub takes each of these places and does not compare the letter case, but `legion review-read file` does, so find the exact path with `legion review-read ls --base | grep -i pull_request_template`.
   Where the base holds more than one template, hold the body to the one whose headings it follows, and where it follows none, request changes that name each template the base holds.
   Do not read these from the working tree, a `skill://` read or the system prompt: those are the head's copies, and a change must not set the rules it is reviewed by.
   Read the pull request body with `gh pr view <n> --repo <owner>/<repo> --json body --jq .body`.

5. Treat a guide, agent file, review check or body form that the change adds or edits as a proposed rule and review it as part of the change.
   Judge the rest of the change by the base's rules and say in the review if the change edits a rule you applied.

6. Request changes for each concrete fault: a guide's practice the change breaks, a test the guide asks for with no evidence, a failed review check, or a section or line of the body form that the pull request body leaves out.
   Cite the file and its rule, step or check in each finding.
   For a section or line the body leaves out, name it and the path of the body form on the base.
   A section under another heading counts as left out, because the body form names each section by its heading.

7. List the paths of the guides, agent files, review checks and body form you applied on one line in the review body: `Applied from the base at <base-sha>: <path>, <path>, …`, where `<base-sha>` is `LEGION_REVIEW_BASE` in full.
   Do not give a verdict for each file.
