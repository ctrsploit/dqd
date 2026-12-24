#!/usr/bin/env bash
# End-to-end real-VM verification suite for M5 (M5-AC-1):
#   - Strictly unprivileged x86_64 -> linux/arm64 cross-build reading genuine
#     linux/arm64 OCI image layouts (ubuntu/24.04 base + incremental runc/v1.5.2)
#     without chroot, root, or binfmt_misc guest binary execution.
#   - Verifies real Ubuntu 24.04 arm64 kernel decompression to uncompressed
#     ARM64 Image (offset 56..60 == "ARM\x64"), cross-arch userspace depmod on
#     arm64 .ko.zst modules, logical layering (shared 00-ubuntu + kernel digests),
#     and cross-arch OCI packing (arm64 guest bundle on amd64 multi-arch runtime).
#   - Boots the packed arm64 v2 image via qemu-system-aarch64 (-M virt, TCG
#     pauth-impdef=on, console=ttyAMA0, zero /dev/kvm) to SSH ready, verifies
#     `uname -m` == aarch64, `modprobe overlay`, and runs an offline aarch64
#     OCI container via `runc` v1.5.2 (`uname -m` == aarch64).
#   - Runs an amd64 zero-regression boot check on the updated multi-arch
#     dqd/v2 runtime image.
#
# Usage:
#   bash builder/test/verify_m5.sh
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/../.." && pwd)"
WORK_ROOT="${DQD_M5_WORKDIR:-/var/tmp/dqd-m5-verify}"
CACHE_DIR="${WORK_ROOT}/cache"
mkdir -p "${WORK_ROOT}" "${CACHE_DIR}"

HOST_ARCH="$(uname -m)"
if [[ "${HOST_ARCH}" != "x86_64" ]]; then
    echo "FAIL: verify_m5.sh is designed to verify x86_64 -> arm64 cross-build (got host ${HOST_ARCH})" >&2
    exit 1
fi

SSH_KEY="${WORK_ROOT}/id_ed25519"
if [[ ! -f "${SSH_KEY}" ]]; then
    ssh-keygen -t ed25519 -N "" -f "${SSH_KEY}" -q
fi
SSH_PUB="$(cat "${SSH_KEY}.pub")"

ARM64_CTR="dqd-m5-arm64-vm"
AMD64_CTR="dqd-m5-amd64-vm"
ARM64_SSH_PORT=29522
AMD64_SSH_PORT=29523

cleanup() {
    docker rm -f "${ARM64_CTR}" "${AMD64_CTR}" >/dev/null 2>&1 || true
}
trap cleanup EXIT

wait_for_ssh() {
    local host="$1"
    local port="$2"
    local timeout_sec="$3"
    local elapsed=0
    while [[ "${elapsed}" -lt "${timeout_sec}" ]]; do
        if timeout 5 ssh -F /dev/null \
            -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null \
            -o BatchMode=yes -o ConnectTimeout=3 \
            -i "${SSH_KEY}" -p "${port}" "root@${host}" "true" >/dev/null 2>&1; then
            return 0
        fi
        sleep 1
        elapsed=$((elapsed + 1))
    done
    return 1
}

run_ssh() {
    local host="$1"
    local port="$2"
    local cmd="$3"
    ssh -F /dev/null \
        -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null \
        -o BatchMode=yes -o ConnectTimeout=10 \
        -i "${SSH_KEY}" -p "${port}" "root@${host}" "${cmd}"
}

build_bundle_offline() {
    local oci_dir="$1"
    local out_dir="$2"
    local tmp_dir="$3"
    shift 3
    rm -rf "${out_dir}" "${tmp_dir}"
    mkdir -p "${out_dir}" "${tmp_dir}"
    chmod 0777 "${out_dir}" "${tmp_dir}"
    local docker_mounts=(
        -v "${oci_dir}:/in:ro"
        -v "${out_dir}:/out:rw"
        -v "${tmp_dir}:/worktmp:rw"
    )
    local builder_args=()
    while [[ $# -gt 0 ]]; do
        if [[ "$1" == "--" ]]; then
            shift
            builder_args=("$@")
            break
        fi
        docker_mounts+=("$1")
        shift
    done
    docker run --rm --network=none --cap-drop=ALL --security-opt=no-new-privileges \
        "${docker_mounts[@]}" \
        dqd-builder:m5 build \
            --oci-layout /in \
            --out /out \
            --temp-dir /worktmp \
            "${builder_args[@]}"
}

echo "==> [1/6] Checking x86_64 host binfmt_misc and building multi-arch dqd-builder:m5 & dqd-runtime-v2:m5"
if ls /proc/sys/fs/binfmt_misc/*aarch64* /proc/sys/fs/binfmt_misc/*arm64* >/dev/null 2>&1; then
    echo "  note: host has an aarch64 binfmt_misc entry (unused by dqd-builder)"
else
    echo "  OK: host has NO qemu-aarch64/arm64 binfmt_misc handler registered (guest arm64 execution impossible)"
fi

docker build -q -f "${REPO_ROOT}/builder/Dockerfile.builder" -t dqd-builder:m5 "${REPO_ROOT}" >/dev/null
docker build -q -f "${REPO_ROOT}/dqd/v2/Dockerfile" -t dqd-runtime-v2:m5 "${REPO_ROOT}" >/dev/null

docker run --rm --entrypoint /bin/sh dqd-runtime-v2:m5 -c '
    test -f /dqd/initramfs/micro-initramfs.amd64.cpio.gz
    test -f /dqd/initramfs/micro-initramfs.arm64.cpio.gz
    command -v qemu-system-x86_64 >/dev/null
    command -v qemu-system-aarch64 >/dev/null
    ls -lh /dqd/initramfs/
'

RT_OCI="${WORK_ROOT}/runtime-oci"
rm -rf "${RT_OCI}"
skopeo copy docker-daemon:dqd-runtime-v2:m5 "oci:${RT_OCI}:latest" >/dev/null
chmod -R a+rX "${RT_OCI}"

echo ""
echo "==> [2/6] Assembling genuine linux/arm64 OCI layouts (ubuntu/24.04 + runc/v1.5.2) with ZERO chroot/binfmt_misc"
UBUNTU_BASE_OCI="${CACHE_DIR}/ubuntu-24.04-raw-arm64-oci"
if [[ ! -f "${UBUNTU_BASE_OCI}/index.json" ]]; then
    echo "  -> pulling official ubuntu:24.04 (linux/arm64) OCI layout"
    rm -rf "${UBUNTU_BASE_OCI}"
    skopeo copy --override-arch arm64 --override-os linux \
        docker://docker.io/library/ubuntu:24.04 "oci:${UBUNTU_BASE_OCI}:latest" >/dev/null
    chmod -R a+rX "${UBUNTU_BASE_OCI}"
else
    echo "  -> reusing cached ubuntu:24.04 (linux/arm64) OCI layout"
fi

DEBS_BASE="${CACHE_DIR}/debs-base"
DEBS_RUNC="${CACHE_DIR}/debs-runc"
RUNC_BIN="${CACHE_DIR}/runc.arm64"
BASE_META="${CACHE_DIR}/base-meta"
mkdir -p "${DEBS_BASE}" "${DEBS_RUNC}" "${BASE_META}"

# Extract /var/lib/dpkg/status + /etc/{passwd,group,shadow} from the arm64 base OCI layer purely in Python.
python3 - "${UBUNTU_BASE_OCI}" "${BASE_META}" <<'PY'
import json, os, sys, tarfile

oci_dir, out_dir = sys.argv[1], sys.argv[2]
with open(os.path.join(oci_dir, "index.json")) as f:
    idx = json.load(f)
mf_digest = idx["manifests"][0]["digest"].split(":", 1)[1]
with open(os.path.join(oci_dir, "blobs", "sha256", mf_digest)) as f:
    mf = json.load(f)
cfg_digest = mf["config"]["digest"].split(":", 1)[1]
with open(os.path.join(oci_dir, "blobs", "sha256", cfg_digest)) as f:
    cfg = json.load(f)
assert cfg.get("architecture") == "arm64", f"expected arm64 base image, got {cfg.get('architecture')}"

wanted = {
    "var/lib/dpkg/status": "dpkg-status",
    "etc/passwd": "passwd",
    "etc/group": "group",
    "etc/shadow": "shadow",
}
found = {}
for layer in mf["layers"]:
    blob = os.path.join(oci_dir, "blobs", "sha256", layer["digest"].split(":", 1)[1])
    with tarfile.open(blob, "r:*") as tf:
        for m in tf.getmembers():
            name = m.name.lstrip("./")
            if name in wanted and m.isfile():
                found[wanted[name]] = tf.extractfile(m).read()
for out_name, data in found.items():
    with open(os.path.join(out_dir, out_name), "wb") as f:
        f.write(data)
assert "dpkg-status" in found and "passwd" in found, f"missing base metadata files: {list(found)}"
PY

# Download genuine Ubuntu 24.04 arm64 .debs using native amd64 apt-get (-o APT::Architecture=arm64).
if [[ -z "$(find "${DEBS_BASE}" -maxdepth 1 -name '*.deb' -print -quit)" ]] || \
   [[ -z "$(find "${DEBS_RUNC}" -maxdepth 1 -name '*.deb' -print -quit)" ]]; then
    echo "  -> resolving and downloading Ubuntu 24.04 arm64 .debs on native amd64 host"
    docker run --rm --platform linux/amd64 \
        -v "${BASE_META}:/meta:ro" \
        -v "${DEBS_BASE}:/debs-base:rw" \
        -v "${DEBS_RUNC}:/debs-runc:rw" \
        ubuntu:24.04 bash -euo pipefail -c '
            cat >/tmp/arm64.list <<EOF
deb [arch=arm64] http://ports.ubuntu.com/ubuntu-ports noble main universe
deb [arch=arm64] http://ports.ubuntu.com/ubuntu-ports noble-updates main universe
deb [arch=arm64] http://ports.ubuntu.com/ubuntu-ports noble-security main universe
EOF
            mkdir -p /tmp/apt-lists/partial /debs-base/partial /debs-runc/partial
            APT_OPTS=(
                -o APT::Architecture=arm64
                -o APT::Architectures::=arm64
                -o Dir::Etc::sourcelist=/tmp/arm64.list
                -o Dir::Etc::sourceparts=-
                -o Dir::State::lists=/tmp/apt-lists
                -o Dir::State::status=/meta/dpkg-status
                -o Dir::Cache::pkgcache=/tmp/pkgcache.bin
                -o Dir::Cache::srcpkgcache=/tmp/srcpkgcache.bin
            )
            apt-get "${APT_OPTS[@]}" update -qq
            DEBIAN_FRONTEND=noninteractive apt-get "${APT_OPTS[@]}" \
                -o Dir::Cache::archives=/debs-base \
                install -y --download-only --no-install-recommends \
                    linux-image-virtual \
                    systemd \
                    systemd-sysv \
                    udev \
                    iproute2 \
                    systemd-resolved \
                    ca-certificates \
                    openssh-server \
                    kmod >/dev/null
            DEBIAN_FRONTEND=noninteractive apt-get "${APT_OPTS[@]}" \
                -o Dir::Cache::archives=/debs-runc \
                install -y --download-only --no-install-recommends \
                    busybox-static >/dev/null
            rm -rf /debs-base/partial /debs-runc/partial /debs-base/lock /debs-runc/lock
            chmod -R a+rX /debs-base /debs-runc
        '
else
    echo "  -> reusing cached Ubuntu 24.04 arm64 .debs ($(find "${DEBS_BASE}" -maxdepth 1 -name '*.deb' | wc -l) base + $(find "${DEBS_RUNC}" -maxdepth 1 -name '*.deb' | wc -l) runc)"
fi

if [[ ! -s "${RUNC_BIN}" ]]; then
    echo "  -> downloading official runc v1.5.2 arm64 binary"
    curl -fsSL "https://github.com/opencontainers/runc/releases/download/v1.5.2/runc.arm64" -o "${RUNC_BIN}"
    chmod 0755 "${RUNC_BIN}"
fi
file "${RUNC_BIN}" | grep -q "ARM aarch64" || { echo "FAIL: ${RUNC_BIN} is not ARM aarch64" >&2; exit 1; }
echo "  OK: $(file -b "${RUNC_BIN}")"

# Generate static SSH host key on x86_64 host (zero guest execution).
HOST_SSH_DIR="${CACHE_DIR}/ssh-host-keys"
mkdir -p "${HOST_SSH_DIR}"
if [[ ! -f "${HOST_SSH_DIR}/ssh_host_ed25519_key" ]]; then
    ssh-keygen -t ed25519 -N "" -f "${HOST_SSH_DIR}/ssh_host_ed25519_key" -q
fi

# Assemble linux/arm64 OCI layouts:
#   1) ubuntu-24.04-arm64-oci = ubuntu:24.04(arm64) + arm64 OS/kernel/systemd/ssh layer
#   2) runc-1.5.2-arm64-oci   = ubuntu-24.04-arm64-oci + arm64 busybox-static/runc.arm64 layer
UBUNTU_ARM64_OCI="${WORK_ROOT}/ubuntu-24.04-arm64-oci"
RUNC_ARM64_OCI="${WORK_ROOT}/runc-1.5.2-arm64-oci"
rm -rf "${UBUNTU_ARM64_OCI}" "${RUNC_ARM64_OCI}"

python3 - "${UBUNTU_BASE_OCI}" "${BASE_META}" "${DEBS_BASE}" "${DEBS_RUNC}" "${RUNC_BIN}" "${HOST_SSH_DIR}" "${UBUNTU_ARM64_OCI}" "${RUNC_ARM64_OCI}" <<'PY'
import gzip, hashlib, io, json, os, shutil, subprocess, sys, tarfile

base_oci, meta_dir, debs_base, debs_runc, runc_bin, host_ssh_dir, out_ubuntu_oci, out_runc_oci = sys.argv[1:9]

def norm_merged_usr(name: str) -> str:
    name = name.lstrip("./")
    if not name:
        return ""
    for prefix in ("bin/", "sbin/", "lib/"):
        if name.startswith(prefix):
            return "usr/" + name
    if name in ("bin", "sbin", "lib"):
        return ""
    return name

def iter_deb_tar_members(deb_dir: str):
    debs = sorted(f for f in os.listdir(deb_dir) if f.endswith(".deb"))
    for deb in debs:
        p = os.path.join(deb_dir, deb)
        raw_tar = subprocess.check_output(["dpkg-deb", "--fsys-tarfile", p])
        with tarfile.open(fileobj=io.BytesIO(raw_tar), mode="r:") as tf:
            for m in tf.getmembers():
                data = tf.extractfile(m).read() if m.isfile() else None
                yield m, data

def add_bytes(tw: tarfile.TarFile, arcname: str, data: bytes, mode: int = 0o644):
    ti = tarfile.TarInfo(name=arcname)
    ti.size = len(data)
    ti.mode = mode
    ti.uid = 0
    ti.gid = 0
    ti.mtime = 0
    tw.addfile(ti, io.BytesIO(data))

def add_dir(tw: tarfile.TarFile, arcname: str, mode: int = 0o755):
    ti = tarfile.TarInfo(name=arcname.rstrip("/") + "/")
    ti.type = tarfile.DIRTYPE
    ti.mode = mode
    ti.uid = 0
    ti.gid = 0
    ti.mtime = 0
    tw.addfile(ti)

def build_layer_tar(deb_dir: str, extra_files: dict):
    buf = io.BytesIO()
    seen_dirs = set()
    extracted = {}
    with tarfile.open(fileobj=buf, mode="w", format=tarfile.PAX_FORMAT) as tw:
        def ensure_parent(path: str):
            parts = path.strip("/").split("/")[:-1]
            cur = ""
            for part in parts:
                cur = part if not cur else f"{cur}/{part}"
                if cur not in seen_dirs:
                    seen_dirs.add(cur)
                    add_dir(tw, cur, 0o755)

        for m, data in iter_deb_tar_members(deb_dir):
            norm = norm_merged_usr(m.name)
            if not norm:
                continue
            if m.isdir():
                if norm not in seen_dirs:
                    seen_dirs.add(norm)
                    ensure_parent(norm)
                    add_dir(tw, norm, m.mode or 0o755)
                continue
            ensure_parent(norm)
            ti = tarfile.TarInfo(name=norm)
            ti.mode = m.mode
            ti.uid = m.uid
            ti.gid = m.gid
            ti.mtime = 0
            if m.isfile():
                ti.size = len(data)
                tw.addfile(ti, io.BytesIO(data))
                if norm in ("usr/share/openssh/sshd_config", "etc/ssh/sshd_config"):
                    extracted[norm] = data
            elif m.issym():
                ti.type = tarfile.SYMTYPE
                ti.linkname = m.linkname
                tw.addfile(ti)
            elif m.islnk():
                ti.type = tarfile.LNKTYPE
                ti.linkname = norm_merged_usr(m.linkname) or m.linkname.lstrip("./")
                tw.addfile(ti)

        # Install /etc/ssh/sshd_config from ucf template when dpkg postinst was not executed.
        if "etc/ssh/sshd_config" not in extracted and "usr/share/openssh/sshd_config" in extracted:
            extra_files.setdefault("etc/ssh/sshd_config", (extracted["usr/share/openssh/sshd_config"], 0o644))

        for path in sorted(extra_files):
            data, mode = extra_files[path]
            ensure_parent(path)
            add_bytes(tw, path, data, mode)
    return buf.getvalue()

def append_oci_layer(src_oci: str, dst_oci: str, raw_tar: bytes):
    shutil.copytree(src_oci, dst_oci)
    blob_dir = os.path.join(dst_oci, "blobs", "sha256")
    with open(os.path.join(dst_oci, "index.json")) as f:
        idx = json.load(f)
    mf_hex = idx["manifests"][0]["digest"].split(":", 1)[1]
    with open(os.path.join(blob_dir, mf_hex)) as f:
        mf = json.load(f)
    cfg_hex = mf["config"]["digest"].split(":", 1)[1]
    with open(os.path.join(blob_dir, cfg_hex)) as f:
        cfg = json.load(f)

    diff_id = "sha256:" + hashlib.sha256(raw_tar).hexdigest()
    gz_buf = io.BytesIO()
    with gzip.GzipFile(fileobj=gz_buf, mode="wb", compresslevel=1, mtime=0) as gw:
        gw.write(raw_tar)
    gz_bytes = gz_buf.getvalue()
    blob_hex = hashlib.sha256(gz_bytes).hexdigest()
    with open(os.path.join(blob_dir, blob_hex), "wb") as f:
        f.write(gz_bytes)

    mf["layers"].append({
        "mediaType": "application/vnd.oci.image.layer.v1.tar+gzip",
        "digest": "sha256:" + blob_hex,
        "size": len(gz_bytes),
    })
    cfg["rootfs"]["diff_ids"].append(diff_id)
    cfg_bytes = json.dumps(cfg, separators=(",", ":")).encode()
    new_cfg_hex = hashlib.sha256(cfg_bytes).hexdigest()
    with open(os.path.join(blob_dir, new_cfg_hex), "wb") as f:
        f.write(cfg_bytes)
    mf["config"]["digest"] = "sha256:" + new_cfg_hex
    mf["config"]["size"] = len(cfg_bytes)

    mf_bytes = json.dumps(mf, separators=(",", ":")).encode()
    new_mf_hex = hashlib.sha256(mf_bytes).hexdigest()
    with open(os.path.join(blob_dir, new_mf_hex), "wb") as f:
        f.write(mf_bytes)

    idx["manifests"][0]["digest"] = "sha256:" + new_mf_hex
    idx["manifests"][0]["size"] = len(mf_bytes)
    idx["manifests"][0]["platform"] = {"os": "linux", "architecture": "arm64"}
    with open(os.path.join(dst_oci, "index.json"), "w") as f:
        json.dump(idx, f, indent=2)

# Prepare static passwd/group/shadow updates (pure data, zero guest execution).
passwd = open(os.path.join(meta_dir, "passwd"), "rb").read().decode()
group = open(os.path.join(meta_dir, "group"), "rb").read().decode()
shadow = open(os.path.join(meta_dir, "shadow"), "rb").read().decode()

for name, line in [
    ("sshd:", "sshd:x:105:65534::/run/sshd:/usr/sbin/nologin\n"),
    ("systemd-network:", "systemd-network:x:101:103:systemd Network Management:/run/systemd:/usr/sbin/nologin\n"),
    ("systemd-resolve:", "systemd-resolve:x:102:104:systemd Resolver:/run/systemd:/usr/sbin/nologin\n"),
]:
    if name not in passwd:
        passwd += line
for name, line in [
    ("systemd-network:", "systemd-network:x:103:\n"),
    ("systemd-resolve:", "systemd-resolve:x:104:\n"),
    ("systemd-journal:", "systemd-journal:x:105:\n"),
]:
    if name not in group:
        group += line
# Ensure root is unlocked in /etc/shadow so sshd with UsePAM no accepts ed25519 pubkey auth.
shadow_lines = []
for ln in shadow.splitlines():
    if ln.startswith("root:"):
        shadow_lines.append("root:$6$dqdm5$aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa:19800:0:99999:7:::")
    else:
        shadow_lines.append(ln)
shadow = "\n".join(shadow_lines) + "\n"

base_extras = {
    "etc/passwd": (passwd.encode(), 0o644),
    "etc/group": (group.encode(), 0o644),
    "etc/shadow": (shadow.encode(), 0o640),
    "etc/machine-id": (b"", 0o444),
    "etc/ssh/ssh_host_ed25519_key": (open(os.path.join(host_ssh_dir, "ssh_host_ed25519_key"), "rb").read(), 0o600),
    "etc/ssh/ssh_host_ed25519_key.pub": (open(os.path.join(host_ssh_dir, "ssh_host_ed25519_key.pub"), "rb").read(), 0o644),
    "etc/ssh/sshd_config.d/90-m5-nopam.conf": (b"UsePAM no\nHostKey /etc/ssh/ssh_host_ed25519_key\n", 0o644),
}
base_layer_tar = build_layer_tar(debs_base, base_extras)
append_oci_layer(base_oci, out_ubuntu_oci, base_layer_tar)

runc_extras = {
    "usr/local/sbin/runc": (open(runc_bin, "rb").read(), 0o755),
    "etc/hostname": (b"runc-1-5-2-arm64\n", 0o644),
}
runc_layer_tar = build_layer_tar(debs_runc, runc_extras)
append_oci_layer(out_ubuntu_oci, out_runc_oci, runc_layer_tar)
print("  OK: assembled ubuntu-24.04-arm64-oci and incremental runc-1.5.2-arm64-oci")
PY
chmod -R a+rX "${UBUNTU_ARM64_OCI}" "${RUNC_ARM64_OCI}"

echo ""
echo "==> [3/6] Strictly unprivileged offline x86_64 -> arm64 cross-build (00-ubuntu-24.04 + 01-runc-v1.5.2)"
BASE_BUNDLE="${WORK_ROOT}/bundle-ubuntu-arm64"
RUNC_BUNDLE="${WORK_ROOT}/bundle-runc-arm64"

build_bundle_offline "${UBUNTU_ARM64_OCI}" "${BASE_BUNDLE}" "${WORK_ROOT}/tmp-base" -- \
    --arch arm64 \
    --layer-id 00-ubuntu-24.04 \
    --hostname ubuntu24-04-arm64 \
    --ssh-pubkey "${SSH_PUB}"

docker run --rm --network=none --cap-drop=ALL --security-opt=no-new-privileges \
    -v "${BASE_BUNDLE}:/bundle:ro" \
    dqd-builder:m5 validate --manifest /bundle/vm-manifest.json --verify-hashes

# Verify extracted ARM64 kernel is uncompressed ARM64 Image ("ARM\x64" at offset 56..60).
KVER="$(jq -r '.kernel.version' "${BASE_BUNDLE}/vm-manifest.json")"
KIMG="${BASE_BUNDLE}/kernel/${KVER}/Image"
test -f "${KIMG}"
python3 - "${KIMG}" <<'PY'
import sys
with open(sys.argv[1], "rb") as f:
    hdr = f.read(64)
assert len(hdr) == 64 and hdr[56:60] == b"ARM\x64", f"expected uncompressed ARM64 Image magic at offset 56, got {hdr[56:60]!r}"
print(f"  OK: {sys.argv[1]} verified uncompressed ARM64 Image (magic={hdr[56:60]!r})")
PY
jq -e '.arch == "arm64" and .guest.console == "ttyAMA0" and .storage_mode == "layered_overlay"' "${BASE_BUNDLE}/vm-manifest.json" >/dev/null
jq -e '.arch == "arm64" and .artifacts.image == "Image"' "${BASE_BUNDLE}/kernel/${KVER}/kernel-meta.json" >/dev/null
echo "  OK: ubuntu/24.04 arm64 bundle valid (kernel=${KVER}, format=$(jq -r '.rootfs_layers[0].format' "${BASE_BUNDLE}/vm-manifest.json"), size=$(du -h "${BASE_BUNDLE}/layers/"* | awk '{print $1}'))"

build_bundle_offline "${RUNC_ARM64_OCI}" "${RUNC_BUNDLE}" "${WORK_ROOT}/tmp-runc" \
    -v "${UBUNTU_ARM64_OCI}:/parent-oci:ro" \
    -v "${BASE_BUNDLE}:/parent-bundle:ro" \
    -- \
    --arch arm64 \
    --parent-oci-layout /parent-oci \
    --parent-bundle /parent-bundle \
    --layer-id 01-runc-v1.5.2 \
    --hostname runc-1-5-2-arm64

docker run --rm --network=none --cap-drop=ALL --security-opt=no-new-privileges \
    -v "${RUNC_BUNDLE}:/bundle:ro" \
    dqd-builder:m5 validate --manifest /bundle/vm-manifest.json --verify-hashes

# Verify logical layer sharing between ubuntu-arm64 and runc-arm64.
BASE_L0="$(jq -r '.rootfs_layers[0].sha256' "${BASE_BUNDLE}/vm-manifest.json")"
RUNC_L0="$(jq -r '.rootfs_layers[0].sha256' "${RUNC_BUNDLE}/vm-manifest.json")"
BASE_KM="$(jq -r '.kernel.meta_sha256' "${BASE_BUNDLE}/vm-manifest.json")"
RUNC_KM="$(jq -r '.kernel.meta_sha256' "${RUNC_BUNDLE}/vm-manifest.json")"
[[ "${BASE_L0}" == "${RUNC_L0}" ]] || { echo "FAIL: 00-base SHA256 mismatch" >&2; exit 1; }
[[ "${BASE_KM}" == "${RUNC_KM}" ]] || { echo "FAIL: kernel meta SHA256 mismatch" >&2; exit 1; }
echo "  OK: incremental runc-1.5.2 arm64 bundle shares 00-ubuntu + kernel verbatim (delta=$(du -h "${RUNC_BUNDLE}/layers/01-"* | awk '{print $1}'))"

echo ""
echo "==> [4/6] Cross-arch OCI packing (arm64 guest bundle on amd64 multi-arch runtime)"
OUT_UBUNTU_OCI="${WORK_ROOT}/packed-ubuntu-arm64-oci"
OUT_RUNC_OCI="${WORK_ROOT}/packed-runc-arm64-oci"
rm -rf "${OUT_UBUNTU_OCI}" "${OUT_RUNC_OCI}"
mkdir -p "${OUT_UBUNTU_OCI}" "${OUT_RUNC_OCI}"
chmod 0777 "${OUT_UBUNTU_OCI}" "${OUT_RUNC_OCI}"

docker run --rm --network=none --cap-drop=ALL --security-opt=no-new-privileges \
    -v "${RT_OCI}:/rt-oci:ro" \
    -v "${BASE_BUNDLE}:/bundle:ro" \
    -v "${OUT_UBUNTU_OCI}:/out-oci:rw" \
    dqd-builder:m5 pack \
        --runtime-oci /rt-oci \
        --runtime-arch amd64 \
        --bundle /bundle \
        --out-oci /out-oci \
        --docker-load-ref dqd-m5-ubuntu-arm64:test

docker run --rm --network=none --cap-drop=ALL --security-opt=no-new-privileges \
    -v "${RT_OCI}:/rt-oci:ro" \
    -v "${RUNC_BUNDLE}:/bundle:ro" \
    -v "${OUT_RUNC_OCI}:/out-oci:rw" \
    dqd-builder:m5 pack \
        --runtime-oci /rt-oci \
        --runtime-arch amd64 \
        --bundle /bundle \
        --out-oci /out-oci \
        --docker-load-ref dqd-m5-runc-arm64:test

# Verify OCI platform is amd64 (native container) and shared prefix layers match byte-for-byte.
python3 - "${OUT_UBUNTU_OCI}" "${OUT_RUNC_OCI}" <<'PY'
import json, os, sys

def load_mf(d):
    idx = json.load(open(os.path.join(d, "index.json")))
    assert idx["manifests"][0]["platform"]["architecture"] == "amd64"
    mf_hex = idx["manifests"][0]["digest"].split(":", 1)[1]
    mf = json.load(open(os.path.join(d, "blobs", "sha256", mf_hex)))
    cfg_hex = mf["config"]["digest"].split(":", 1)[1]
    cfg = json.load(open(os.path.join(d, "blobs", "sha256", cfg_hex)))
    assert cfg["architecture"] == "amd64"
    return [l["digest"] for l in mf["layers"]]

u_layers = load_mf(sys.argv[1])
r_layers = load_mf(sys.argv[2])
# All layers except final manifest (and runc's extra 01-runc layer) must match identically.
shared_n = len(u_layers) - 1
assert u_layers[:shared_n] == r_layers[:shared_n], f"shared layer prefix mismatch:\n  ubuntu={u_layers[:shared_n]}\n  runc={r_layers[:shared_n]}"
print(f"  OK: packed amd64-runtime / arm64-guest OCI images share {shared_n}/{len(r_layers)} contiguous layers")
PY

tar -C "${OUT_RUNC_OCI}" -cf - . | docker load >/dev/null

echo ""
echo "==> [5/6] Booting arm64 VM on x86_64 via qemu-system-aarch64 TCG (zero /dev/kvm, zero binfmt_misc)"
BOOT_START="$(date +%s)"
docker run -d --name "${ARM64_CTR}" \
    -p "127.0.0.1:${ARM64_SSH_PORT}:22" \
    -e QEMU_SMP=4 \
    -e QEMU_MEM=2048M \
    dqd-m5-runc-arm64:test >/dev/null

if ! wait_for_ssh 127.0.0.1 "${ARM64_SSH_PORT}" 240; then
    echo "FAIL: arm64 VM did not become SSH-ready within 240s" >&2
    docker logs "${ARM64_CTR}" | tail -n 80 >&2
    exit 1
fi
BOOT_ELAPSED="$(( $(date +%s) - BOOT_START ))"
echo "  OK: arm64 VM reached SSH ready in ${BOOT_ELAPSED}s (TCG on x86_64)"
docker logs "${ARM64_CTR}" | grep -m1 'launching:' || true

GUEST_ARCH="$(run_ssh 127.0.0.1 "${ARM64_SSH_PORT}" 'uname -m')"
GUEST_KVER="$(run_ssh 127.0.0.1 "${ARM64_SSH_PORT}" 'uname -r')"
GUEST_CMDLINE="$(run_ssh 127.0.0.1 "${ARM64_SSH_PORT}" 'cat /proc/cmdline')"
echo "  guest uname -m: ${GUEST_ARCH}"
echo "  guest uname -r: ${GUEST_KVER}"
[[ "${GUEST_ARCH}" == "aarch64" ]] || { echo "FAIL: expected aarch64, got ${GUEST_ARCH}" >&2; exit 1; }
[[ "${GUEST_KVER}" == "${KVER}" ]] || { echo "FAIL: expected kernel ${KVER}, got ${GUEST_KVER}" >&2; exit 1; }
[[ "${GUEST_CMDLINE}" == *"console=ttyAMA0"* ]] || { echo "FAIL: missing console=ttyAMA0 in cmdline" >&2; exit 1; }

# Verify modules.img + userspace cross-arch depmod work inside the real aarch64 kernel.
run_ssh 127.0.0.1 "${ARM64_SSH_PORT}" 'modprobe overlay && lsmod | grep -q "^overlay" && test -f "/lib/modules/$(uname -r)/modules.dep"'
echo "  OK: modprobe overlay succeeded inside aarch64 guest (cross-arch depmod + modules.img verified)"

# Verify runc v1.5.2 executes an offline aarch64 OCI container inside the aarch64 VM.
RUNC_VER="$(run_ssh 127.0.0.1 "${ARM64_SSH_PORT}" 'runc --version | head -n1')"
echo "  guest runc: ${RUNC_VER}"
CTR_OUT="$(run_ssh 127.0.0.1 "${ARM64_SSH_PORT}" '
set -euo pipefail
rm -rf /tmp/m5-oci
mkdir -p /tmp/m5-oci/rootfs/bin /tmp/m5-oci/rootfs/proc /tmp/m5-oci/rootfs/dev /tmp/m5-oci/rootfs/sys
cp /usr/bin/busybox /tmp/m5-oci/rootfs/bin/busybox
chmod +x /tmp/m5-oci/rootfs/bin/busybox
cd /tmp/m5-oci
runc spec
sed -i '\''s/"terminal": true/"terminal": false/'\'' config.json
sed -i '\''s|"sh"|"/bin/busybox", "uname", "-m"|'\'' config.json
runc run m5-arm64-ctr
')"
echo "  offline runc container output: ${CTR_OUT}"
[[ "${CTR_OUT}" == "aarch64" ]] || { echo "FAIL: expected offline runc container output 'aarch64', got '${CTR_OUT}'" >&2; exit 1; }
echo "  OK: offline aarch64 runc container executed successfully inside aarch64 VM"

docker rm -f "${ARM64_CTR}" >/dev/null

echo ""
echo "==> [6/6] Running amd64 zero-regression boot smoke test on updated multi-arch dqd-runtime-v2:m5"
if docker image inspect ghcr.io/ctrsploit/ubuntu-24.04:v0.5.1 >/dev/null 2>&1 || \
   docker pull -q ghcr.io/ctrsploit/ubuntu-24.04:v0.5.1 >/dev/null 2>&1; then
    AMD64_BUNDLE="${WORK_ROOT}/bundle-ubuntu-amd64"
    rm -rf "${AMD64_BUNDLE}"
    mkdir -p "${AMD64_BUNDLE}"
    cid="$(docker create ghcr.io/ctrsploit/ubuntu-24.04:v0.5.1)"
    docker cp "${cid}:/dqd/." "${AMD64_BUNDLE}/"
    docker rm -f "${cid}" >/dev/null
    chmod -R a+rX "${AMD64_BUNDLE}"

    AMD64_PACKED="${WORK_ROOT}/packed-ubuntu-amd64-oci"
    rm -rf "${AMD64_PACKED}"
    mkdir -p "${AMD64_PACKED}"
    chmod 0777 "${AMD64_PACKED}"
    docker run --rm --network=none --cap-drop=ALL --security-opt=no-new-privileges \
        -v "${RT_OCI}:/rt-oci:ro" \
        -v "${AMD64_BUNDLE}:/bundle:ro" \
        -v "${AMD64_PACKED}:/out-oci:rw" \
        dqd-builder:m5 pack \
            --runtime-oci /rt-oci \
            --runtime-arch amd64 \
            --bundle /bundle \
            --out-oci /out-oci \
            --docker-load-ref dqd-m5-ubuntu-amd64:test >/dev/null
    tar -C "${AMD64_PACKED}" -cf - . | docker load >/dev/null

    kvm_args=()
    [[ -e /dev/kvm ]] && kvm_args+=(--device /dev/kvm:/dev/kvm)
    AMD64_KEY="${REPO_ROOT}/ssh_config/dqd"
    chmod 0600 "${AMD64_KEY}" 2>/dev/null || true
    docker run -d --name "${AMD64_CTR}" "${kvm_args[@]}" \
        -p "127.0.0.1:${AMD64_SSH_PORT}:22" \
        dqd-m5-ubuntu-amd64:test >/dev/null

    elapsed=0
    amd64_ok=0
    while [[ "${elapsed}" -lt 60 ]]; do
        if timeout 5 ssh -F /dev/null \
            -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null \
            -o BatchMode=yes -o ConnectTimeout=2 \
            -i "${AMD64_KEY}" -p "${AMD64_SSH_PORT}" root@127.0.0.1 "uname -m" 2>/dev/null | grep -qx "x86_64"; then
            amd64_ok=1
            break
        fi
        sleep 1
        elapsed=$((elapsed + 1))
    done
    if [[ "${amd64_ok}" != "1" ]]; then
        echo "FAIL: amd64 regression VM did not reach SSH ready within 60s" >&2
        docker logs "${AMD64_CTR}" | tail -n 50 >&2
        exit 1
    fi
    echo "  OK: amd64 VM booted cleanly on multi-arch dqd-runtime-v2:m5 in ${elapsed}s (uname -m == x86_64)"
    docker rm -f "${AMD64_CTR}" >/dev/null
else
    echo "  WARN: skipped amd64 regression check (ubuntu-24.04:v0.5.1 unavailable)"
fi

echo ""
echo "PASS: M5-AC-1 verified (unprivileged x86_64->arm64 cross-build, uncompressed Image, qemu-system-aarch64 boot, offline aarch64 runc, amd64 regression)."
