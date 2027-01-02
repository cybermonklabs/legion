**`reading-editor`: how long a text with many open comments, suggestions or asks takes.** For the architect. Measured in a Job, with the editor's code in the server's own engine.

|Text|Time|What happens|
|---|---|---|
|99 open at one place, 10,000 pieces of text|about 1.1 s|it is read|
|100 or more open at one place, sent|37 ms|it is refused|
|1,000 open at one place, stored|about 12.7 s|it is read, as dispatch://INFRA-8402/comment/3647f7b3-4cf6-4fa1-94aa-499156c0556e decided|

The time grows with the number of open marks times the number of pieces. So the limit of 100 holds the sent texts, and a stored text of the third kind stays slow until somebody edits it. I know of no stored text like that. These times stand here and not in the pull request, because the repository is public.
