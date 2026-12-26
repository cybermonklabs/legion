Full [text][full], collapsed [collapsed][], and shortcut [shortcut].

Image ![alt text][pic].

Titles: [double][t-double], [single][t-single], and [parens][t-parens].

Duplicate: [first wins][dup].

Case and whitespace: [folded][My   Label].

Unicode: [café][café] and [sharp s][STRASSE].

Unresolved: [stays text][missing] and [also missing].

After use: [defined later][later].

Image in link: [![badge][pic]][full].

Escaped definition:

\[a]: https://example.com/escaped

Fenced code:

```markdown
[code]: https://example.com/in-code
```

- List item holding a definition.

  [in-list]: https://example.com/list

  Uses [list link][in-list].

> Quote holding a definition.
>
> [in-quote]: https://example.com/quote
>
> Uses [quote link][in-quote].

:::callout{#c1 kind="note" title="Note"}
Callout holding a definition.

[in-callout]: https://example.com/callout

Uses [callout link][in-callout].
:::

Footnote reference[^1] and [footnote link][in-fn].

[^1]: Footnote holding a definition.

    [in-fn]: https://example.com/footnote

[full]: https://example.com/full
[collapsed]: https://example.com/collapsed
[shortcut]: https://example.com/shortcut
[pic]: https://example.com/pic.png "Picture"
[t-double]: https://example.com/d "double title"
[t-single]: https://example.com/s 'single title'
[t-parens]: https://example.com/p (paren title)
[dup]: https://example.com/first
[dup]: https://example.com/second
[my label]: https://example.com/folded
[CAFÉ]: https://example.com/cafe
[straẞe]: https://example.com/sharp-s
[unused]: https://example.com/unused
[later]: https://example.com/later
