# The kinds of k8s.chalkos.dev:
#
# - Node: the node's type, labels and taints,
# - Cluster: the cluster's endpoint, ranges and component flags,
# - Addon: manifests to apply,
# - Flannel: flannel's settings, only with flannel as the CNI.
#
# Some settings are fixed once the node holds Kubernetes materials. Their rules read the core's fact
# materials, which is null until a delivery brings them. A control plane has the private key of the
# cluster's CA, ca; a worker has only its certificate.
{
  chalkosLib,
  config,
  k8sTypes,
  lib,
  ...
}:
let
  inherit (lib) mkOption types;
  inherit (chalkosLib) cel;
  inherit (k8sTypes) group;
  flannel = config.chalkos.k8s.cni.provider == "flannel";
  inherit (chalkosLib.internal.kindTypes) versionedImageReference;
  inherit (chalkosLib.types)
    address
    prefix
    imageReference
    embeddedObject
    ;
  # A container image, which containerd pulls exactly as written. A Kubernetes component's tag must
  # contain its version, because the image's checker compares it with the kubelet's.
  image =
    {
      what,
      versioned ? false,
      example,
      note ? "",
    }:
    mkOption {
      type = if versioned then versionedImageReference else imageReference;
      inherit example;
      description =
        "Image of ${what}. containerd pulls it as written: a registry, a repository and a tag, a digest or both. Written as repository:tag@sha256:<digest>, it is pulled by its digest."
        + lib.optionalString versioned " Its tag is its Kubernetes version, v<major>.<minor>.<patch> with an optional suffix such as -rc.1, which the image's checker compares with the kubelet's and the other components' by Kubernetes's version skew policy."
        + note;
    };
  # An option with one value per address family.
  perFamily =
    {
      type,
      description,
      ipv4,
      ipv6,
      fixed ? null,
    }:
    {
      ipv4 = chalkosLib.mkOption {
        inherit type description fixed;
        default = ipv4;
      };
      ipv6 = chalkosLib.mkOption {
        inherit type description fixed;
        default = ipv6;
      };
    };
  flags =
    component: note:
    mkOption {
      type = types.attrsOf types.str;
      default = { };
      description = "Extra flags of ${component}, named without the leading dashes with letters, digits, `_`, `.` and `-`, starting with a letter or digit; they override chalkos-k8s's own, except the flags chalkos-k8s protects, which are refused.${note}";
    };
  taint = types.submodule {
    options = {
      key = mkOption {
        type = types.nonEmptyStr;
        description = "Taint key.";
      };
      value = mkOption {
        type = types.nullOr types.str;
        default = null;
        description = "Taint value; null for a taint without a value.";
      };
      effect = mkOption {
        type = types.enum [
          "NoSchedule"
          "PreferNoSchedule"
          "NoExecute"
        ];
        description = "Effect of the taint on pods that do not tolerate it.";
      };
    };
  };
  # The Kubernetes materials a node holds after it bootstrapped or joined a cluster. While it holds
  # them, the fields marked fixed = "node" cannot change.
  materialsState = {
    fact = "materials";
    description = "the node holds Kubernetes materials";
    remedy = "reinstall the node into a new cluster";
  };
  # The end of the message when a per-family setting is fixed. It uses the same words as the rules
  # generated from materialsState.
  fixedTail = "they are fixed once ${materialsState.description}, so keep them, or ${materialsState.remedy}";
  # The node type the held materials are for: only a control plane has the key of the cluster's CA.
  # Use it only where the node holds the CA's material.
  heldType = ''(facts.materials.materials.ca.key ? "controlplane" : "worker")'';
  # Whether the node holds the cluster's CA among its materials.
  holdsCA = "(facts.materials != null && has(facts.materials.materials.ca))";
  # A rule for a setting that cannot change once the node holds Kubernetes materials, because the
  # kubelet applies it only when it registers the node. This includes the control-plane taint. Later
  # changes would never reach the Node object. A node with materials has either registered or will
  # do so with its current config.
  #
  # The message says that the config changes `what` and suggests `instead`.
  registered =
    {
      description,
      what,
      instead,
    }:
    {
      inherit description;
      rule = "facts.materials == null || self == oldSelf";
      message = "the config changes ${what}; the value applies when the node registers with the cluster, so changing it on a running node changes nothing; ${instead}, or reinstall the node";
    };
  # The documents of a Kubernetes kind in the delivered config, by name.
  delivered = kind: cel.documents "config" "${group.group}/${group.version}" kind;
  # Evaluates expr with was bound to the running Cluster spec and gets to the delivered one.
  bindSpecs =
    expr:
    "cel.bind(was, oldDocuments.map(o, oldDocuments[o].spec)[0], cel.bind(gets, documents.map(n, documents[n].spec)[0], ${expr}))";
  # A rule that fixes the Cluster's per-family setting `field` once the node holds Kubernetes
  # materials. The cluster's certificates, etcd and the ranges its control plane allocated depend on
  # it.
  #
  # `value s f` is the setting in spec s for family f. It is compared with == and shown with
  # string(). The rule compares the node's one Cluster document with the running one even if its
  # name changed, and only for families both have. The ipFamilies rule covers a change of the
  # families.
  fixedRule =
    {
      description,
      field,
      value,
    }:
    {
      inherit description;
      rule = "facts.materials == null || size(oldDocuments) == 0 || size(documents) == 0 || ${bindSpecs "was.ipFamilies.filter(f, f in gets.ipFamilies).all(f, ${value "was" "f"} == ${value "gets" "f"})"}";
      messageExpression = bindSpecs ''
        cel.bind(families, was.ipFamilies.filter(f, f in gets.ipFamilies),
          "the config changes the cluster's ${field} from "
          + families.map(f, f + " " + string(${value "was" "f"})).join(", ") + " to "
          + families.map(f, f + " " + string(${value "gets" "f"})).join(", ") + "; ${fixedTail}")
      '';
    };
  # The address of the cluster DNS: dnsIPs if set, otherwise the 10th address of the service range.
  dnsIP =
    s: f: "(${s}.dnsIPs[${f}] != null ? ip(${s}.dnsIPs[${f}]) : cidr(${s}.serviceCIDRs[${f}]).ip(10))";
in
{
  config = {
    chalkos.kinds = {
      Node = group // {
        description = "The node's part in the Kubernetes cluster: its type, the provider ID, labels and taints it registers with, its address, the interface of the VIP and its kubelet's flags.";
        # Changing the type needs a reinstall. The materials' certificates are for the node's type,
        # and a control plane keeps its etcd data. Delivering materials of the other type together
        # with the new config would not change either.
        rules = [
          {
            description = "The node keeps the type its Kubernetes materials are for.";
            rule = "!${holdsCA} || documents.all(n, documents[n].spec.type == ${heldType})";
            messageExpression = ''
              cel.bind(type, documents.map(n, documents[n].spec.type)[0],
                "the config changes the node's type from \"" + ${heldType} + "\" to \"" + type
                + "\"; a node keeps its type once it holds Kubernetes materials, so keep it, or reinstall the node as a " + type)
            '';
          }
        ];
        spec = {
          type = mkOption {
            type = types.enum [
              "controlplane"
              "worker"
            ];
            description = "Type of the node in the cluster; it is fixed once the node holds Kubernetes materials.";
          };
          providerID = chalkosLib.mkOption {
            type = types.nullOr types.nonEmptyStr;
            default = null;
            description = "Provider ID the node registers with, such as kubevirt://w1, which the kubelet sets as the Node object's spec.providerID; null registers the node without one. It holds no whitespace, quotes, control characters or backslashes, as it is one of the kubelet's arguments. It is fixed once the node holds Kubernetes materials.";
            rules = [
              (registered {
                description = "The node keeps its provider ID once it holds Kubernetes materials.";
                what = "the node's provider ID";
                instead = "keep the provider ID it registered with";
              })
            ];
          };
          labels = chalkosLib.mkOption {
            type = types.attrsOf types.str;
            default = { };
            description = "Kubernetes labels the node registers with; they are fixed once the node holds Kubernetes materials.";
            rules = [
              (registered {
                description = "The node keeps its labels once it holds Kubernetes materials.";
                what = "the node's labels";
                instead = "change the Node object with kubectl label instead";
              })
            ];
          };
          taints = chalkosLib.mkOption {
            type = types.listOf taint;
            default = [ ];
            description = "Kubernetes taints the node registers with; they are fixed once the node holds Kubernetes materials.";
            rules = [
              (registered {
                description = "The node keeps its taints once it holds Kubernetes materials.";
                what = "the node's taints";
                instead = "change the Node object with kubectl taint instead";
              })
            ];
          };
          kubeletExtraArgs = flags "the kubelet" "";
          nodeIP = {
            addresses = mkOption {
              type = types.nullOr (types.listOf address);
              default = null;
              description = "Fixed addresses of the node, at most one per family; null takes the first static address of each family unless validSubnets apply.";
            };
            validSubnets = mkOption {
              type = types.nullOr (types.listOf types.nonEmptyStr);
              default = null;
              description = "Subnets the node picks its address from, which replace the Cluster's nodeIP.validSubnets as a whole; null takes the Cluster's.";
            };
          };
          vip.interface = chalkosLib.mkOption {
            type = types.nullOr types.nonEmptyStr;
            default = null;
            description = "Interface the node adds the Cluster's VIP addresses to while it holds them; null means the one holding the node's address of their family, which a routed VIP does not allow. Only control planes hold the VIP, so a worker's stays null.";
            # A routed VIP must be on an interface that the node's routing daemon announces. The
            # interface with the node's address may not be one.
            rules = [
              {
                description = "A control plane of a cluster with a routed VIP names the interface it adds the VIP to.";
                rule = ''self != null || cel.bind(nodes, ${delivered "Node"}, nodes.all(n, nodes[n].spec.type == "worker")) || cel.bind(clusters, ${delivered "Cluster"}, clusters.all(n, clusters[n].spec.vip.mode != "routed" || clusters[n].spec.vip.endpointRef == null))'';
                message = "the Cluster's VIP is routed, so a control plane needs vip.interface: the interface it adds the VIP to, such as a dummy interface its routing daemon announces";
              }
            ];
          };
        };
      };
      Cluster = group // {
        description = "The Kubernetes cluster the node belongs to: its API server's endpoint, its address families and ranges, its VIP, the lifetime of its service-account tokens, the images of its components and the flags of its control-plane components.";
        state = materialsState;
        rules = [
          (fixedRule {
            description = "The pod range of each family both configs have stays once the node holds Kubernetes materials.";
            field = "podCIDRs";
            value = s: f: "cidr(${s}.podCIDRs[${f}])";
          })
          (fixedRule {
            description = "The service range of each family both configs have stays once the node holds Kubernetes materials.";
            field = "serviceCIDRs";
            value = s: f: "cidr(${s}.serviceCIDRs[${f}])";
          })
          (fixedRule {
            description = "The cluster DNS's address of each family both configs have, by default the 10th of its service range, stays once the node holds Kubernetes materials.";
            field = "dnsIPs";
            value = dnsIP;
          })
        ];
        spec = {
          endpoint = chalkosLib.mkOption {
            type = types.submodule {
              options.endpointRef = mkOption {
                type = chalkosLib.types.endpointRef;
                description = "The Endpoint of the cluster's Kubernetes API server and its port.";
              };
            };
            description = "Where the cluster's Kubernetes API server is reached, by reference to an Endpoint and its port; every node of the cluster names it alike.";
            fixed = "cluster";
          };
          domain = chalkosLib.mkOption {
            # Lower case and without the trailing dot, because CoreDNS's Corefile, the service
            # account issuer and the API server's certificate use the domain as written.
            type = types.strMatching "([a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?[.])*[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?";
            default = "cluster.local";
            description = "DNS domain of the cluster, a lower-case DNS name without a trailing dot; it is fixed once the node holds Kubernetes materials.";
            # The service account issuer and every service's name contain the domain.
            fixed = [
              "node"
              "cluster"
            ];
          };
          allowSchedulingOnControlPlanes = chalkosLib.mkOption {
            type = types.bool;
            default = false;
            description = "Whether workloads run on control-plane nodes, which otherwise register with the taint `node-role.kubernetes.io/control-plane:NoSchedule`; it is fixed once the node holds Kubernetes materials.";
            rules = [
              (registered {
                description = "Whether workloads run on control planes stays once the node holds Kubernetes materials.";
                what = "allowSchedulingOnControlPlanes";
                instead = "add or remove the node-role.kubernetes.io/control-plane:NoSchedule taint with kubectl taint instead";
              })
            ];
          };
          ipFamilies = chalkosLib.mkOption {
            type = types.nonEmptyListOf (
              types.enum [
                "ipv4"
                "ipv6"
              ]
            );
            default = [ "ipv4" ];
            description = "Address families of the cluster, the primary one first, each once. They are fixed when the cluster is created.";
            unique = {
              across = "list";
              hint = "name each family once";
            };
            fixed = [
              "node"
              "cluster"
            ];
          };
          podCIDRs = perFamily {
            type = prefix;
            description = "Address range of the family's pods; each node gets a part of it.";
            ipv4 = "10.244.0.0/16";
            ipv6 = "fd00:10:244::/56";
            fixed = "cluster";
          };
          serviceCIDRs = perFamily {
            type = prefix;
            description = "Address range of the family's services, at most 2^20 addresses.";
            ipv4 = "10.96.0.0/12";
            ipv6 = "fd00:10:96::/112";
            fixed = "cluster";
          };
          dnsIPs = perFamily {
            type = types.nullOr address;
            description = "Service address of the cluster DNS in the family's service range; null is its 10th address. Pods use the primary family's.";
            ipv4 = null;
            ipv6 = null;
            fixed = "cluster";
          };
          nodeCIDRMaskSizes = perFamily {
            type = types.ints.between 1 128;
            description = "Prefix length of each node's part of the family's pod range.";
            ipv4 = 24;
            ipv6 = 64;
          };
          nodeIP = {
            validSubnets = mkOption {
              type = types.listOf types.nonEmptyStr;
              default = [ ];
              description = "Subnets in CIDR notation that nodes without a fixed address pick theirs from at boot, unless a Node gives its own; a leading `!` excludes one. Empty takes any global unicast address.";
            };
            timeout = mkOption {
              type = types.ints.positive;
              default = 300;
              description = "Seconds a node waits at boot for its address.";
            };
          };
          vip = {
            endpointRef = mkOption {
              type = types.nullOr chalkosLib.types.endpointRef;
              default = null;
              description = "The Endpoint whose addresses are the API server's virtual addresses, at most one per family; null means no virtual IP.";
            };
            mode = mkOption {
              type = types.enum [
                "l2"
                "routed"
              ];
              default = "l2";
              description = "Way the node holding the VIP makes its addresses reachable: `l2` adds them to an interface and announces them to the neighbours with gratuitous ARP and unsolicited neighbour advertisements; `routed` adds them to an interface as host addresses, /32 or /128, and announces nothing, so a routing daemon on the node announces them. In `routed`, every control plane names its `vip.interface`.";
            };
          };
          # The API server does not start with a limit below an hour or above 2^32 seconds.
          serviceAccount.maxTokenExpirationSeconds = chalkosLib.mkOption {
            type = types.ints.between 3600 4294967296;
            default = 3600;
            description = "Longest lifetime in seconds of a service-account token the API server issues, from 3600 to 2^32, the API server's bounds. A pod or client that asks for a longer token gets one of this lifetime, and no token is extended past it. The finish of a rotation of the service-account key waits this long after the switch, so every token the old key signed has expired by then.";
            fixed = "cluster";
          };
          images = {
            apiServer = image {
              what = "the API server";
              versioned = true;
              example = "registry.k8s.io/kube-apiserver:v1.37.3@sha256:1a00343a748fe98faed757d719c4836465dfc63c96a6d3d07f2fc20397971773";
            };
            controllerManager = image {
              what = "the controller-manager";
              versioned = true;
              example = "registry.k8s.io/kube-controller-manager:v1.37.3@sha256:93a91189c9d78dff3143362a1e475a3edd04e8f01b91e621f23fdac3dea7cf8d";
            };
            scheduler = image {
              what = "the scheduler";
              versioned = true;
              example = "registry.k8s.io/kube-scheduler:v1.37.3@sha256:baff652412202ea98dddc5caa2070800afb267374b3527b344105ae16689f933";
            };
            etcd = image {
              what = "etcd, which control planes run";
              example = "registry.k8s.io/etcd:3.7.0-0@sha256:6ecefbe2510c4a30573a62a4d6dd175acf881ca67003fcd91849a16df7a724d5";
            };
            coredns = image {
              what = "CoreDNS, the cluster DNS";
              example = "registry.k8s.io/coredns/coredns:v1.14.6@sha256:900f9c109f7a33545d3c811516e8376df9019147b750f5ce3e254468769176ea";
            };
            pause = image {
              what = "the pod sandbox, which containerd runs for every pod";
              example = "registry.k8s.io/pause:3.10.2@sha256:f548e0e8e3dc1896ca956272154dde3314e8cc4fde0a57577ee9fa1c63f5baf4";
            };
          }
          // lib.optionalAttrs config.chalkos.k8s.kubeProxy.enable {
            proxy = image {
              what = "kube-proxy";
              versioned = true;
              example = "registry.k8s.io/kube-proxy:v1.37.3@sha256:bc290f252d4d1dbfd92dbfc66acf2d1f5a83855a0f3e2656e2acb0128dcfcea2";
            };
          }
          // lib.optionalAttrs flannel {
            flannel = image {
              what = "flannel";
              note = " An image whose CNI is flannel requires it, and an image with another CNI refuses it.";
              example = "ghcr.io/flannel-io/flannel:v0.28.9@sha256:708a2c9c1cfbfe529d1dbb249cb7113af117f3ed26b5e3e4c8ee015e10555204";
            };
          };
          extraArgs = {
            etcd = flags "etcd" "";
            kube-apiserver = flags "the API server" " Every flag chalkos-k8s sets on the API server is protected except `kubelet-preferred-address-types`, `profiling` and `tls-min-version`. `enable-admission-plugins` adds to chalkos-k8s's plugins, and `disable-admission-plugins` must not name `NodeRestriction` or `ValidatingAdmissionPolicy`.";
            kube-controller-manager = flags "the controller-manager" "";
            kube-scheduler = flags "the scheduler" "";
          };
        };
      };
      Addon = group // {
        multiple = true;
        # The objects may contain Secrets. Only units that are granted the kind get the documents,
        # as credentials. The build requires this for a kind with embedded objects.
        withheld = true;
        description = "Kubernetes objects that the control planes apply to the cluster.";
        spec.objects = mkOption {
          type = types.listOf embeddedObject;
          default = [ ];
          description = "Kubernetes objects the control planes apply as they are with server-side apply after chalkos-k8s's own, in this order; the objects of several Addon documents in the order of their names. A worker applies none.";
        };
      };
      Flannel = lib.mkIf flannel (
        group
        // {
          description = "The settings of flannel, the cluster's CNI, for the VXLAN between the nodes.";
          spec = {
            mtu = mkOption {
              type = types.nullOr types.ints.positive;
              default = null;
              description = "MTU flannel's VXLAN assumes for the network between the nodes; its VXLAN devices and the pods get 50 less. null takes the MTU of the interface holding the node's address.";
            };
            vxlanSourceSubnets = mkOption {
              type = types.listOf prefix;
              default = [ ];
              description = "Ranges flannel's VXLAN must come from, one of each family at least; empty takes VXLAN from any source.";
            };
          };
        }
      );
    };
  };
}
