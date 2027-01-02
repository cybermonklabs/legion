# yq resolves aliases before jq reads the workflow.
def text: type == "null" or type == "string";
def step: type == "object" and (.uses | text) and (.run | text);
def job:
  type == "object" and
  (.steps | type == "null" or (type == "array" and all(.[]; step)));
select(length == 1) | .[0] |
select(type == "object" and (.jobs | type == "object" and all(.[]; job))) |
{jobs}
