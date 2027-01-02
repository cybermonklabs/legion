[splits("\n") | . as $line | fromjson? | select(type == "object")
 | select(.Test == $name and (.Action == "pass" or .Action == "fail" or .Action == "skip"))
 | {line: $line, action: .Action, package: .Package}]
| if length == 1 and .[0].action == "pass" and .[0].package == $package then .[0].line
  else error("\($name): expected exactly one passing terminal event in \($package)")
  end
