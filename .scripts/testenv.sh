#!/usr/bin/env bash
#
# Bring up two throwaway Proxmox VE nodes in virtual machines, set them up with
# what the live tests expect to find, and print the environment they need. The
# nodes are not a cluster: making one of them is what the live tests do.
#
#   eval "$(.scripts/testenv.sh boot)" # start both as their installer left them, export how to log in
#   eval "$(.scripts/testenv.sh up)"   # the same, set up: export PVE_TEST_*
#   .scripts/testenv.sh down           # stop the machines and remove their disks
#   .scripts/testenv.sh logs           # what the machines said and showed, for a failing run
#   .scripts/testenv.sh image          # only install PVE onto a disk for each, for a cache to keep
#
# PVE has no container. What it has is an installer that runs unattended from
# an answer file baked into its disc, so:
#
#   1. the disc is given the answer file below with Proxmox's own tool
#      (proxmox-auto-install-assistant, run in a Debian container), the
#      machine is started from it with one empty disk, and the installer
#      switches the machine off when it is done. That disk is kept, and is all
#      "image" makes. It is done once for a version and node.
#   2. each machine is started from a copy of its disk, with a second, empty
#      disk for the tests of what is made on a node's own disks, and a second
#      network card joined straight to the other's, which the nodes use to
#      reach each other. Each reaches the internet and this machine through
#      its first.
#
# This script only does what the tests cannot do through PVE's own API, which
# is run the machine. "boot" stops there: the PVE has its root user and
# nothing else, and making its guests, storage and backup jobs is the live
# tests' job. "up" runs the same steps (acceptance/setup) itself, for anything
# else that wants a PVE that is ready.
#
# Beside them runs a throwaway Proxmox Backup Server, which the live tests add
# as a storage: pbs-mcp's own, from its test environment, so pbs-mcp is needed
# beside this repository (or where PVE_TEST_PBS_REPO says). It runs in Docker,
# and the nodes reach it through this machine.
#
# It needs qemu-system-x86_64, qemu-img, curl, docker and go.
#
# PVE runs on x86-64. On an x86-64 Linux machine with /dev/kvm the machine runs
# at full speed. Anywhere else, an Arm Mac among them, it is emulated, which is
# many times slower.

set -euo pipefail

VERSION="${PVE_TEST_VERSION:-9.3-1}"
ISO_URL="${PVE_TEST_ISO_URL:-https://download.proxmox.com/iso/proxmox-ve_${VERSION}.iso}"
# what Proxmox publishes beside the disc (https://download.proxmox.com/iso/SHA256SUMS), so that what is installed is what Proxmox released. A
# different version needs its own given.
ISO_SHA256="${PVE_TEST_ISO_SHA256:-}"
if [ -z "$ISO_SHA256" ]; then
  case "$VERSION" in
    9.3-1) ISO_SHA256="cc4fc97b9ac3a5712ad5b665195753571923a18e11f5c2ebb113fdc29a50bd36" ;;
  esac
fi

DATA="${PVE_TEST_DATA:-${HOME}/.cache/pve-mcp/testenv}"
RUN="${DATA}/run"
ISO="${DATA}/proxmox-ve_${VERSION}.iso"

# pve1's API is handed on to PORT on this machine, and pve2's to SECOND_PORT, beside the backup server's: pbs-exporter's tests take 18007
PORT="${PVE_TEST_PORT:-18006}"
SECOND_PORT="${PVE_TEST_SECOND_PORT:-18011}"
# the link between the nodes: pve1 sends from LINK_PORT on this machine to the port after it, where pve2 listens, and the other way round
LINK_PORT="${PVE_TEST_LINK_PORT:-18100}"
MEMORY="${PVE_TEST_MEMORY:-4096}"
CPUS="${PVE_TEST_CPUS:-2}"
DISK_SIZE="${PVE_TEST_DISK_SIZE:-32G}"
SPARE_SIZE="${PVE_TEST_SPARE_SIZE:-4G}"
# root's password, of a PVE that lives for one run on this machine
export PVE_TEST_PASSWORD="${PVE_TEST_PASSWORD:-pve-mcp-test}"
# the nodes' names, from the host name each installer is given
NODES=(pve1 pve2)

# the Proxmox Backup Server is pbs-mcp's test one, run under a name and port of this suite's own. A node reaches this machine at 10.0.2.2, QEMU's
# address for the machine it runs on, and the server is on this machine's port
PBS_REPO="${PVE_TEST_PBS_REPO:-$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)/pbs-mcp}"
PBS_PORT="${PVE_TEST_PBS_PORT:-18010}"
PBS_CONTAINER="pve-mcp-pbs"
# both suites back up to it; PVE_TEST_PBS=0 leaves it out, for a PVE wanted without one
PBS="${PVE_TEST_PBS:-1}"

# Proxmox's signing key, held to the checksum its install guide gives, for the container the disc is prepared in
KEYRING_URL="https://enterprise.proxmox.com/debian/proxmox-archive-keyring-trixie.gpg"
KEYRING_SHA256="136673be77aba35dcce385b28737689ad64fd785a797e57897589aed08db6e45"
ASSISTANT_IMAGE="pve-mcp-auto-install-assistant:trixie"

REPO="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"

log() { echo "==> $*" >&2; }
die() { echo "testenv: $*" >&2; exit 1; }

need() {
  local tool
  for tool in "$@"; do
    command -v "$tool" >/dev/null 2>&1 || die "$tool is needed and is not installed"
  done
}

emulated() { ! { [ -w /dev/kvm ] && [ "$(uname -m)" = "x86_64" ]; }; }

# how the machine is run: by the processor itself where that is possible
accel() {
  if emulated; then
    log "no /dev/kvm on an x86-64 machine here: emulating, which is many times slower"
    echo "-accel tcg,thread=multi -cpu max"
  else
    echo "-enable-kvm -cpu host"
  fi
}

# index NODE is the node's place in NODES: 0 for pve1, 1 for pve2.
index() {
  local i
  for i in "${!NODES[@]}"; do
    [ "${NODES[$i]}" = "$1" ] && { echo "$i"; return 0; }
  done
  die "$1 is not one of the nodes: ${NODES[*]}"
}

run_dir() { echo "${RUN}/$1"; }
installed() { echo "${DATA}/installed-${VERSION}-$1.qcow2"; }
port() { if [ "$(index "$1")" = 0 ]; then echo "$PORT"; else echo "$SECOND_PORT"; fi; }

running() {
  local pid
  pid="$(run_dir "$1")/vm.pid"
  [ -f "$pid" ] && kill -0 "$(cat "$pid")" 2>/dev/null
}

# link NODE is the second network card, joined straight to the other node's: what one sends from its port the other takes on its own. Each card has
# an address of its own, as two machines on one network must.
link() {
  local i self other
  i="$(index "$1")"
  self=$((LINK_PORT + i))
  other=$((LINK_PORT + 1 - i))
  echo "-netdev dgram,id=link,local.type=inet,local.host=127.0.0.1,local.port=${self},remote.type=inet,remote.host=127.0.0.1,remote.port=${other} -device virtio-net-pci,netdev=link,mac=52:54:00:00:02:1$((i + 1))"
}

# spare NODE is the node's second disk, empty when the machine starts, which it sees as /dev/vdb.
spare() {
  echo "-drive if=none,id=spare,file=$(run_dir "$1")/spare.qcow2,format=qcow2,discard=unmap -device virtio-blk-pci,drive=spare,serial=pve-mcp-spare"
}

# machine NODE BOOT_DISK [more qemu arguments] - start the node's machine in the background. Its API is handed on to a port on this machine alone.
machine() {
  local node=$1 boot=$2
  shift 2
  local how run
  how="$(accel)"
  run="$(run_dir "$node")"

  mkdir -p "$run"
  # shellcheck disable=SC2086 # how is two or three separate arguments
  qemu-system-x86_64 \
    -name "pve-mcp-test-${node}" -machine q35 $how -m "$MEMORY" -smp "$CPUS" \
    -display none -vga std -serial "file:${run}/console.log" \
    -monitor "unix:${run}/monitor.sock,server,nowait" \
    -netdev "user,id=net0,hostfwd=tcp:127.0.0.1:$(port "$node")-:8006" \
    -device virtio-net-pci,netdev=net0 \
    -drive "if=none,id=boot,file=${boot},format=qcow2,discard=unmap" \
    -device virtio-blk-pci,drive=boot \
    -pidfile "${run}/vm.pid" -daemonize "$@" >"${run}/qemu.log" 2>&1 || die "${node}'s machine would not start: $(cat "${run}/qemu.log")"
}

# stop_machine NODE [SECONDS] - wait that long for the node's machine to switch itself off, then switch it off.
stop_machine() {
  local run wait=${2:-0} pid
  run="$(run_dir "$1")"
  [ -f "${run}/vm.pid" ] || return 0
  pid="$(cat "${run}/vm.pid")"

  while [ "$wait" -gt 0 ] && kill -0 "$pid" 2>/dev/null; do
    sleep 1
    wait=$((wait - 1))
  done

  if kill -0 "$pid" 2>/dev/null; then
    kill "$pid" 2>/dev/null || true
    sleep 2
    kill -9 "$pid" 2>/dev/null || true
  fi
  rm -f "${run}/vm.pid"
}

sha256() {
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$1" | cut -d' ' -f1
  else
    shasum -a 256 "$1" | cut -d' ' -f1
  fi
}

fetch_iso() {
  [ -n "$ISO_SHA256" ] || die "PVE_TEST_ISO_SHA256 must hold the checksum Proxmox publishes for the ${VERSION} installer disc"

  if [ ! -f "$ISO" ]; then
    log "fetching the Proxmox VE ${VERSION} installer disc (nearly 2 GB)"
    curl -fL --retry 3 --retry-delay 5 -o "${ISO}.part" "$ISO_URL" >&2
    mv "${ISO}.part" "$ISO"
  fi

  local got
  got="$(sha256 "$ISO")"
  if [ "$got" != "$ISO_SHA256" ]; then
    rm -f "$ISO"
    die "the installer disc is not the one Proxmox published: its checksum is ${got}, want ${ISO_SHA256}. It was removed"
  fi
}

# answer NODE is what the installer is told: a node of that name in example.net, on the disk it is given, with LVM-thin beside the root file system
# as a fresh install has, and the machine switched off when it is done. Every name in it is made up.
answer() {
  cat <<EOF
[global]
keyboard = "en-us"
country = "ca"
fqdn = "$1.example.net"
mailto = "root@example.net"
timezone = "UTC"
root-password = "${PVE_TEST_PASSWORD}"
reboot-on-error = false
reboot-mode = "power-off"

[network]
source = "from-dhcp"

[disk-setup]
filesystem = "ext4"
disk-list = ["vda"]
EOF
}

# prepare_iso NODE writes the node's installer disc with its answer file in it. Proxmox's tool for that runs on Debian, from Proxmox's own
# repository, so it is run in a container: x86-64 Debian, which an Arm machine's docker runs emulated.
prepare_iso() {
  local work="${DATA}/work/$1"
  rm -rf "$work"
  mkdir -p "$work"
  answer "$1" > "${work}/answer.toml"

  if ! docker image inspect "$ASSISTANT_IMAGE" >/dev/null 2>&1; then
    log "building the container Proxmox's auto-install assistant runs in"
    docker build --platform linux/amd64 -t "$ASSISTANT_IMAGE" - >&2 <<EOF
FROM mirror.gcr.io/library/debian:trixie-slim
ARG DEBIAN_FRONTEND=noninteractive
RUN apt-get update -qq && apt-get install -y -qq --no-install-recommends curl ca-certificates \\
    && curl -fsSL ${KEYRING_URL} -o /usr/share/keyrings/proxmox-archive-keyring.gpg \\
    && echo "${KEYRING_SHA256}  /usr/share/keyrings/proxmox-archive-keyring.gpg" | sha256sum -c - \\
    && printf 'Types: deb\\nURIs: http://download.proxmox.com/debian/pve\\nSuites: trixie\\nComponents: pve-no-subscription\\nSigned-By: /usr/share/keyrings/proxmox-archive-keyring.gpg\\n' > /etc/apt/sources.list.d/pve.sources \\
    && apt-get update -qq && apt-get install -y -qq --no-install-recommends proxmox-auto-install-assistant xorriso \\
    && rm -rf /var/lib/apt/lists/*
EOF
  fi

  log "writing the answer file into the installer disc"
  # the folder is shared with the container as itself, which is under the home folder, the one docker on a Mac shares by default
  docker run --rm --platform linux/amd64 -v "${DATA}:${DATA}" -w "$work" "$ASSISTANT_IMAGE" sh -c \
    "proxmox-auto-install-assistant validate-answer answer.toml && proxmox-auto-install-assistant prepare-iso '${ISO}' --fetch-from iso --answer-file answer.toml --tmp '${work}' --output '${work}/auto.iso'" >&2 ||
    die "the answer file could not be written into the installer disc"
}

# image - install PVE onto a disk for each node, once for a version. The nodes that have none are installed side by side.
image() {
  need qemu-system-x86_64 qemu-img curl docker
  mkdir -p "$DATA"

  local node missing=()
  for node in "${NODES[@]}"; do
    if [ -f "$(installed "$node")" ]; then
      log "Proxmox VE ${VERSION} is already installed on $(installed "$node")"
    else
      missing+=("$node")
    fi
  done
  [ "${#missing[@]}" -eq 0 ] && return 0
  for node in "${NODES[@]}"; do
    running "$node" && die "a test machine is already running: .scripts/testenv.sh down"
  done

  fetch_iso
  rm -rf "$RUN"
  for node in "${missing[@]}"; do
    prepare_iso "$node"
    qemu-img create -q -f qcow2 "${DATA}/installing-${node}.qcow2" "$DISK_SIZE"
    log "installing Proxmox VE ${VERSION} as ${node} from its prepared disc: the machine switches itself off when it is done"
    machine "$node" "${DATA}/installing-${node}.qcow2" -cdrom "${DATA}/work/${node}/auto.iso" -boot order=d
  done

  # an emulated machine takes many times as long
  local within=$((30 * 60)) disk
  emulated && within=$((180 * 60))
  for node in "${missing[@]}"; do
    disk="${DATA}/installing-${node}.qcow2"
    stop_machine "$node" "$within"

    # a disk the installer wrote to holds gigabytes, and one it did not holds next to nothing; the file's own size is the first actual-size given
    if [ "$(qemu-img info --output=json "$disk" | sed -n 's/.*"actual-size": \([0-9]*\).*/\1/p' | head -1)" -lt $((1024 * 1024 * 1024)) ]; then
      logs || true
      rm -f "$disk"
      die "Proxmox VE ${VERSION} could not be installed as ${node}: the disk is nearly empty"
    fi
    mv "$disk" "$(installed "$node")"
  done
  rm -rf "${DATA}/work"
  if [ "${PVE_TEST_KEEP_ISO:-1}" != "1" ]; then
    rm -f "$ISO"
  fi
  log "Proxmox VE ${VERSION} is installed for ${missing[*]}"
}

# pbs NAME... - run pbs-mcp's test environment, for this suite's server.
pbs() {
  PBS_TEST_CONTAINER="$PBS_CONTAINER" PBS_TEST_PORT="$PBS_PORT" "${PBS_REPO}/.scripts/testenv.sh" "$@"
}

# pbs_exports is what the live tests need of the Proxmox Backup Server, from what pbs-mcp's test environment printed: where pbs-mcp is, where this
# machine and the nodes reach the server, its fingerprint, and the token pbs-mcp signs in with to make what the nodes back up with.
pbs_exports() {
  local fingerprint token
  fingerprint="$(sed -n "s/^export PBS_TEST_FINGERPRINT='\\(.*\\)'$/\\1/p" "${RUN}/pbs.env")"
  token="$(sed -n "s/^export PBS_TEST_TOKEN='\\(.*\\)'$/\\1/p" "${RUN}/pbs.env")"
  [ -n "$fingerprint" ] && [ -n "$token" ] || die "pbs-mcp's test environment gave no fingerprint or token: it may be older than this suite needs"

  echo "export PVE_TEST_PBS_REPO='$(cd "$PBS_REPO" && pwd)'"
  echo "export PVE_TEST_PBS_ADDRESS='https://127.0.0.1:${PBS_PORT}'"
  echo "export PVE_TEST_PBS_SERVER='10.0.2.2'"
  echo "export PVE_TEST_PBS_PORT='${PBS_PORT}'"
  echo "export PVE_TEST_PBS_FINGERPRINT='${fingerprint}'"
  echo "export PVE_TEST_PBS_TOKEN='${token}'"
}

# start HOW - start both machines and the Proxmox Backup Server, unless PVE_TEST_PBS=0, and wait for them: HOW is "wait", which leaves the nodes as
# their installer left them, or "provision", which sets them up.
start() {
  local how=$1 node run pbs_pid=""
  need qemu-system-x86_64 qemu-img go
  if [ "$PBS" = 1 ] && [ ! -x "${PBS_REPO}/.scripts/testenv.sh" ]; then
    die "pbs-mcp is needed beside this repository, for its test Proxmox Backup Server: clone it to ${PBS_REPO}, set PVE_TEST_PBS_REPO, or leave the server out with PVE_TEST_PBS=0"
  fi
  down
  image

  mkdir -p "$RUN"
  if [ "$PBS" = 1 ]; then
    log "starting a Proxmox Backup Server with pbs-mcp's test environment, beside the nodes"
    (umask 077 && pbs up > "${RUN}/pbs.env" 2> "${RUN}/pbs.log") &
    pbs_pid=$!
  fi

  for node in "${NODES[@]}"; do
    run="$(run_dir "$node")"
    mkdir -p "$run"
    # the installed disk is never written to: the machine runs on a copy that holds only what changed, so every run starts from the same PVE
    qemu-img create -q -f qcow2 -b "$(installed "$node")" -F qcow2 "${run}/boot.qcow2"
    qemu-img create -q -f qcow2 "${run}/spare.qcow2" "$SPARE_SIZE"

    log "starting Proxmox VE ${VERSION} as ${node}"
    # shellcheck disable=SC2046 # the link and the spare disk are several separate arguments
    machine "$node" "${run}/boot.qcow2" -boot order=c $(link "$node") $(spare "$node")
  done

  local within=10m
  emulated && within=60m

  # the lines this prints are the environment, and are all that goes to stdout
  if ! (cd "$REPO" && go run ./acceptance/testpve "$how" -server "https://127.0.0.1:$(port pve1)" -second "https://127.0.0.1:$(port pve2)" -within "$within" -timeout 90m); then
    logs || true
    die "Proxmox VE did not come up, or could not be set up: the machines are left running to be looked at, and .scripts/testenv.sh down removes them"
  fi
  if [ -z "$pbs_pid" ]; then
    log "the test PVE is up: pve1 at https://127.0.0.1:$(port pve1) and pve2 at https://127.0.0.1:$(port pve2)"
    return
  fi

  if ! wait "$pbs_pid"; then
    logs || true
    die "the Proxmox Backup Server did not come up: .scripts/testenv.sh down removes it with the machines"
  fi
  pbs_exports
  log "the test PVE is up: pve1 at https://127.0.0.1:$(port pve1), pve2 at https://127.0.0.1:$(port pve2), and the backup server on port ${PBS_PORT}"
}

down() {
  local node
  for node in "${NODES[@]}"; do
    stop_machine "$node"
  done
  [ -x "${PBS_REPO}/.scripts/testenv.sh" ] && pbs down
  rm -rf "$RUN"
}

# logs - what QEMU said, and a picture of each machine's screen, which is where an installer or a PVE that will not start says why.
logs() {
  [ -d "$RUN" ] || { log "no test machine has been run"; return 0; }

  local node run file
  for node in "${NODES[@]}"; do
    run="$(run_dir "$node")"
    [ -d "$run" ] || continue

    if running "$node" && command -v nc >/dev/null 2>&1; then
      printf 'screendump %s\n' "${run}/screen.ppm" | nc -U -w 2 "${run}/monitor.sock" >/dev/null 2>&1 || true
      sleep 1
    fi

    for file in qemu.log console.log; do
      if [ -s "${run}/${file}" ]; then
        log "${node}'s ${file}:"
        tail -n 200 "${run}/${file}" >&2
      fi
    done

    # kept beside the installed disks, where "down" leaves them, for a workflow to save from a failed run
    mkdir -p "${DATA}/logs/${node}"
    cp -f "${run}/qemu.log" "${run}/console.log" "${run}/screen.ppm" "${DATA}/logs/${node}/" 2>/dev/null || true
    [ -f "${DATA}/logs/${node}/screen.ppm" ] && log "${node}'s screen is in ${DATA}/logs/${node}/screen.ppm"
  done

  if [ -s "${RUN}/pbs.log" ]; then
    log "the backup server's setup said:"
    tail -n 50 "${RUN}/pbs.log" >&2
    cp -f "${RUN}/pbs.log" "${DATA}/logs/" 2>/dev/null || true
  fi
  return 0
}

case "${1:-up}" in
  boot) start wait ;;
  up) start provision ;;
  down) down ;;
  logs) logs ;;
  image) image ;;
  dir) echo "$DATA" ;; # where the installed disk is kept, for a cache to save
  *)
    die "$1: want boot, up, down, logs, image or dir"
    ;;
esac
