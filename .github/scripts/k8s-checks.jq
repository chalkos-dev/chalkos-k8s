# The nightly workflow forwards its schedule or manual dispatch event.
# Labels select exported names only. nightlyOnly applies to the e2e group.
def pick($group; $attr; $excluded):
  .[$attr] as $names |
  if ($names | type) != "array" or ($names | length) == 0 then
    error("no checks exported under " + $attr)
  else
    [$names[] as $name |
      select($event != "pull_request" or
        ($labels | index($group + ":" + $name) != null) or
        (($labels | index($group) != null) and ($excluded | index($name) == null))) |
      $attr + "." + $name]
  end;

if $event == "pull_request" or $event == "schedule" or $event == "workflow_dispatch" then
  pick("e2e"; "e2e"; .nightlyOnly) + pick("vm"; "vmChecks"; [])
else
  error("unexpected Kubernetes check event: " + $event)
end
