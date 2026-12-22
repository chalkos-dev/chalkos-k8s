# The validator bgp-peers. It reads the node's Peer, Speaker and Network documents, by kind.
#
# bird binds each session of a Peer to one of the Peer's interfaces, and announces the addresses of
# the Speaker's interfaces. Neither works on an interface that networkd leaves down, so the
# validator refuses an interface without a Network document. It compares the names as written. A
# glob such as fabric* in a Network may or may not match an interface, so it does not count.
#
# The validator also refuses Peer documents without a Speaker, which has bird's AS number and router
# ID.

# Turns a value into a stream. A section or key of a networkd document is one value or a list.
def each: if type == "array" then .[] else . end;

# The names in the [Match] sections of the Network documents. One string may contain several,
# separated by spaces.
[ .documents.Network[] | .spec.match? // [] | each | .name? // [] | each
  | strings | splits(" +") | select(. != "") ] as $names

# Refuses each interface of a list that has no Network document. $path is the field path of the
# list.
| def unconfigured($document; $path; $why):
    to_entries[] | select(.value as $name | $names | index([$name]) | not)
    | { kind: $document.kind, name: $document.metadata.name, path: "\($path)[\(.key)]",
        message: "\(.value) has no Network document; \($why)" };

{ refusals: [
    ( .documents.Peer[] | . as $peer | .spec.interfaces
      | unconfigured($peer; "spec.interfaces"; "bird binds the session to an interface the node configures") ),
    ( .documents.Speaker[] | . as $speaker | .spec.export.interfaces
      | unconfigured($speaker; "spec.export.interfaces"; "bird announces the addresses of an interface the node configures") ),
    ( select(.documents.Peer != [] and .documents.Speaker == [])
      | { kind: "Peer", name: .documents.Peer[0].metadata.name, path: "metadata.name",
          message: "a node with Peer documents needs a Speaker document, which gives bird its AS number and router ID" } )
  ] }
