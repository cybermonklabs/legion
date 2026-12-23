# What an edit may change

Decide for each sentence whether a test or rule fails on it before you rewrite anything.
Return a passing sentence exactly as written, even when you rewrite its neighbor.
In a failing sentence, change only the span that fails and keep the rest of its words.
When a deleted span holds a fact, keep the fact in plain words.
Before returning, compare each sentence with its source and restore every change no test or rule required.

The usual failure is rewording a passing sentence while fixing its neighbor: swapping a word for a synonym ("sits on" to "is on", "Thank you" to "Thanks"), changing tense or voice ("will stop" to "stops", "signed off by the reviewer" to "the reviewer signs off"), trimming a qualifier ("has room for 45 desks" to "has 45 desks"), or splitting or merging a sentence.
