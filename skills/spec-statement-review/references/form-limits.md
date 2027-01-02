# Form limits

The form check reads statements, checks, term definitions and component purposes such as `Purpose of <id>:`.
It checks sentences, words, hard findings (not advice) from ASD-STE100's `ste-lint`, and procedure instructions.
It also checks for links to Dispatch records and names of incidents, pull requests and people.

Report `form-limit` when the form check misses a defect below.
Use the rule the text breaks as the subject: `instructions`, `dispatch-link`, `incident`, `pull-request`, `person` or `language`.

- **Prose outside statements, checks and terms.** Report a link to a Dispatch record or a reference that identifies an incident, a pull request or a person.
  Prose here means a paragraph, a heading, a table or the title of a callout.

- **Procedure instructions.** When a sentence gives more than one instruction, look for these forms the check can miss:

  - A second instruction after a relative clause: `Read each request that Dispatch opens and record its version`.

  - An instruction that starts with a verb the check does not know, such as `Seed` in `Seed the database and run the test`.

  - An instruction whose verb is followed by a word the check does not recognize as the start of an object: `Run tests against the server and record each failure`.
    The check does not recognize the first instruction, so it does not count the second.

- **Non-English text.** Use `language`. The sentence and word counts read English text only.

- **Person's name with a letter such as `é`.** Report the name if the check misses it. The check can match that spelling only if it appears before the `@` in the person's email address.

- **Name next to letters of a script with no spaces.** Report an incident, pull request or person reference attached to letters from a script that does not separate words with spaces, as in `见#12`.
