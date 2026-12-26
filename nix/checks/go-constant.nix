# Returns the string that the Go file gives the constant called name. The checks compare such a
# constant with what an image's modules say in its place. A file that does not define the constant
# exactly once is an error, so that a renamed constant cannot make a check pass.
{ lib }:
file: name:
let
  values = lib.concatMap (
    line:
    let
      value = builtins.match "[[:space:]]*${name}[[:space:]]+= \"([^\"]*)\"" line;
    in
    lib.optionals (value != null) value
  ) (lib.splitString "\n" (builtins.readFile file));
in
if lib.length values == 1 then
  lib.head values
else
  throw "${toString file} defines the string constant ${name} ${toString (lib.length values)} times, not once"
