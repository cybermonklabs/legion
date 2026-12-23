# Form limits

Report `form-limit` for a break in one of these forms that the form check passes.
Use the rule the text breaks as the subject: `instructions`, `dispatch-link`, `incident`, `pull-request`, `person` or `language`.

- **Prose outside statements, checks and terms.** Report a link to a Dispatch record or the name of an incident, a pull request or a person.
  Prose here means a paragraph, a heading, a table or the title of a callout.

- **Procedure instructions.** Check sentences with two instructions for these forms:

  - A second instruction after a relative clause: `Read each request that Dispatch opens and record its version`.

  - A second instruction with a verb the check does not know: `Seed the database and run the test`.

  - A verb before a word that starts no object for the check: `Run tests against the server and record each failure`.
    The check reads no instruction in that sentence, so it does not count the second one.

- **Non-English text.** Use `language`; the sentence and word counts read English text only.

- **Person's name with a letter such as `é`.** The check finds such a name only in the Unicode form of the person's email.

- **Name next to letters of a script with no spaces.** Report the name of an incident, pull request or person in this form, as in `见#12`.
