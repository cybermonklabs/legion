def classify_go_events(events):
  foreach events as $event ({marked: {}, missing_helper: false};
    .missing_helper = false |
    if ($event | type) != "object" or ($event.Package | type) != "string" or ($event.Test | type) != "string" then .
    elif $event.Action == "attr" and $event.Key == "legion.not_run" and $event.Value == "image-helper-absent" then
      .marked[$event.Package][$event.Test] = true
    elif $event.Action == "skip" then
      .missing_helper = (.marked[$event.Package][$event.Test] == true) |
      del(.marked[$event.Package][$event.Test])
    elif (["run", "pass", "fail"] | index($event.Action)) != null then
      del(.marked[$event.Package][$event.Test])
    else . end;
    {event: $event, missing_helper}
  );
