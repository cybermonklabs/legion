# Worked asks

## Reading estimate

The mean reading speed for English non-fiction is 238 words a minute.
At that speed, 20 seconds is about 79 words.
Technical text and options need a second look, so the recipe aims at about 60 visible words.
This estimate does not set a word limit.

## A standalone ask

Each price is in dollars, named once in the question.
The label of the option that keeps the current printer says so.
The linked quotes hold the printers, sizes and how each price was found.

```sh
dispatch ask --issue ACME-1 \
  --question 'The trade show opens on Friday. Banners that arrive after Thursday miss it. Each price is in dollars. Which of the [print quotes](dispatch://ACME-1/artifact/print-quotes-md) do we take?' \
  --option 'Express, 900: The banners arrive on Tuesday.' \
  --option 'Standard, 500, our current printer: The banners arrive on Thursday.' \
  --option 'Economy, 200: The banners arrive next week.'
```

## A spec ask block

```md
:::ask{urgency="med"}
The facts the decision rests on, then the question, in one or more paragraphs.

- Label A: The first choice has this consequence.
- Label B: The second choice has this consequence.
:::
```

## A request for an act

The ask states what only the person can do, its effect and how to do it:

“The test account cannot publish reports. Can you enable report publishing for it on the Permissions page in Settings?”
