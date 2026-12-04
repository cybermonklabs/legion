# Writer spellings

A title holding a line feed: [x](https://u.test "a
b")

A title holding a blank line: [x](https://u.test "a
&#10;b")

A title holding two blank lines: [x](https://u.test "a
&#10;
b")

A title opening a line with a heading: [x](https://u.test "a
\# b")

A title opening a line with a list item: [x](https://u.test "a
\- b")

A title opening a line with an ordered item: [x](https://u.test "a
1\. b")

A title opening a line with a later ordered item: [x](https://u.test "a
2. b")

A title opening a line with a quote: [x](https://u.test "a
\> b")

A title opening a line with a fence: [x](https://u.test "a
\~~~ b")

A title opening a line with spaces: [x](https://u.test "a&#10;  b")

A title holding a quote and a blank line: [x](https://u.test 'a"
&#10;b')

A title holding a carriage return: [x](https://u.test "a&#13;b")

A title holding spaces before a line feed: [x](https://u.test "a  
b")

An image's title holding a blank line: ![x](i.png "a
&#10;b")

### An ATX heading [x](https://u.test "a&#10;&#10;b")

[A setext heading](https://u.test "a
b")
===

h\
[x](https://u.test "a
\# b")
---

| Title | Cell |
| --- | --- |
| A shape [x](https://u.test "a&#10;&#10;b") | after |

- A shape [x](https://u.test "a
&#10;b")

> A shape [x](https://u.test "a
&#10;b")

A code span `c
d` and `c
    ~~~
d`.

`c
d`
===

h\
`c
d`
---

A language `c++` and the fences below.

```c++
int a;
```

~~~a`b
x
~~~

```~note
x
```
