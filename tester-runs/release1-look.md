**Release 1 runs in production, and both agreements from before it stand unchanged in the new table.** Production runs 104.0.1 (`4387d391b34d`), which holds the merge of #20481 (`c1d2d269b0fa`). Both servers and both workers run the same image. All database readings are read-only, taken on 2027-01-02 between 11:12:50Z and 11:13:52Z.

| What | Reading |
|---|---|
| The [two saved agreements](dispatch://INFRA-10514/comment/1ab7a5ee-0dea-46d7-9069-508ca3d15b94) in `agreements` | both there, once each, the same in login, question, event, both times, token and session |
| The same two in the view `answer_agreements` | both there, the same in every field |
| Rows of `agreements` | 2 with an answer, 0 with a decision |
| Rows of `decision_keeps` | 0 |
| Agreements made since the migration | 0 |
| Links `kept_by`, read from each person | 15 people, 0 with a link, 0 with a link and no node |
| Links `kept_by` and values `kept_text_sum`, read from each of 10,903 decisions | 0 and 0 |
| Migrations | 20270101183000, 20270101183001 and 20270101183002 applied at 11:03:05Z. The newest is 20270102032640 |
| Triggers that keep the old and the new tables equal | all three there and switched on |
| The key fill | never started, paused, not stopped. 164 of 170 steps are open |
| Its steps for these tables | `agreements` and `decision_keeps` are open and not started. `answer_agreements` was closed by the migration |

Neither agreement has a project or an owner yet. That is expected: the key fill sets them.

**The negative control of `c-old-gone` does not hold as it is written.** It says that after the first release all four old things are there. Production has two of them, the table and the view. It has no link `kept_by` and no value `kept_text_sum`, because nobody has agreed with a decision there. So that half of the check would pass today, before the second release, and cannot fail in production. What does show that the migration deletes links and values is the [run on a test database](dispatch://INFRA-10514/comment/6a7f1f11-ab49-4c58-a00f-2ded0ea5ee60): 4,136 before, 0 after.

**Not shown:**

- **A new agreement in production.** Nobody has made one or taken one back since the release. I made none, because it would speak for a person about a real question.
- **The page or the route where a person sees their own agreements.** `GET /api/v1/me/agreements` answers only a person, not an agent. The decisions of this issue are served as before, and none of them has an agreement.
- **`c-old-gone`.** It can pass only once #22929 runs in production.
