def is_sequence:
  if type == "number" then . >= 0 and . == floor else false end;

def before_sequence($issue):
  if type != "array" or length == 0 then null
  elif all(.[]; if type == "object" then (.seq | is_sequence) and .issue_key == $issue else false end) then
    [.[].seq] | max
  else null end;

def outcome_matches($issue; $case; $check; $after):
  if type != "object" then false
  else
    .type == "message.created" and .issue_key == $issue and
    (.seq | is_sequence and . > $after) and
    (.payload | if type == "object" then .body else null end |
      if type != "string" then false
      else ascii_downcase |
        if $case == "required-check" then
          contains("back to") and contains($check | ascii_downcase) and contains("forward-stage-health")
        elif $case == "review-wait" then contains("review") and contains("wait")
        else contains("next change") and contains("forward-stage-health") end
      end)
  end;

def valid_step_list:
  if type == "array" then
    all(.[]; if type == "object" then (.kind | type == "string") else false end)
  else false end;

def steps_match($issue; $case):
  if type != "object" then false
  elif .issue != $issue or (.tasks | type != "array") then false
  elif all(.tasks[]; if type == "object" then (.steps | valid_step_list) else false end) then
    [.tasks[].steps[]] as $steps |
    if $case == "review-wait" then
      ($steps | any(.[]; .kind == "merge")) and
      ($steps | map(select(.kind == "merge" and (.result == "passed" or .returned_to != null))) | length) == 0
    elif $case == "required-check" then
      ($steps | map(select(.kind == "merge" and .result == "failed" and .returned_to != null)) | length) == 1
    else
      (if $case == "retro" then "retro" else "merge" end) as $kind |
      ($steps | map(select(.kind == $kind and .result == "passed")) | length) == 1 and
      ($steps | map(select((.kind == "retro" or .kind == "merge") and .returned_to != null)) | length) == 0
    end
  else false end;
