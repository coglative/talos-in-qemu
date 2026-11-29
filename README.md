# Talos in QEMU (TinQ)

Kubernetes nodes as **real VMs running the real production OS**, driven by a
Kubernetes custom resource. No Docker. No root. No nested virtualization.
Linux/KVM and macOS/Hypervisor.framework, on x86_64 and arm64.

```
tinq up examples/bootstrap-machine.yaml
```

Boots a [Talos Linux](https://www.talos.dev) control-plane VM on the host's
native hypervisor via QEMU — KVM on Linux, Hypervisor.framework on macOS — and
drives it all the way to a single-node Kubernetes cluster with a working
StorageClass. Measured on Linux/KVM over two runs: **3.5–4 minutes** cold to a
`Ready` node with storage, of which ~20 seconds is boot to the Talos API.

No `talosctl`, no `kubectl`, no `helm`, no container runtime. `apply` still
exists and still stops at a booted VM in maintenance mode, with the Talos API
forwarded to `127.0.0.1:50000`. Cold boot to "machine is reachable" measured at
~20 seconds on Linux/KVM with a v1.13.7 ISO — and at **~10 seconds** on an M5
Max *before this branch, by hand, and not re-run since*.

Everything below marked *verified* has been run on **both** supported hosts:
Linux/amd64 on KVM, and macOS/arm64 on Hypervisor.framework. The two differ in
one behaviour — kexec, see Status — and where a claim holds on only one of them,
the claim says which.

## Why this exists

`kind` is excellent and it needs a Docker-API container runtime — `docker`,
`podman`, or `nerdctl`. On macOS that means a Linux VM shim (Docker Desktop,
Colima, Rancher, `podman machine`) whose only job is to host the runtime that
hosts the nodes. You maintain a VM to pretend you don't have one.

You also get a node that is a **container sharing one kernel** with every other
node. That is fine until what you are testing is kernel-adjacent — netfilter and
conntrack behavior, sysctls, MTU, offload paths, NAT64, kernel version skew,
CNI datapaths. Then "node" and "shares a kernel with the other nodes" are in
tension, and the thing you were trying to test is the thing the substrate
elides.

TinQ takes the other branch: each node is a VM with its own kernel, running
Talos — an immutable, API-driven Kubernetes OS that many people also run in
production. `minikube`'s hyperkit driver is deprecated; Lima and Colima are
Docker-shaped by design. So on macOS this niche is mostly empty.

**Not a `kind` replacement for everything.** A container node starts faster and
uses less memory, and if you are testing an application on Kubernetes, `kind` is
probably the right tool. TinQ is for when the *node* is part of the test.

## Install

Linux (KVM) or macOS (Hypervisor.framework). TinQ resolves the QEMU binary,
machine type, accelerator and UEFI firmware at runtime from the host it is
running on — nothing is hardcoded to one architecture.

**Linux** — needs QEMU, a working `/dev/kvm`, and your distro's edk2/OVMF
firmware package:

```sh
# Arch
sudo pacman -S qemu-full edk2-ovmf
# Debian/Ubuntu
sudo apt install qemu-system-x86 ovmf
# Fedora
sudo dnf install qemu-system-x86 edk2-ovmf
```

`/dev/kvm` must be readable *and writable by your user*. On distros that gate it
behind a group, add yourself and re-login:

```sh
ls -l /dev/kvm                  # want crw-rw---- root kvm, or crw-rw-rw-
sudo usermod -aG kvm "$USER"    # then log out and back in
```

If `/dev/kvm` is missing or unwritable, TinQ fails loudly rather than silently
falling back to TCG — a Talos VM under emulation is slow enough to look hung.

**macOS** — Hypervisor.framework needs no privileges, only QEMU:

```sh
brew install qemu
```

Then, on either platform:

```sh
go install github.com/coglative/talos-in-qemu/cmd/tinq@latest
```

`up` needs nothing else: the Talos API client and config generator are linked
in, and the storage manifest is embedded. `talosctl` is optional and only needed
for the by-hand sequence below, or for poking at a running node:

```sh
brew install siderolabs/talos/talosctl        # macOS
# Linux: see https://www.talos.dev/latest/talos-guides/install/talosctl/
```

Finally fetch a Talos **ISO matching your host's architecture** and drop it where
TinQ resolves profile names (default `~/.hvf/images`). x86_64 hosts want
`metal-amd64.iso`; arm64 hosts (Apple silicon, arm64 Linux) want
`metal-arm64.iso`:

```sh
mkdir -p ~/.hvf/images
# x86_64 host
curl -Lo ~/.hvf/images/talos-v1.13.7-amd64.iso \
  https://github.com/siderolabs/talos/releases/download/v1.13.7/metal-amd64.iso
# arm64 host
curl -Lo ~/.hvf/images/talos-v1.13.7-arm64.iso \
  https://github.com/siderolabs/talos/releases/download/v1.13.7/metal-arm64.iso
```

The arch has to match the host: TinQ does not emulate a foreign one. Point it at
the wrong ISO and it warns before booting, because the failure mode otherwise
looks like a hang — GRUB comes up (the Talos ISOs ship both `bootx64.efi` and
`bootaa64.efi`), fails to load a kernel it cannot execute, and you get no console
and no API.

**Keep the version in the filename.** `up` reads the Talos version out of the
ISO's volume id and pins `installer:` to it; that pin is not optional (see the
manual sequence below for what it prevents), and the filename is what tells
*you* which release you are on. `up` also refuses outright when the ISO is
newer than the config generator compiled into the binary — Talos config
generation is backwards compatible only, and exceeding it does not fail loudly,
it emits a plausible config for a Talos that does not exist.

## Use

A node is a `TalosMachine`:

```yaml
apiVersion: machine.hvf.fleet.io/v1alpha1
kind: TalosMachine
metadata:
  name: clvc-cp0
spec:
  site: clvc-local          # a path component in the state dir — see "Cleanup"
  role: talos-cp
  # resolved under -image-root when not absolute; on an arm64 host substitute
  # talos-v1.13.7-arm64.iso — the ISO arch must match the host
  image: talos-v1.13.7-amd64.iso
  cpu: 4
  memory: 6Gi
  disk: 20Gi                # the OS disk, serial talos-system
  dataDisk: 40Gi            # OPTIONAL second disk for PVCs, serial talos-data
  hostForwards:
    - { hostPort: 50000, guestPort: 50000 }   # Talos API
    - { hostPort: 6443,  guestPort: 6443 }    # Kubernetes API
```

`dataDisk` is optional; omit it and the VM is byte-for-byte the machine TinQ
built before the field existed. Set it and you get a second
virtio disk with serial `talos-data`, a Talos *user volume* on it, and a
StorageClass provisioning into that volume — one field decides both halves, so
they cannot disagree. **Mind the unit**: `dataDisk: 40` is not a size, decodes
as a number and reads as unset. `up` announces the resulting skip rather than
letting the first sign of it be a `Pending` PVC an hour later.

`spec.registries` is optional and is how a cluster pulls images that exist
nowhere on the internet — a registry on your own workstation, or one on the LAN:

```yaml
  registries:
    - host: 10.0.2.2:5000                 # the image reference's FIRST SEGMENT
      endpoint: http://10.0.2.2:5000      # the scheme is the cleartext switch
```

Three things about it are load-bearing:

- **`host` must match the image reference byte for byte, port included.** An
  image tagged `10.0.2.2:5000/app:v1` is looked up under `10.0.2.2:5000`; an
  entry of `10.0.2.2` alone never matches it, and the result is a mirror that is
  configured, accepted, and never consulted.
- **The scheme is the plain-HTTP switch, not decoration.** `http://` is what
  makes containerd speak cleartext to a registry that has no certificate, and no
  boolean anywhere does that job. `insecureSkipVerify` is a *different*
  decision about a *different* failure — an `https://` endpoint whose
  certificate is self-signed — and it does nothing at all for `http://`.
- **`10.0.2.2` needs no `hostForwards` entry.** It is QEMU user-mode
  networking's alias for the host, and a forward is the other direction
  (host → guest). A registry bound to the host's `127.0.0.1:5000` is reachable
  there with nothing forwarded.

The same field is read for an adopted hardware node, where only the address
differs. Omit it and the node pulls from upstream, exactly as every machine did
before the field existed.

Both `hostForwards` entries are load-bearing for `up`: 50000 is where it
applies config and bootstraps etcd, and 6443 is written into both the generated
machine config's control-plane endpoint and the kubeconfig, so it has to be an
address *the host* can reach. `up` refuses up front when either is missing
rather than spending a wait's whole budget on an address that was never there.

Four ways to reconcile it:

```sh
# BOOTSTRAP: one machine from a file, no control plane needed
tinq apply   machine.yaml    # a booted VM in maintenance mode, nothing more
tinq up      machine.yaml    # apply, then all the way to a Kubernetes cluster
                             # idempotent: also how you restart a stopped machine
tinq stop    machine.yaml    # halt the VM, KEEP its disks
tinq destroy machine.yaml    # halt the VM, DELETE its disks

# CONTROLLER: watch TalosMachine resources in a cluster
kubectl apply -f crd/talosmachine.yaml
tinq controller --kubeconfig ~/.kube/config
```

`stop` is a shutdown: the installed OS and any PVCs survive, and **`tinq up`
starts the machine again** from the same disks — back to a `Ready` cluster,
not just a booted VM. `destroy` is **not
recoverable** — it takes the state directory, and the PVCs inside it, with it.
That distinction is the only reason both exist; if you want the node back
tomorrow, `stop` is the one. A machine that is merely stopped is still
destroyable: it has disks to sweep, and leaving them is exactly the residue
`destroy` exists to prevent.

Verbs, not flags, and that is what makes the pair safe. `tinq stop a.yaml
destroy b.yaml` is rejected by the parser (`accepts 1 arg(s), received 3`)
rather than silently resolving to one of them: there is no precedence rule to
learn because a contradictory command line is no longer expressible.

`stop` asks the guest first. A **bootstrapped** machine is sent Talos's
`Shutdown` over the authenticated API, using the `talosconfig` `up` wrote into
that machine's state directory, and gets a clean power-off with its filesystem
quiesced. Only if that fails, or if the guest is still up sixty seconds later,
does it fall back to signalling QEMU (SIGTERM, then SIGKILL), and it says so in
the log rather than claiming a clean shutdown it did not perform.

A machine still in **maintenance mode** — created by `apply`, never
bootstrapped — has no `talosconfig`, so it cannot satisfy the mutual TLS
`Shutdown` requires and always takes the signal path. That is a power cut the
guest never learns about, and it is safe here rather than a compromise: a
maintenance node is a booted ISO with no applied config and nothing persistent
to corrupt. The same is true of a bootstrapped guest that is too wedged to
answer — a hard stop is still better than an unstoppable machine, and whatever
a workload had in flight is the exposure.

`apply` exists because of a chicken-and-egg: a controller needs a control plane
to read resources from, and on a fresh laptop the control plane is the thing you
are trying to create. The usual escape is a `kind` cluster — dragging in a
container runtime purely to bootstrap a hypervisor that doesn't need one. So
`apply` reads one resource from disk and runs it through the **same driver** the
controller loop uses: identical `Observe`/`Create`/`Destroy`, identical QEMU
invocation, identical state layout. Only the source of the resource differs.
Anything else would be two ways to build a machine, and they would drift.

`up` is `apply` plus the cluster, and the VM half is byte-for-byte what
`apply` builds — the same `create()`, the same QEMU invocation, the same state
layout — with the Talos side driven afterwards. A VM already sitting in
maintenance mode is *adopted*, not duplicated, so `apply` then `up` works.
`destroy` keeps working with no hypervisor and no reachable node.

`up` is also **idempotent and safe to re-run**, which is what makes `stop` then
`up` work. It brings a machine to a running cluster from wherever it already
is, and both questions it asks are put to the *node*, never to a file this tool
wrote:

- **Has this machine been configured?** A machine with a `talosconfig` in its
  state directory skips config generation and `apply-config` and waits for the
  **authenticated** API instead of the maintenance one. That file is a
  *credential*, not a status: it is what makes the authenticated call possible
  at all, and the answer still comes from whether the node completes the mutual
  TLS handshake — which a node in maintenance mode cannot. Regenerating instead
  would mint a fresh secrets bundle whose CA the installed node has never seen.
- **Does etcd already exist?** `bootstrap` is *attempted*, and Talos's refusal
  (`AlreadyExists`, "etcd data directory is not empty") counts as success. It is
  asked rather than probed because there is a window — config applied, node
  rebooted, etcd not yet bootstrapped — where the authenticated API answers and
  etcd does not exist, and skipping bootstrap there waits forever for a node
  that can never report `Ready`.

Steps a resumed run skips are still **announced, under their own numbers**, with
the reason. The numbering never closes up: a transcript that jumped from `4/10`
to `8/10` would read as a bring-up that lost three steps rather than one that
had already passed them.

Once the first node is bootstrapped it can host the CRD and TinQ itself, and
every machine after that arrives the normal way.

### `spec.powerState`, and the one place it is ignored

In controller mode, power is *declared* rather than commanded:

```yaml
spec:
  powerState: Stopped     # or Running, the default
```

The controller stops a running machine to converge on `Stopped`, and starts a
stopped one to converge on `Running` — reusing the existing disks, so `Create`
is as much *start* as create. Two behaviours surprise people, and both are
deliberate.

**The standalone verbs do not read `spec.powerState`.** A manifest carrying
`powerState: Stopped` **boots anyway** under `tinq apply` or `tinq up` — a
perfectly valid value, silently ignored. Those are the bootstrap paths: they
run before any control plane exists to hold desired state, and their one job is
to get a node up. Only the controller reconciles `powerState`. So on this path,
editing the file does nothing — `tinq stop` is the verb that halts a machine.

**A machine that does not exist yet converges on `Stopped` by booting first.**
That looks like a bug and is not. Talos cannot be installed without booting, so
"exists but never booted" is empty disks impersonating a machine. Converging
costs one wasted boot in an uncommon case; refusing would leave the resource
permanently un-converged, which is not how a controller should behave.

**You will not watch that happen in `kubectl get tm`.** The acting ticks publish
no status at all — a create or stop tick returns and lets the *next* tick observe
the result, rather than reporting the pre-action state as converged — and
`status.powerState` has no default. So the `Power` column stays empty from
creation right through the boot and the halt, and only fills in once the machine
settles: `<none> -> <none> -> <none> -> Stopped`. The wasted boot is visible in
tinq's own log (`created`, then `stopped`) and in the VM actually running, not in
`kubectl`.

The `Synced` column is what tells the two ways of reaching `Stopped` apart:
`Synced=True, Ready=False` is a machine stopped *because that is what was asked
for*, `Synced=False` is one that failed. `Ready` tracks usability, which a
stopped machine does not have — without that split the deliberate case and the
incident print identical rows.

## One command to a cluster

```sh
tinq up machine.yaml
```

Ten steps, and **the transcript is the feature**. Four of them are not obvious,
and each of those four announces its reason, because each is a failure this
project has actually been bitten by. The intent is that you finish a bring-up
knowing more about Talos than when you started — not that you trust a spinner:

```
[ 1/10] platform      linux/amd64, kvm, qemu-system-x86_64
[ 2/10] version       talos-v1.13.7-amd64.iso (ISO volume id) -> v1.13.7
[ 3/10] version guard machinery v1.13.7 >= image v1.13.7  ok
[ 4/10] boot          pid 1003824, api 127.0.0.1:50000
[ 5/10] maintenance   reachable after 18s
[ 6/10] config        wrote controlplane.yaml, talosconfig, secrets.yaml
                        diskSelector: serial talos-system
                          a size matcher is a coin flip once there are two large disks, and losing
                          it installs the OS over your PVCs
                        installer: ghcr.io/siderolabs/installer:v1.13.7 (pinned to YOUR image)
                          left unset Talos substitutes THIS binary's version, and a fresh install
                          silently becomes a cross-version upgrade
                        extraKernelArgs: console=ttyS0 (this host's serial)
                          the installed system writes its own cmdline and inherits nothing from the
                          ISO, so serial goes dead at exactly the boot you need to watch
                        userVolume: local-path-provisioner on serial talos-data
                          PVCs get their own disk, so a runaway one cannot wedge etcd on EPHEMERAL
[ 7/10] apply-config  installing... rebooting... api back after 46s
[ 8/10] bootstrap     etcd bootstrapped
                        fired while the node is 'booting', NOT 'running' — waiting for 'running'
                        deadlocks: a control-plane node cannot reach running until etcd exists,
                        and bootstrap is the call that creates etcd
[ 9/10] kubeconfig    wrote kubeconfig, node Ready after 2m40s
I0731 00:10:30.890359 1003799 warnings.go:107] "Warning: would violate PodSecurity \"restricted:latest\": allowPrivilegeEscalation != false (container \"local-path-provisioner\" must set securityContext.allowPrivilegeEscalation=false), unrestricted capabilities (container \"local-path-provisioner\" must set securityContext.capabilities.drop=[\"ALL\"]), runAsNonRoot != true (pod or container \"local-path-provisioner\" must set securityContext.runAsNonRoot=true), seccompProfile (pod or container \"local-path-provisioner\" must set securityContext.seccompProfile.type to \"RuntimeDefault\" or \"Localhost\")"
                        ^ client-go relaying the API server's PodSecurity warning. It reads
                          like a failure and is not — see Status. Left in: this is the real,
                          unedited output.
[10/10] storage       local-path-provisioner v0.0.31, default StorageClass
                        root /var/mnt/local-path-provisioner
                          Talos's root filesystem is read-only, so upstream's /opt path cannot work
                        namespace local-path-storage labelled privileged
```

Measured on Linux/KVM (4 vCPU, 6 GiB, v1.13.7) over two runs: **3.5–4 minutes**
cold to a `Ready` node with a bound PVC — the announced waits above sum to
3m44s, and an earlier run of the same machine came in at 3m20s (38s install,
2m24s to `Ready`). Measured earlier on an M5 Max, by hand:
maintenance ~5s, install ~25s, Talos API ~20s after reboot, node registered
~70s, `Ready` ~30s later — roughly 3 minutes.

Four artifacts land in the machine's state directory, at `0600`, so `destroy`
sweeps them with everything else and the secrets do not outlive the cluster:

```sh
export TALOSCONFIG=~/.hvf/<site>/<uid>/talosconfig
export KUBECONFIG=~/.hvf/<site>/<uid>/kubeconfig
kubectl get nodes
```

`up` is **bootstrap only**. It creates a cluster; it never upgrades, scales or
reconciles one. It *is* **idempotent** — re-running it after a failure part way
through is the first thing to try, and it resumes from whatever the machine
already reached. The one failure a retry cannot repair is a config written to
the state directory but never accepted by the node: the state dir then says
configured while the node is still in maintenance mode, and the authenticated
wait can only time out. That one is `tinq destroy` and try again, which is what
the error tells you.

Three probes that look right and are not, and all three shape the code above: a
TCP connect to a forwarded port succeeds even when nothing listens in the guest
(qemu accepts on the *host*), `talosctl version` always prints the *client's*
tag from a compiled-in constant, and waiting for machine stage `running` before
`bootstrap` is a deadlock rather than a slow path — a control-plane node cannot
reach `running` until etcd exists, and `bootstrap` is what creates etcd.

### Doing it by hand

`up` is not magic and nothing above is hidden from you. This is the same
sequence with `talosctl`, and every flag in it is load-bearing — each one
corresponds to a way it fails:

```sh
tinq apply machine.yaml          # to Talos maintenance mode

cat > patch.yaml <<'YAML'
machine:
  install:
    # SELECT BY SERIAL, never /dev/vdX and never size. Enumeration is decided by
    # qemu arg order, and the read-only boot ISO is also a virtio disk — name a
    # device and you may install onto the install media. Size is no better once
    # spec.dataDisk exists: on the machine in "Use" above, `size: '> 10GB'`
    # matches BOTH the 20Gi system disk and the 40Gi data disk, and losing that
    # coin flip installs the OS over your PVCs. TinQ gives the two disks stable
    # serials for exactly this.
    diskSelector:
      serial: talos-system
    # PIN THE INSTALLER TO THE ISO'S VERSION. Unset, it defaults to talosctl's
    # own version, silently turning a fresh install into a cross-version
    # upgrade. Then nothing fits: a config generated for the newer version is
    # REJECTED by the older maintenance system that has to apply it, and a
    # config for the older one gets installed as the newer, which can hang at
    # /sbin/init with no console output.
    image: ghcr.io/siderolabs/installer:v1.13.7
    # The installed system writes its OWN kernel cmdline and does NOT inherit
    # the ISO's console, so it goes silent on serial at exactly the moment you
    # need to watch it boot.
    # THE CONSOLE NAME IS ARCHITECTURE-SPECIFIC: ttyAMA0 is the arm64 PL011
    # (Apple silicon, arm64 Linux); on x86_64 the serial port is ttyS0. Use the
    # wrong one and you get a booting-but-mute node. No need to guess — `tinq
    # apply` prints the correct value for THIS host right after it creates the
    # VM; copy that line.
    extraKernelArgs:
      - console=ttyAMA0     # arm64;  x86_64: console=ttyS0
YAML

talosctl gen config mycluster https://127.0.0.1:6443 \
  --talos-version v1.13.7 --additional-sans 127.0.0.1 \
  --config-patch @patch.yaml --output-dir . --force

talosctl apply-config --insecure -n 127.0.0.1 -e 127.0.0.1 -f controlplane.yaml
# installs, reboots, and now boots from DISK because of bootindex

export TALOSCONFIG=$PWD/talosconfig
# BOOTSTRAP WHILE THE NODE IS `booting`, NOT `running`. Waiting for running is
# circular: the node cannot reach running until etcd is bootstrapped.
talosctl -n 127.0.0.1 -e 127.0.0.1 bootstrap        # silent on success
talosctl -n 127.0.0.1 -e 127.0.0.1 kubeconfig ./kubeconfig --force

KUBECONFIG=$PWD/kubeconfig kubectl get nodes -w
```

By hand you also get no StorageClass and no user volume: `up`'s step 10 and the
`userVolume` half of step 6 are both things this patch does not do. Use
`talosctl get machinestatus` for liveness — not `talosctl version`.

One more, on x86_64 and true of either path: the `metal-amd64.iso` boots with
`console=tty0` only, so `serial.log` stops after GRUB's `Booting 'Talos ISO'`
even on a perfectly healthy node. Silent serial is not a dead VM — check the
Talos API, not the log. (This is exactly what the `extraKernelArgs` patch fixes
for the *installed* system, which is a different boot.)

And the COUNTER-CASE to that one, because the rule above misfires on it. A console
that stops at

```
[talos] [initramfs] executing /sbin/init
```

with an API that never opens either is the guest waiting for **entropy**. Talos's
`/sbin/init` blocks until the kernel CRNG is seeded, and a QEMU guest with no rng
device has almost nothing to seed it with: no hardware source, no host IRQ jitter
worth counting, and an idle VM generates none of its own. Measured on
darwin/arm64 over five identical boots, `random: crng init done` arrived at 35s,
at 207s, and **never** (>300s) twice — so `[5/10] maintenance` failed **three
times in five** against a five-minute budget, with nothing in the console to say
why. The cure is one device:

```
-device virtio-rng-pci
```

which hands the guest the host's `/dev/urandom`. With it, `crng init done` lands
at `t=0.000000` and maintenance is reachable in **18–20s** every time, against
39s / ~210s / never / never / never without it. Whole bring-ups went from 284s
and 480s (the two that finished at all) to 192–258s across four. TinQ passes the
device, so this is only yours to add if you are driving qemu directly rather than
through `tinq apply`.

So the two mute-console cases are told apart by the API, not by the log: mute
console with a live API is the x86_64 cmdline above; mute console with a dead API,
frozen at `/sbin/init`, is entropy.

And one on **macOS/arm64**, which `up` handles and a hand-rolled config does
not: add

```yaml
machine:
  sysctls:
    kernel.kexec_load_disabled: "1"
```

Talos otherwise kexecs into the kernel it just installed instead of rebooting
through firmware, and under QEMU on macOS that path dies in the guest — the node
installs itself and then never boots what it installed, about six times in ten.
Applied in maintenance mode the sysctl reaches the ISO's running kernel before
the reboot it has to change. Same thing upstream's `talosctl cluster create`
does; see [docs/kexec-on-arm64-macos.md](docs/kexec-on-arm64-macos.md).

### If you plan to run workloads

Talos is not kind, and three defaults differ. `up` decides all three
deliberately, and prints the decision at the end of a bring-up rather than
leaving you to find out:

- **Control-plane taint: REMOVED** (`cluster.allowSchedulingOnControlPlanes:
  true`). Not a security weakening but a topology correction — in production
  there would be worker nodes, and on a single node the taint means nothing can
  ever schedule. A stock Talos control plane is tainted, and a `Deployment` that
  sits `Pending` forever is what that looks like.

- **PodSecurity: STILL ENFORCED** at `baseline` (only `kube-system` exempt),
  which is what a real cluster does and what kind does not. This one is left
  alone on purpose: a workload that needs more is *rejected*, visibly, until you
  say so per namespace —

  ```sh
  kubectl label namespace <ns> pod-security.kubernetes.io/enforce=privileged
  ```

  `up` does this for `local-path-storage` and nothing else, because
  local-path's helper pod uses `hostPath`. Your namespaces stay at `baseline`.

- **Storage: INSTALLED**, when `spec.dataDisk` is set.
  [rancher/local-path-provisioner](https://github.com/rancher/local-path-provisioner)
  v0.0.31 is applied as the **default StorageClass**, so a PVC with no
  `storageClassName` binds instead of hanging `Pending`. Three things about it
  are Talos-specific: the manifest is *embedded and patched*, because upstream
  provisions into `/opt`, which is on Talos's **read-only root filesystem** and
  produces a `Pending` PVC whose reason is buried in an already-collected helper
  pod; PVC data lands on the `talos-data` disk at
  `/var/mnt/local-path-provisioner`, so a runaway PVC cannot wedge etcd by
  filling `EPHEMERAL`; and the binding mode is `WaitForFirstConsumer`, so a PVC
  with no pod stays `Pending` by design until something schedules against it.

  No `spec.dataDisk` means no user volume and no StorageClass. `up` announces
  that skip rather than staying silent about it.

**PVC data does not survive `destroy`.** It lives on `data.qcow2` inside the
machine's state directory, and `destroy` takes the whole state directory. This
is a local development cluster, not a place to keep anything.

## Several VMs, one cluster

Two or three VMs on one Linux host can form one Talos cluster. Each node is a
control-plane member. The examples are in `examples/multinode/`.

Each VM has one user-mode NIC, and each NIC sits behind its own NAT at
`10.0.2.15`. Two VMs cannot reach each other there. A VM with
`spec.clusterNetwork` gets a second NIC on a shared L2 segment:

- The segment is a QEMU multicast socket bound to `127.0.0.1`. It needs no
  root and no bridge, and its traffic does not leave the host.
- The multicast group and port come from `site` and the network name. Two
  sites on one host get different segments.
- Each VM declares a static address on the segment. Kubernetes (`InternalIP`),
  etcd (peer URLs) and Flannel use that address.
- The first NIC keeps DHCP, egress and the host forwards.

```yaml
spec:
  site: multinode
  image: talos-v1.14.1-amd64.iso     # the cluster network needs Talos v1.14 or later
  hostname: cp1                      # optional: the Kubernetes node name
  joins: cp0                         # only on the second and third VM
  clusterNetwork:
    cidr: 10.254.0.0/24              # required, and the same on every VM
    address: 10.254.0.12             # this VM
  hostForwards:                      # its own host ports, different on every VM
    - {hostPort: 50011, guestPort: 50000}
    - {hostPort: 6454,  guestPort: 6443}
```

The first VM owns the cluster. A VM with `spec.joins` takes the owner's secrets
bundle, its in-cluster endpoint and its kubeconfig from the owner's state
directory. It never creates secrets of its own, and it never bootstraps etcd.

**Two members give no fault tolerance.** etcd needs a majority, and one of two
is not a majority. Use two nodes for scheduling and isolation tests. Use three
nodes to test the loss of a node.

**The Talos v1.14 installer.** `ghcr.io/siderolabs/installer` has no v1.14
tags, so the default installer cannot install a v1.14 image. The examples set
`installerImage` to the Image Factory installer with no extensions.

### Bring a cluster up

1. Make sure that loopback carries multicast. The list must not be empty:

   ```sh
   ip maddr show lo
   ```

2. Bring up the owner:

   ```sh
   tinq up examples/multinode/cp0.yaml
   ```

3. Bring up each joiner, one at a time:

   ```sh
   tinq up examples/multinode/cp1.yaml
   tinq up examples/multinode/cp2.yaml
   ```

4. Use the kubeconfig of any member. All members share one kubeconfig, and its
   server is the owner's host forward:

   ```sh
   export KUBECONFIG=~/.hvf/multinode/bootstrap-default-cp0/kubeconfig
   kubectl get nodes -o wide
   ```

Before a joiner boots, `up` makes sure that:

- The owner's VM runs and its Kubernetes API answers.
- The segment carries frames. `tinq` sends an ARP request for the owner's
  address on the multicast group, and the owner must reply.
- The running VMs of the site, plus the joiner, declare no more than 85% of
  the host memory.

`up` refuses before anything is created if one of these is false. The error
message names the cause, so a joiner does not wait out an etcd timeout.

`up` also refuses these machine files before it creates anything: an address
outside the CIDR, a CIDR that overlaps `10.0.2.0/24` or the pod or service
CIDR, two VMs with one address, two VMs with different CIDRs on one network,
and two VMs of a site with the same host port.

### Stop, start and destroy

- **`stop`** works on any member. If you stop one of two members, the control
  plane stops. If you stop one of three, the cluster keeps quorum.
- **`up`** on a stopped cluster: start the owner first, then each joiner, one
  at a time. This works for any number of etcd members:
  - The owner's `up` restarts the VM and waits for its Talos API. If a member
    that joined it is still stopped, the owner alone has no etcd quorum, so
    Kubernetes cannot answer yet. `up` then does not wait for a Ready node. It
    names the stopped members and ends with success.
  - The `up` of a joiner that is already a member needs the owner's VM to run
    and the owner's Talos API to answer. It does not need the owner's
    Kubernetes API. It then waits until its own node is Ready, which is
    possible only when etcd has quorum. Thus the `up` of the last member ends
    when Kubernetes answers.
  - A joiner refuses to start while the owner's VM is not running. A joiner
    that has never joined also needs the owner's Kubernetes API to answer.
- **`destroy` on a joiner** removes its etcd member and its Kubernetes node
  first, then destroys the VM. A running joiner leaves etcd by itself. A
  stopped joiner is removed through a member that runs. If this is not
  possible, `destroy` refuses. `--force` destroys the VM anyway. Then remove
  the member by hand with `talosctl etcd remove-member`.
- **`destroy` on the owner** refuses while joiners exist.
  `destroy --with-joiners` destroys each joiner first, then the owner.
  This includes a joiner that joined through another joiner. The whole
  cluster goes, so `destroy` does not change etcd, and it works when the
  members are stopped. `--with-joiners` on a joiner destroys that joiner and
  the machines that joined through it. The owner stays, so each of them first
  leaves etcd.
  `--force` destroys the owner alone, and the joiners become orphans.

Run one `up` or `destroy` at a time per site. The checks read the state
directories of the site, and two runs at the same time can both pass.

**Security.** Any local process can join the multicast group, and it can read
or inject frames on the segment. This is acceptable on a single-user
development host. Do not use the cluster network on a shared host.

## `adopt` — a node TinQ did not create

*Verified against a QEMU node published on a LAN address. **Not yet run on
physical hardware** — see Status.*

Every verb above builds a VM. `adopt` is the one that does not: it takes a Talos
machine **already booted into maintenance mode** — from a USB stick, IPMI virtual
media, or netboot — and drives it to a Ready single-node cluster using the same
ten steps `up` uses.

It never powers anything on, and it never installs without a disk serial you
chose.

```yaml
spec:
  site: lab
  role: talos-cp
  baremetal:
    maintenanceEndpoint: 192.168.1.50      # the node's address, NO port

    # static addressing — omit for DHCP; the address must be on maintenanceEndpoint's segment
    # network:
    #   address: 192.168.1.50/24
    #   gateway: 192.168.1.1
    #   nameservers: [1.1.1.1]
    #   hardwareAddr: 84:47:09:47:35:f9
```

`maintenanceEndpoint` carries **no port**. Talos's own defaults are used —
50000 for apid, 6443 for kube-apiserver — because there is no forward to
describe. Writing `192.168.1.50:50000` produced `192.168.1.50:50000:50000` and
hung for the full ten-minute budget before that was refused up front.

**No `network` block means DHCP**, which is what every QEMU machine uses and
what every node used before the block existed. With one, the four fields are
required together — a static node with no nameservers cannot resolve a registry
and so cannot pull the image it was just told to install.

`address` must sit **inside the same prefix as `maintenanceEndpoint`**, and adopt
checks that from the file before it dials anything. Inside it, the node re-pins
itself on the same wire and comes back reachable; outside it, the node boots onto
an address that does not exist on the wire it is plugged into — and re-running
cannot repair that, because an installed node never serves the maintenance API
again. That address becomes apid's certificate SAN, the talosconfig endpoint and
the kubeconfig server.

A segment with no DHCP also leaves the node with **no address from the ISO**, so
there is nothing for adopt to dial in the first place. Give the maintenance boot
one at the GRUB menu — press `e`, append `ip=` to the linux line, Ctrl-X:

```
ip=192.168.1.50::192.168.1.1:255.255.255.0::enp1s0:off
```

That covers the **maintenance boot only**; the installed system writes its own
command line and inherits nothing from the ISO, which is what the `network` block
carries. `hardwareAddr` is a MAC rather than an interface name for the reason the
install disk is a serial rather than a size — a stable identity, not an
enumeration artifact. Omitting it is refused from the file; a MAC that is
well-formed but **wrong** is refused once the node has answered, with this node's
real links printed to copy from.

### Run it twice, on purpose

The first run is **expected to refuse**, because a serial cannot be guessed and
guessing wrong overwrites a disk that may hold data:

```
$ tinq adopt node.yaml
tinq: no serial given for the install target, and one cannot be guessed

this node's disks:

  DEVICE   SERIAL         MODEL          SIZE     NOTES
  loop0    (none)                        84 MB    readonly — probably the medium you booted from
  sr0      (none)         QEMU DVD-ROM   0 B      readonly — …, cdrom, sata
  vda      talos-system                  22 GB    rotational, virtio
  vdb      (none)                        336 MB   readonly — …, rotational, virtio
  vdc      talos-data                    22 GB    rotational, virtio

  put one of those serials in the machine file, then run adopt again
```

That table is the remedy, not decoration — without `talosctl` there is no other
way to learn a serial. Note **`readonly`, not `cdrom`, identifies the medium you
booted from**: a Talos ISO presents as a read-only virtio-blk device (`vdb`
above), so a table flagging only CDROM would list your USB stick as an ordinary
install candidate.

Write a serial into `spec.baremetal.systemDiskSerial`, add `dataDiskSerial` if
you want a StorageClass (or `userVolume`, below), and run it again. A serial matching **no** disk is
refused the same way — that is the realistic failure, and Talos does not report
it as one: it installs nowhere and the bring-up hangs.

### A user volume the machine file declares

`dataDiskSerial` and `ephemeralMaxSize` make tinq create the PVC volume. A
machine whose volume tinq cannot describe (a TPM-sealed one, say) declares it
in its own `configPatches` and names it:

```yaml
  baremetal:
    maintenanceEndpoint: 192.168.1.50
    systemDiskSerial: S1
    userVolume: local          # a UserVolumeConfig one of the patches below declares
  configPatches:
    - |
      apiVersion: v1alpha1
      kind: UserVolumeConfig
      name: local
      ...
```

tinq then emits no volume of its own and roots the StorageClass where Talos
mounts that one (`/var/mnt/local`). Without the field such a machine has a
volume and **no StorageClass**: step 10 prints `storage skipped`, and a PVC
stays Pending. The three fields are alternatives: two together are refused,
and so is a `userVolume` that no patch declares, both from the file, before
anything is dialled.

*Generated and checked offline; **not yet run on a node**.*

### The other verbs refuse hardware

`apply`, `up`, `stop` and `destroy` all refuse a machine with `spec.baremetal`,
each naming `adopt`. `destroy` matters most: its contract is to take the entire
state directory, and on hardware that would delete the **only talosconfig that
can reach a node it has no way to destroy** — a node that has left maintenance
mode and can never be re-adopted.

The controller applies the same rule from the other side. Deleting an adopted
machine's resource **forgets** it: nothing on disk is removed, the node keeps
running, and the finalizer clears so the resource goes away. Deleting a
*registration* must not delete the credential to a machine that outlives it.

There is no `forget` verb yet, so clearing an adopted node's state directory is
`rm -rf` for now. The refusals say so.

### Known rough edges

- **Re-running `adopt` on an already-adopted node waits out the full ten-minute
  maintenance budget** and then fails. `up`'s resume logic knows this case; the
  pre-flight runs before it. Use `up`'s idempotency story only for VMs.
- `powerState: Stopped` on a baremetal machine publishes no status at all.
- The transcript's step 4 prints `boot: pid 0` — honest (TinQ booted nothing),
  but it reads oddly.
- **DHCP is assumed.** A node that comes up without a lease is unreachable, and
  TinQ cannot tell that apart from a node that never booted.
- **The apply is unverified — trust the path to the node.** A node in
  maintenance mode has no cluster PKI yet, so its certificate cannot be checked
  against anything and TinQ does not try (`talosctl apply-config --insecure`
  makes the same trade for the same reason). The machine config that crosses
  that connection is the cluster's **five certificate authorities and its
  machine token**. Whoever answers at `<endpoint>:50000` receives them, and
  whoever sits in the middle can read them and edit the config the node
  installs — neither is detectable from this side. Adopting across a
  directly-attached segment or a trusted lab LAN is the intended case; adopting
  across a network carrying hosts you would not hand the cluster's CA to is
  not. The window closes as soon as the config lands: every call after it is
  mutually authenticated.

## Unprivileged by construction

QEMU **user-mode networking** (SLIRP), so no `vmnet`, no `tap`, no bridge, no
`sudo`. `hostForwards` is how the host reaches the guest.

`hostForwards[].hostAddr` sets the bind address per forward and defaults to
`127.0.0.1`. QEMU binds it **exclusively**, so publishing on a LAN address means
nothing is listening on loopback — TinQ dials whatever address the forward is
actually bound to.

The tradeoff is real and worth stating: user-mode networking gives each VM NAT'd
egress and forwarded ingress, and **VMs cannot reach each other**. For a single
node, or nodes that only need to be reachable from the host, that is fine. For a
multi-node topology where nodes must be L2-adjacent, QEMU's `socket`, `dgram`
and `hubport` backends provide unprivileged VM-to-VM links — TinQ does not model
them yet (see Status).

## How it works

`driverkit` is the whole controller contract — four verbs:

```go
type Driver interface {
    Observe(ctx, *unstructured.Unstructured) (state State, status map[string]any, err error)
    Create (ctx, *unstructured.Unstructured) error
    Stop   (ctx, *unstructured.Unstructured) error
    Destroy(ctx, *unstructured.Unstructured) error
}
```

`Observe` reports one of three states — `Absent`, `Stopped`, `Running` — because
"the disks exist but nothing is running" is a real condition and must not be
confused with "never created". It asks the **external system**: TinQ verifies
that a live process is *this machine's* QEMU, not merely that some process holds
the pid a state file claims. A state file happily reports a long-dead VM as
present, and that is the bug the signature exists to prevent.

Reading disk only ever tells `Absent` from `Stopped`, and neither claims the
machine is usable. The invariant is narrower than "never read a file" and
stronger for it: never report a dead thing as `Ready`.

`Create` brings a machine to `Running` from either `Absent` or `Stopped`, so it
is as much start as create. `Stop` halts it and **keeps its disks**; only
`Destroy` deletes them.

To support another hypervisor or cloud, implement those four verbs. Everything
else — the finalizer, the reconcile loop, status publication, delete ordering —
is `driverkit`'s.

## Cleanup

`spec.site` is a **path component** in the state directory:

```
~/.hvf/<site>/<uid>/{system.qcow2,efivars.fd,qemu.pid,serial.log}
                    {data.qcow2}                                  # spec.dataDisk
                    {controlplane.yaml,talosconfig,secrets.yaml,kubeconfig}   # -up
```

The four `up` artifacts are written **into the machine's directory**, never one
level up, and at `0600`. That is what makes `destroy` sweep them: a cluster's
private keys must not outlive the cluster, and anything written beside the state
root would be residue the site-tag check cannot find.

`~/.hvf/images/` is **not** state and is never swept — it is where profile names
resolve, and the ISOs there are shared by every machine.

Artifacts carry the identity they belong to, so they can be found and swept
without a registry to consult — the same property that makes cloud labels and
tags work. `Destroy` takes the whole unit: the process and the state directory,
idempotently.

### Nothing supervises a running machine — stop it yourself

`up` and `apply` start qemu with `-daemonize`, so it **reparents to init** (on a
Linux desktop, `systemd --user`). It is not a child of your shell, and closing
the terminal, ending the SSH session, or killing the agent that ran it does not
stop it. A machine brought up for a ten-minute experiment keeps its CPU, its
RAM and its disk image until something explicitly takes it down. The vTPM is a
second orphan beside it: `swtpm` is not qemu's child either, which is why
`destroy` reaps it from `swtpm.pid` before signalling qemu.

That is the intended behaviour — a VM that died with its terminal would be
useless for the controller path — but it means **the operator owns the
lifetime**. End every session on a verb:

```sh
tinq stop    machine.yaml    # keeps the disks and the installed OS
tinq destroy machine.yaml    # takes the process and the whole state dir
```

There is no `tinq list`, so a machine forgotten this way is invisible until you
go looking. The state root is the registry — every machine names its own
directory in its argv, which is the same token `ProcessMatches` verifies before
it signals anything:

```sh
pgrep -af "qemu-system.*${HOME}/.hvf/"      # strays, with the state dir in view
du -sh ~/.hvf/*/*/                          # what they cost on disk
```

A **stopped** machine keeps its disks on purpose — that is the whole difference
between `stop` and `destroy` — so `~/.hvf` accumulates multi-gigabyte images for
machines nobody is running. Sweep the ones you are done with; `stop` is not
cleanup.

If you want a machine to survive reboots, put it under a supervisor that knows
it exists — a `--user` systemd unit, or `tinq controller` against a cluster that
holds the desired state. Do not rely on `-daemonize` as a substitute for either.

## Status

Working and exercised:

- `apply` / `destroy`, including re-apply (`Observe` reports `Running`, so it
  will not start a second QEMU against the same state directory)
- Talos boots on KVM (Linux/amd64, `q35` + `-cpu host` + distro OVMF); Talos
  API via `hostForwards`
- Talos boots on HVF (macOS/arm64) — *before this branch, by hand, on an M5
  Max*; cold boot to reachable ~10s. Not re-run since; see the macOS bullet
  below
- Controller mode against a cluster with the CRD installed
- `Destroy` sweeps process + state directory
- `adopt` against a **QEMU node published on a LAN address** — the full ten
  steps to Ready, with the apiserver certificate naming that address and
  `kubectl` reaching it. Both disk refusals fired; a PVC bound onto the
  serial-selected data disk (`/dev/vdc1`). This rehearses everything hardware
  needs except a real NIC and disk serials TinQ did not choose
- **Several VMs, one cluster** on Linux/KVM with Talos v1.14.1: two and three
  control-plane members, cross-node pod traffic, quorum after the loss of the
  owner, and `destroy` of members down to one. The commands and results are in
  `openspec/changes/add-vm-multinode-cluster/evidence.md`

Not yet exercised:

- **Several VMs, one cluster, on macOS.** QEMU's multicast socket on `lo0` has
  not been run there

- **`adopt` against physical hardware.** Nothing in this branch has met a
  machine that is not a VM. The rehearsal above is deliberately as close as a
  VM can get, and the two remaining unknowns are named: a real NIC taking a
  DHCP lease, and real disk serials (some consumer NVMe report none, in which
  case WWID is the fallback and the table shows it)

- **A real cluster, end to end** — *before this branch, by hand, on
  macOS/arm64*. Single-node control plane, Kubernetes v1.36.1 on Talos v1.9.5,
  kernel 6.12.18-talos arm64, containerd 2.0.3, node `Ready`, with Crossplane
  and a real workload serving HTTP on it. ~3 minutes cold. This predates `up`
  and predates the platform abstraction; it is history, not a branch result.

- **`up`, end to end, on macOS/arm64.** Nine bring-ups on an Apple-silicon Mac
  (macOS 26.6, QEMU 11.0.2, HVF) with a v1.13.7 arm64 ISO, `cpu: 4` and
  `dataDisk: 40Gi`: node `Ready`, Kubernetes v1.36.2 on Talos v1.13.7, kernel
  6.18.39-talos arm64, containerd 2.2.6, `local-path` the default StorageClass,
  all pods `Running`, `destroy` leaving only `images` and no `qemu-system`
  process. **Two guest-side facts were checked rather than inferred**, because
  the transcript cannot show either: `kernel.kexec_load_disabled` reads `1` from
  `/proc/sys` inside the *installed* system, and `kexec_core: Starting new
  kernel` appears **zero** times against two `Linux version` banners — the
  firmware-reboot signature, at the `cpu: 4` that used to wedge six times in ten.
  The last four runs are 4/4 at 192–258s; the five before them include the three
  entropy failures described under "Doing it by hand", which is what
  `virtio-rng-pci` fixed. Reliability beyond 4/4 is not claimed.

- **`up`, end to end, on Linux/KVM.** Verified on real hardware with a
  v1.13.7 amd64 ISO and `dataDisk: 40Gi`: node `talos-jzb-cu0` `Ready`,
  Kubernetes v1.36.2 on Talos v1.13.7, kernel 6.18.39-talos, containerd 2.2.6,
  no taints; `local-path` the default StorageClass; a `ReadWriteOnce` PVC with
  no `storageClassName` **bound**; an nginx `Deployment` **Available**; a pod
  mounting that PVC wrote a file to it and read it back, from
  `/dev/vdc1 … xfs … /data`. Talos confirms the OS installed to the disk with
  serial `talos-system` and the user volume `u-local-path-provisioner` on
  `talos-data`. `destroy` left `~/.hvf/` holding only `images`, no
  `qemu-system` process and both ports free. 3.5–4 minutes cold over two runs.
  The second run is the transcript shown above, verbatim; it also bound a PVC
  through the pinned `busybox:1.38.0` helper pod, which wrote and read a file
  on it.

- **`spec.registries`, end to end, on Linux/KVM.** A `distribution` v3.0.0
  registry bound to the host's `127.0.0.1:5000`, an image built with `crane
  append` and pushed there and nowhere else, and a Pod with
  `imagePullPolicy: Always` reaching `Ready` off it inside a v1.13.7 guest —
  which is the only thing that proves both halves, since a `curl` from the host
  proves the registry is up and says nothing about containerd. The generated
  config carried `machine.registries.mirrors` keyed `10.0.2.2:5000`, and the
  guest reached the host's loopback listener at that alias with no forward
  configured. Verified with libslirp on one host; a libslirp that does not
  remap `10.0.2.2` would need the registry bound wider.

Not done yet — stated plainly rather than implied:

- **`stop` and `up` are hardware-verified; the escalation ladder is not.** One
  `up` -> `stop` -> `up` -> `destroy` round trip was run against a real Talos
  v1.13.7 guest. `stop` asked the guest and it powered itself off in 36s — the
  clean rung, not a fallback, since every non-graceful path logs and that run
  was silent. `up` then resumed the stopped node in 1m14s, printing steps 5-7
  as skipped and step 8 as `already bootstrapped (the node refused a second
  one)`; the node came back as the SAME object with an age spanning the stop,
  so etcd survived. What that run did NOT exercise is the escalation: a guest
  that ignores `Shutdown` has never been observed, so SIGTERM -> SIGKILL is
  still only tested against a decoy process. A node in maintenance mode never
  gets the graceful rung by design — it cannot satisfy the mutual TLS, which is
  safe rather than a compromise, since it holds no applied config and nothing
  persistent to corrupt.
- **`spec.powerState` reconciliation is unit-tested, not hardware-exercised.**
  The transition table and the `Synced`/`Ready` split have tests, but the
  controller loop driving a real machine between states — including the
  `Absent -> Running -> Stopped` convergence — has only been run against the
  hook seam. The standalone verbs are what the hardware run covered.
- **`up` is bootstrap only.** It creates a cluster; it never upgrades, scales
  or reconciles one. It is idempotent — re-running resumes from wherever the
  machine already is, which is how a machine halted with `stop` comes back.
- **One stderr line still interleaves with the transcript.** client-go relays
  the API server's `restricted:latest` PodSecurity *warning* during step 10,
  which reads like a failure and is not — the namespace is labelled
  `privileged` and the object is admitted. **The transcript above is a real,
  unedited `up` run**: that line is shown where it actually appears, with a
  two-line annotation under it and nothing removed. (The `extraKernelArgs` hint
  used to interleave too; it now belongs to `apply`, which is the only caller
  that needs it, so it no longer prints during a bring-up.) Suppressing the
  client-go warning means installing a custom `WarningHandler`, which would
  also swallow warnings worth seeing; left visible for now.
- **TCP-only host forwards.** `hostForwards` emits `hostfwd=tcp:` only, so a
  UDP service (QUIC, WebTransport, DNS) has no path from the host. Multi-protocol
  forwards are a small change and not yet made.
- **The "newer ISOs may not boot" warning was macOS-specific, and is now
  narrowed.** The old note here reported v1.13.4 hanging at `executing
  /sbin/init` at 199% CPU with no console and no API; that was observed on
  **macOS/HVF/aarch64**, and it is not a general property of newer Talos.
  **v1.13.7 amd64 is verified to boot and to bring up a full cluster on
  Linux/KVM.** Whether the aarch64/HVF hang persists on current releases is
  untested — see the macOS bullet.
- **No multi-node topology.** One NIC on user-mode networking; no VM-to-VM
  links, so no multi-node cluster and no simulated switch fabric. The QEMU
  backends needed (`socket`/`hubport`) are unprivileged, so this is a modeling
  gap in the resource, not a platform limit.
- **The two hosts differ in one behaviour, and it is guest-side.** Talos reboots
  through kexec after installing; under QEMU on macOS/arm64 that path dies in
  the guest, so `up` sets `kernel.kexec_load_disabled` there and only there.
  Linux/KVM reboots through kexec normally. Both are verified end to end —
  see Status — but a hand-rolled machine config on macOS/arm64 that omits the
  sysctl will wedge roughly six times in ten; see
  [docs/kexec-on-arm64-macos.md](docs/kexec-on-arm64-macos.md).
- **PVC data is disposable.** It lives on `data.qcow2` in the machine's state
  directory and `destroy` takes the whole directory. There is no snapshot, no
  export and no backup.
- **Partial test coverage.** The `platform` package has unit tests — arch
  mapping, accelerator selection, firmware-registry scanning and image-arch
  detection from the kernel's PE header, verified by mutation rather than by
  assertion alone — plus integration tests against the real firmware registry
  and real Talos ISOs when present. The `cluster` package's config generation,
  manifest patching and transcript are unit-tested without a VM; its waits, the
  reboot-mode apply and the kubeconfig retry are only ever proven by a real
  bring-up. The QEMU invocation itself is still verified by running it, which is
  not the same thing.

### Dependencies

TinQ links `siderolabs/talos/pkg/machinery` for the Talos API and config
generator, and `k8s.io/client-go` for the Kubernetes side — no `talosctl`,
`kubectl`, `helm` or `kustomize` on `PATH`, and no container runtime. That is a
real footprint and worth stating rather than burying: 7 direct requires, 79
indirect, 154 modules in the build list. The local-path-provisioner manifest is
vendored into `cluster/` and applied through client-go, so a bring-up makes no
network call of its own beyond what the guest pulls.

## License

MIT — see [LICENSE](LICENSE).
