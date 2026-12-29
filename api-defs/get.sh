#!/usr/bin/env bash
# Write the description Proxmox VE gives of its API into api-defs/pve-apidoc-<version>.json, from Proxmox's own package of it.
#
# A PVE serves the description at /pve-docs/api-viewer/apidoc.js, a script whose first statement sets apiSchema to the tree of every path and what
# each takes and answers. The same file is in the pve-docs package, which is what this fetches: the package of the version asked for, from Proxmox's
# repository, held to the checksum the repository lists for it. What is kept is the tree alone, exactly as it is written there.
#
#   api-defs/get.sh 9.3.1   # write api-defs/pve-apidoc-9.3.1.json, and print the package's checksum
#
# Needs curl, ar and tar.
set -euo pipefail
cd "$(dirname "$0")/.."

version="${1:?give the pve-docs version, e.g. 9.3.1}"
repo="https://download.proxmox.com/debian/pve"
suite="${PVE_DOCS_SUITE:-trixie}"

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

sha256() {
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$1" | cut -d' ' -f1
  else
    shasum -a 256 "$1" | cut -d' ' -f1
  fi
}

echo "==> finding pve-docs ${version} in Proxmox's ${suite} repository..." >&2
curl -sSfL "${repo}/dists/${suite}/pve-no-subscription/binary-amd64/Packages.gz" | gunzip > "$tmp/Packages"
entry="$(awk -v v="$version" '/^Package: pve-docs$/{p=1} p&&/^Version: /{ok=($2==v)} p&&ok&&/^(Filename|SHA256): /{print} /^$/{p=0; ok=0}' "$tmp/Packages")"
file="$(sed -n 's/^Filename: //p' <<<"$entry")"
want="$(sed -n 's/^SHA256: //p' <<<"$entry")"
[ -n "$file" ] && [ -n "$want" ] || { echo "get.sh: the repository has no pve-docs ${version}" >&2; exit 1; }

echo "==> fetching ${file}..." >&2
curl -sSfL "${repo}/${file}" -o "$tmp/pve-docs.deb"
got="$(sha256 "$tmp/pve-docs.deb")"
[ "$got" = "$want" ] || { echo "get.sh: the package's checksum is ${got}, and the repository lists ${want}" >&2; exit 1; }

(cd "$tmp" && ar x pve-docs.deb && tar -xf data.tar.* ./usr/share/pve-docs/api-viewer/apidoc.js)
js="$tmp/usr/share/pve-docs/api-viewer/apidoc.js"

# the script opens with "const apiSchema = [" and the tree ends at the first line that is only "]"
[ "$(head -n 1 "$js")" = "const apiSchema = [" ] || { echo "get.sh: apidoc.js no longer opens by setting apiSchema" >&2; exit 1; }
end="$(awk 'NR>1 && $0=="]" {print NR; exit}' "$js")"
[ -n "$end" ] || { echo "get.sh: apidoc.js has no line that ends apiSchema" >&2; exit 1; }

out="api-defs/pve-apidoc-${version}.json"
{ echo "["; sed -n "2,${end}p" "$js"; } > "$out"
echo "pve-docs ${version}: ${out} (package sha256 ${got})"
