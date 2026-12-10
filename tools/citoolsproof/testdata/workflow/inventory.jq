# Input: conftest parse --parser yaml .github/ci-tools.yaml.
# $consumers is the pin-free actual caller mapping beside this file.
# Unknown rows remain unplaced and DecodeInventory refuses them.
def machines($name; $entry):
  if $entry.machines == "named"
  then [if ($name | endswith("-aarch64")) then "aarch64" else "x86_64" end]
  else $entry.machines
  end;

($consumers[0].consumers | map({key: .entry, value: .}) | from_entries) as $by
| {
    _comment: "Derived from the canonical manifest and actual consumer mappings with conftest parse and jq. No copied pins or root mise lock.",
    rows: (
      [ .tools[]
        | . as $row
        | ($by[$row.name | sub("-aarch64$"; "")] // {machines: "named", callers: []}) as $entry
        | {
            row: $row.name,
            architectures: machines($row.name; $entry),
            sources: [$row.primary_source, $row.second_source],
            callers: (if ($row.name | endswith("-aarch64")) then ($entry.arm_callers // $entry.callers) else $entry.callers end),
            primary_url: ($row.primary // ""),
            declined: false
          }
      ]
      + [ (.no_second_source // [])[]
          | . as $declined
          | ($declined.url | split("/") | last | split("-")[0] | split("_")[0]) as $name
          | ($by["no_second_source:" + $name] // {machines: [], callers: []}) as $entry
          | {
              row: ("no_second_source:" + $name),
              architectures: $entry.machines,
              sources: ["github-release"],
              callers: $entry.callers,
              primary_url: $declined.url,
              declined: true
            }
        ]
    )
  }
