# Link formats

Read this before you write a link to an item in Dispatch.

```text
dispatch://KEY
dispatch://KEY/spec
dispatch://KEY/spec#b-<block>[@vN]
dispatch://KEY/artifact/<slug>[@vN]
dispatch://KEY/ask/<id>
dispatch://KEY/ask/<id>#b-<part>[@vN]
dispatch://KEY/comment/<id>
dispatch://KEY/comment/<id>#b-<block>[@vN]
dispatch://KEY/message/<id>
dispatch://KEY/message/<id>#b-<block>
dispatch://PROJECT/artifact/<slug>[@vN]
dispatch://PROJECT/artifact/<slug>/ask/<id>
dispatch://PROJECT/artifact/<slug>/comment/<id>#b-<block>[@vN]
```

A bare id or path, or `dispatch://` outside Dispatch, is no link: give the `https://` one.
Write ids whole.
