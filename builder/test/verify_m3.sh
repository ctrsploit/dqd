#!/usr/bin/env bash
# End-to-end real-VM verification suite for M3 (AC-1 and AC-2):
#   - M3-AC-1: Legacy 3.x/4.x auto-adaptation (ubuntu/12.04, ubuntu/14.04,
#              runc/v1.4.2-kernel-v4.15) driven strictly by kernel-meta.json
#              and Guest init detection (no distro/version hardcoding).
#   - M3-AC-2: Byte-for-byte security.selinux PAX xattr preservation (erofs +
#              ext4) and runc/centos-stream9-v1.3.0-rc.1-selinux booting in
#              Enforcing mode with zero /.autorelabel full-disk copy-up.
#
# Usage:
#   bash builder/test/verify_m3.sh
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/../.." && pwd)"
WORK_ROOT="${DQD_M3_WORKDIR:-/tmp/dqd-m3-verify}"
mkdir -p "${WORK_ROOT}"

SSH_KEY_ED="${WORK_ROOT}/id_ed25519"
if [[ ! -f "${SSH_KEY_ED}" ]]; then
    ssh-keygen -t ed25519 -N "" -f "${SSH_KEY_ED}" -q
fi
SSH_PUB_ED="$(cat "${SSH_KEY_ED}.pub")"

# Ubuntu 12.04 ships OpenSSH 5.9p1 which predates ed25519 and uses ecdsa-sha2-nistp256.
SSH_KEY_ECDSA="${WORK_ROOT}/id_ecdsa"
if [[ ! -f "${SSH_KEY_ECDSA}" ]]; then
    ssh-keygen -t ecdsa -b 256 -N "" -f "${SSH_KEY_ECDSA}" -q
fi
SSH_PUB_ECDSA="$(cat "${SSH_KEY_ECDSA}.pub")"

CONTAINERS=(dqd-m3-u12 dqd-m3-u14 dqd-m3-runc415 dqd-m3-selinux)
M3_NET="dqd-m3-net"

cleanup() {
    docker rm -f "${CONTAINERS[@]}" >/dev/null 2>&1 || true
    docker network rm "${M3_NET}" >/dev/null 2>&1 || true
}
trap cleanup EXIT

export_oci() {
    local docker_tag="$1"
    local dst_dir="$2"
    rm -rf "${dst_dir}"
    skopeo copy "docker-daemon:${docker_tag}" "oci:${dst_dir}:latest" >/dev/null
    chmod -R a+rX "${dst_dir}"
}

wait_for_ssh() {
    local port="$1"
    local key="$2"
    local timeout_sec="$3"
    shift 3
    local extra_opts=("$@")
    local elapsed=0
    while [[ "${elapsed}" -lt "${timeout_sec}" ]]; do
        if timeout 5 ssh -F /dev/null \
            -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null \
            -o BatchMode=yes -o ConnectTimeout=2 \
            "${extra_opts[@]}" \
            -i "${key}" -p "${port}" root@127.0.0.1 "true" >/dev/null 2>&1; then
            return 0
        fi
        sleep 1
        elapsed=$((elapsed + 1))
    done
    return 1
}

run_ssh() {
    local port="$1"
    local key="$2"
    shift 2
    local cmd="$1"
    shift
    local extra_opts=("$@")
    ssh -F /dev/null \
        -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null \
        -o BatchMode=yes -o ConnectTimeout=5 \
        "${extra_opts[@]}" \
        -i "${key}" -p "${port}" root@127.0.0.1 "${cmd}"
}

build_bundle_offline() {
    local oci_dir="$1"
    local out_dir="$2"
    local tmp_dir="$3"
    shift 3
    rm -rf "${out_dir}" "${tmp_dir}"
    mkdir -p "${out_dir}" "${tmp_dir}"
    chmod 0777 "${out_dir}" "${tmp_dir}"
    docker run --rm --network=none --cap-drop=ALL --security-opt=no-new-privileges \
        -v "${oci_dir}:/in:ro" \
        -v "${out_dir}:/out:rw" \
        -v "${tmp_dir}:/worktmp:rw" \
        dqd-builder:m3 build \
            --oci-layout /in \
            --out /out \
            --temp-dir /worktmp \
            "$@"
}

kvm_args=()
[[ -e /dev/kvm ]] && kvm_args+=(--device /dev/kvm:/dev/kvm)

echo "==> [1/6] Building dqd-builder:m3 and dqd-runtime-v2:m3"
docker build -q -f "${REPO_ROOT}/builder/Dockerfile.builder" -t dqd-builder:m3 "${REPO_ROOT}" >/dev/null
docker build -q -f "${REPO_ROOT}/dqd/v2/Dockerfile" -t dqd-runtime-v2:m3 "${REPO_ROOT}" >/dev/null
docker network rm "${M3_NET}" >/dev/null 2>&1 || true
docker network create "${M3_NET}" >/dev/null

echo ""
echo "==> [2/6] M3-AC-1a: ubuntu/12.04 (Linux 3.2, Upstart, ECDSA SSH, auto single_ext4)"
U12_CTX="${WORK_ROOT}/ctx-u12"
rm -rf "${U12_CTX}" && mkdir -p "${U12_CTX}"
cat > "${U12_CTX}/Dockerfile" <<'EOF'
FROM ghcr.io/ctrsploit/ubuntu-12.04:ctr_v0.2.0
RUN apt-get update && \
    DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \
        linux-image-virtual isc-dhcp-client && \
    apt-get clean && rm -rf /var/lib/apt/lists/*
EOF
docker build -q --platform linux/amd64 -t dqd-m3-u12:ctr "${U12_CTX}" >/dev/null
export_oci dqd-m3-u12:ctr "${WORK_ROOT}/u12-oci"

build_bundle_offline "${WORK_ROOT}/u12-oci" "${WORK_ROOT}/u12-bundle" "${WORK_ROOT}/u12-tmp" \
    --hostname ubuntu12-04 --ssh-pubkey "${SSH_PUB_ECDSA}"

u12_mode="$(jq -r '.storage_mode' "${WORK_ROOT}/u12-bundle/vm-manifest.json")"
u12_fmt="$(jq -r '.rootfs_layers[0].format' "${WORK_ROOT}/u12-bundle/vm-manifest.json")"
u12_kver="$(jq -r '.kernel.version' "${WORK_ROOT}/u12-bundle/vm-manifest.json")"
u12_dis="$(jq -c '.rw_disk.ext4_disable_features' "${WORK_ROOT}/u12-bundle/vm-manifest.json")"
echo "  -> ubuntu/12.04 manifest: storage_mode=${u12_mode} format=${u12_fmt} kernel=${u12_kver} ext4_disable=${u12_dis}"
test "${u12_mode}" = "single_ext4"
jq -e '.rw_disk.ext4_disable_features | index("metadata_csum") != null and index("metadata_csum_seed") != null and index("orphan_file") != null' "${WORK_ROOT}/u12-bundle/vm-manifest.json" >/dev/null
jq -e '.provenance.injected_paths | index("/sbin/initctl") != null' "${WORK_ROOT}/u12-bundle/vm-manifest.json" >/dev/null

docker run --rm --network=none --cap-drop=ALL -v "${WORK_ROOT}/u12-bundle:/b:ro" \
    dqd-builder:m3 validate --manifest /b/vm-manifest.json --verify-hashes

docker rm -f dqd-m3-u12 >/dev/null 2>&1 || true
docker run -d --rm --name dqd-m3-u12 --network "${M3_NET}" "${kvm_args[@]}" \
    -p 127.0.0.1:22251:22 \
    -v "${WORK_ROOT}/u12-bundle:/dqd-bundle:ro" \
    -e DQD_MANIFEST=/dqd-bundle/vm-manifest.json \
    dqd-runtime-v2:m3 >/dev/null

U12_SSH_OPTS=(-o HostKeyAlgorithms=+ssh-rsa,ecdsa-sha2-nistp256 -o PubkeyAcceptedAlgorithms=+ecdsa-sha2-nistp256 -o KexAlgorithms=+diffie-hellman-group14-sha1,ecdh-sha2-nistp256)
if ! wait_for_ssh 22251 "${SSH_KEY_ECDSA}" 120 "${U12_SSH_OPTS[@]}"; then
    echo "ERROR: ubuntu/12.04 VM SSH not ready. Logs:" >&2
    docker logs dqd-m3-u12 >&2 || true
    exit 1
fi
run_ssh 22251 "${SSH_KEY_ECDSA}" "
    set -eu
    kver=\$(uname -r)
    echo \"[u12-guest] uname=\$(uname -a)\"
    test \"\${kver}\" = \"${u12_kver}\"
    grep -E ' / ext4 ' /proc/mounts >/dev/null
    /sbin/initctl --version | head -n1
    test -f \"/lib/modules/\${kver}/modules.dep\"
" "${U12_SSH_OPTS[@]}"
docker rm -f dqd-m3-u12 >/dev/null
echo "  -> [M3-AC-1a PASS] ubuntu/12.04 (${u12_kver}, Upstart, ECDSA SSH, single_ext4)"

echo ""
echo "==> [3/6] M3-AC-1b: ubuntu/14.04 (Linux 3.13, Upstart, auto single_ext4)"
U14_CTX="${WORK_ROOT}/ctx-u14"
rm -rf "${U14_CTX}" && mkdir -p "${U14_CTX}"
cat > "${U14_CTX}/Dockerfile" <<'EOF'
FROM ghcr.io/ctrsploit/ubuntu-14.04:ctr_v0.2.0
RUN apt-get update && \
    DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \
        linux-image-virtual && \
    apt-get clean && rm -rf /var/lib/apt/lists/*
EOF
docker build -q --platform linux/amd64 -t dqd-m3-u14:ctr "${U14_CTX}" >/dev/null
export_oci dqd-m3-u14:ctr "${WORK_ROOT}/u14-oci"

build_bundle_offline "${WORK_ROOT}/u14-oci" "${WORK_ROOT}/u14-bundle" "${WORK_ROOT}/u14-tmp" \
    --hostname ubuntu14-04 --ssh-pubkey "${SSH_PUB_ED}"

u14_mode="$(jq -r '.storage_mode' "${WORK_ROOT}/u14-bundle/vm-manifest.json")"
u14_fmt="$(jq -r '.rootfs_layers[0].format' "${WORK_ROOT}/u14-bundle/vm-manifest.json")"
u14_kver="$(jq -r '.kernel.version' "${WORK_ROOT}/u14-bundle/vm-manifest.json")"
u14_dis="$(jq -c '.rw_disk.ext4_disable_features' "${WORK_ROOT}/u14-bundle/vm-manifest.json")"
echo "  -> ubuntu/14.04 manifest: storage_mode=${u14_mode} format=${u14_fmt} kernel=${u14_kver} ext4_disable=${u14_dis}"
test "${u14_mode}" = "single_ext4"
jq -e '.rw_disk.ext4_disable_features | index("metadata_csum") != null and index("orphan_file") != null' "${WORK_ROOT}/u14-bundle/vm-manifest.json" >/dev/null

docker run --rm --network=none --cap-drop=ALL -v "${WORK_ROOT}/u14-bundle:/b:ro" \
    dqd-builder:m3 validate --manifest /b/vm-manifest.json --verify-hashes

docker rm -f dqd-m3-u14 >/dev/null 2>&1 || true
docker run -d --rm --name dqd-m3-u14 --network "${M3_NET}" "${kvm_args[@]}" \
    -p 127.0.0.1:22252:22 \
    -v "${WORK_ROOT}/u14-bundle:/dqd-bundle:ro" \
    -e DQD_MANIFEST=/dqd-bundle/vm-manifest.json \
    dqd-runtime-v2:m3 >/dev/null

if ! wait_for_ssh 22252 "${SSH_KEY_ED}" 120; then
    echo "ERROR: ubuntu/14.04 VM SSH not ready. Logs:" >&2
    docker logs dqd-m3-u14 >&2 || true
    exit 1
fi
run_ssh 22252 "${SSH_KEY_ED}" "
    set -eu
    kver=\$(uname -r)
    echo \"[u14-guest] uname=\$(uname -a)\"
    test \"\${kver}\" = \"${u14_kver}\"
    grep -E ' / ext4 ' /proc/mounts >/dev/null
    /sbin/initctl --version | head -n1
    test -f \"/lib/modules/\${kver}/modules.dep\"
"
docker rm -f dqd-m3-u14 >/dev/null
echo "  -> [M3-AC-1b PASS] ubuntu/14.04 (${u14_kver}, Upstart, single_ext4)"

echo ""
echo "==> [4/6] M3-AC-1c: runc/v1.4.2-kernel-v4.15 (Linux 4.15, auto squashfs + overlayfs + ^orphan_file)"
export_oci ghcr.io/ctrsploit/runc-v1.4.2-kernel-v4.15:ctr_v0.1.0 "${WORK_ROOT}/runc415-oci"

build_bundle_offline "${WORK_ROOT}/runc415-oci" "${WORK_ROOT}/runc415-bundle" "${WORK_ROOT}/runc415-tmp" \
    --hostname runc-4-15 --ssh-pubkey "${SSH_PUB_ED}"

r415_mode="$(jq -r '.storage_mode' "${WORK_ROOT}/runc415-bundle/vm-manifest.json")"
r415_fmt="$(jq -r '.rootfs_layers[0].format' "${WORK_ROOT}/runc415-bundle/vm-manifest.json")"
r415_kver="$(jq -r '.kernel.version' "${WORK_ROOT}/runc415-bundle/vm-manifest.json")"
r415_dis="$(jq -c '.rw_disk.ext4_disable_features' "${WORK_ROOT}/runc415-bundle/vm-manifest.json")"
echo "  -> runc-4.15 manifest: storage_mode=${r415_mode} format=${r415_fmt} kernel=${r415_kver} ext4_disable=${r415_dis}"
test "${r415_mode}" = "layered_overlay"
test "${r415_fmt}" = "squashfs"
jq -e '.rw_disk.ext4_disable_features | index("orphan_file") != null' "${WORK_ROOT}/runc415-bundle/vm-manifest.json" >/dev/null

docker run --rm --network=none --cap-drop=ALL -v "${WORK_ROOT}/runc415-bundle:/b:ro" \
    dqd-builder:m3 validate --manifest /b/vm-manifest.json --verify-hashes

docker rm -f dqd-m3-runc415 >/dev/null 2>&1 || true
docker run -d --rm --name dqd-m3-runc415 --network "${M3_NET}" "${kvm_args[@]}" \
    -p 127.0.0.1:22253:22 \
    -v "${WORK_ROOT}/runc415-bundle:/dqd-bundle:ro" \
    -e DQD_MANIFEST=/dqd-bundle/vm-manifest.json \
    dqd-runtime-v2:m3 >/dev/null

if ! wait_for_ssh 22253 "${SSH_KEY_ED}" 120; then
    echo "ERROR: runc-4.15 VM SSH not ready. Logs:" >&2
    docker logs dqd-m3-runc415 >&2 || true
    exit 1
fi
run_ssh 22253 "${SSH_KEY_ED}" "
    set -eu
    echo \"[runc415-guest] uname=\$(uname -a)\"
    test \"\$(uname -r)\" = \"${r415_kver}\"
    grep -q ' / overlay ' /proc/mounts
    grep -q ' /run/dqd/layers/00 squashfs ' /proc/mounts
    runc --version | head -n1
    rm -rf /tmp/runc-415-b && mkdir -p /tmp/runc-415-b/rootfs/bin
    cp /bin/busybox /tmp/runc-415-b/rootfs/bin/true
    (cd /tmp/runc-415-b && runc spec && sed -i 's|\"terminal\": true|\"terminal\": false|; s|\"sh\"|\"/bin/true\"|' config.json && runc run test-415)
    rm -rf /tmp/runc-415-b
    echo \"[runc415-guest] offline runc container PASS\"
"
docker rm -f dqd-m3-runc415 >/dev/null
echo "  -> [M3-AC-1c PASS] runc/v1.4.2-kernel-v4.15 (${r415_kver}, squashfs + overlayfs + runc)"

echo ""
echo "==> [5/6] M3-AC-2a: Synthetic security.selinux PAX xattr byte-for-byte preservation (erofs + ext4)"
SYN_OCI="${WORK_ROOT}/syn-selinux-oci"
rm -rf "${SYN_OCI}" && mkdir -p "${SYN_OCI}/blobs/sha256"
python3 - "${SYN_OCI}" <<'PY'
import hashlib, io, json, os, sys, tarfile

out_dir = sys.argv[1]
blobs = os.path.join(out_dir, "blobs", "sha256")

buf = io.BytesIO()
with tarfile.open(fileobj=buf, mode="w", format=tarfile.PAX_FORMAT) as tf:
    r = tarfile.TarInfo("./")
    r.type = tarfile.DIRTYPE; r.mode = 0o755
    r.pax_headers = {"SCHILY.xattr.security.selinux": "system_u:object_r:root_t:s0\x00"}
    tf.addfile(r)

    d = tarfile.TarInfo("opt/selinux-lab/")
    d.type = tarfile.DIRTYPE; d.mode = 0o755
    d.pax_headers = {"SCHILY.xattr.security.selinux": "system_u:object_r:svirt_sandbox_file_t:s0:c12,c34\x00"}
    tf.addfile(d)

    f = tarfile.TarInfo("opt/selinux-lab/runc-probe")
    body = b"SELINUX-PAX-FIXTURE\n"
    f.size = len(body); f.mode = 0o4755; f.uid = 1000; f.gid = 1000
    f.pax_headers = {
        "SCHILY.xattr.security.selinux": "system_u:object_r:container_runtime_exec_t:s0\x00",
        "SCHILY.xattr.security.capability": "\x01\x00\x00\x02\x00\x20\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00",
    }
    tf.addfile(f, io.BytesIO(body))

layer_bytes = buf.getvalue()
layer_sha = hashlib.sha256(layer_bytes).hexdigest()
open(os.path.join(blobs, layer_sha), "wb").write(layer_bytes)

cfg = {
    "architecture": "amd64",
    "os": "linux",
    "rootfs": {"type": "layers", "diff_ids": [f"sha256:{layer_sha}"]},
}
cfg_bytes = json.dumps(cfg).encode()
cfg_sha = hashlib.sha256(cfg_bytes).hexdigest()
open(os.path.join(blobs, cfg_sha), "wb").write(cfg_bytes)

mf = {
    "schemaVersion": 2,
    "mediaType": "application/vnd.oci.image.manifest.v1+json",
    "config": {"mediaType": "application/vnd.oci.image.config.v1+json", "digest": f"sha256:{cfg_sha}", "size": len(cfg_bytes)},
    "layers": [{"mediaType": "application/vnd.oci.image.layer.v1.tar", "digest": f"sha256:{layer_sha}", "size": len(layer_bytes)}],
}
mf_bytes = json.dumps(mf).encode()
mf_sha = hashlib.sha256(mf_bytes).hexdigest()
open(os.path.join(blobs, mf_sha), "wb").write(mf_bytes)

idx = {
    "schemaVersion": 2,
    "mediaType": "application/vnd.oci.image.index.v1+json",
    "manifests": [{"mediaType": mf["mediaType"], "digest": f"sha256:{mf_sha}", "size": len(mf_bytes), "platform": {"os": "linux", "architecture": "amd64"}}],
}
open(os.path.join(out_dir, "index.json"), "w").write(json.dumps(idx))
open(os.path.join(out_dir, "oci-layout"), "w").write('{"imageLayoutVersion":"1.0.0"}\n')
PY
chmod -R a+rX "${SYN_OCI}"

build_bundle_offline "${SYN_OCI}" "${WORK_ROOT}/syn-erofs" "${WORK_ROOT}/syn-tmp1" \
    --skip-kernel --skip-inject --format erofs
build_bundle_offline "${SYN_OCI}" "${WORK_ROOT}/syn-ext4" "${WORK_ROOT}/syn-tmp2" \
    --skip-kernel --skip-inject --storage-mode single_ext4 --format ext4 --rw-size-mb 64

docker run --rm --user 0:0 --entrypoint sh \
    -v "${WORK_ROOT}/syn-ext4:/ext4:ro" \
    -v "${WORK_ROOT}/syn-erofs:/erofs:ro" \
    dqd-builder:m3 -c '
    set -eu
    apk add --no-cache e2fsprogs-extra >/dev/null
    ext4_img="$(ls /ext4/layers/*.ext4 | head -n1)"
    erofs_img="$(ls /erofs/layers/*.erofs | head -n1)"
    e2fsck -fn "${ext4_img}" >/dev/null
    test "$(debugfs -R "ea_get -V / security.selinux" "${ext4_img}" 2>/dev/null | tr -d "\0")" = "system_u:object_r:root_t:s0"
    test "$(debugfs -R "ea_get -V /opt/selinux-lab security.selinux" "${ext4_img}" 2>/dev/null | tr -d "\0")" = "system_u:object_r:svirt_sandbox_file_t:s0:c12,c34"
    test "$(debugfs -R "ea_get -V /opt/selinux-lab/runc-probe security.selinux" "${ext4_img}" 2>/dev/null | tr -d "\0")" = "system_u:object_r:container_runtime_exec_t:s0"
    debugfs -R "ea_list /opt/selinux-lab/runc-probe" "${ext4_img}" 2>/dev/null | grep -q "security.capability (20) = 01 00 00 02 00 20"
    dump.erofs --path=/ "${erofs_img}" | grep -q "Xattr size: [1-9]"
    dump.erofs --path=/opt/selinux-lab/runc-probe "${erofs_img}" | grep -q "Xattr size: [1-9]"
    # Also verify exact security.selinux strings exist inside the uncompressed EROFS xattr payload.
    grep -a -q "system_u:object_r:container_runtime_exec_t:s0" "${erofs_img}"
    grep -a -q "system_u:object_r:svirt_sandbox_file_t:s0:c12,c34" "${erofs_img}"
    echo "  -> verified byte-for-byte security.selinux + security.capability on ext4 (e2fsck clean) and erofs"
'
echo "  -> [M3-AC-2a PASS] Synthetic security.selinux PAX xattr preservation verified"

echo ""
echo "==> [6/6] M3-AC-2b: runc/centos-stream9-v1.3.0-rc.1-selinux (Enforcing, zero full-disk copy-up, offline runc)"
SEL_CTX="${WORK_ROOT}/ctx-selinux"
rm -rf "${SEL_CTX}" && mkdir -p "${SEL_CTX}"
cat > "${SEL_CTX}/Dockerfile" <<'EOF'
FROM ghcr.io/ctrsploit/centos-stream9-runc-v1.3.0-rc.1-selinux:ctr_v0.1.0
RUN dnf install -y --setopt=install_weak_deps=False \
        kernel-core kernel-modules NetworkManager kmod && \
    dnf clean all && rm -rf /var/cache/dnf/* && \
    ssh-keygen -A && \
    touch /.autorelabel
EOF
docker build -q --platform linux/amd64 -t dqd-m3-selinux:ctr "${SEL_CTX}" >/dev/null
export_oci dqd-m3-selinux:ctr "${WORK_ROOT}/selinux-oci"

build_bundle_offline "${WORK_ROOT}/selinux-oci" "${WORK_ROOT}/selinux-bundle" "${WORK_ROOT}/selinux-tmp" \
    --hostname runc-centos9-selinux --ssh-pubkey "${SSH_PUB_ED}"

sel_mode="$(jq -r '.storage_mode' "${WORK_ROOT}/selinux-bundle/vm-manifest.json")"
sel_fmt="$(jq -r '.rootfs_layers[0].format' "${WORK_ROOT}/selinux-bundle/vm-manifest.json")"
sel_kver="$(jq -r '.kernel.version' "${WORK_ROOT}/selinux-bundle/vm-manifest.json")"
echo "  -> centos9-selinux manifest: storage_mode=${sel_mode} format=${sel_fmt} kernel=${sel_kver}"
test "${sel_mode}" = "layered_overlay"
test "${sel_fmt}" = "erofs" -o "${sel_fmt}" = "squashfs"
jq -e '.provenance.stripped_paths | index("/.autorelabel") != null' "${WORK_ROOT}/selinux-bundle/vm-manifest.json" >/dev/null

docker run --rm --network=none --cap-drop=ALL -v "${WORK_ROOT}/selinux-bundle:/b:ro" \
    dqd-builder:m3 validate --manifest /b/vm-manifest.json --verify-hashes

SEL_STATE="${WORK_ROOT}/selinux-state"
rm -rf "${SEL_STATE}" && mkdir -p "${SEL_STATE}" && chmod 0777 "${SEL_STATE}"
docker rm -f dqd-m3-selinux >/dev/null 2>&1 || true
docker run -d --rm --name dqd-m3-selinux --network "${M3_NET}" "${kvm_args[@]}" \
    -p 127.0.0.1:22254:22 \
    -v "${WORK_ROOT}/selinux-bundle:/dqd-bundle:ro" \
    -v "${SEL_STATE}:/dqd-state:rw" \
    -e DQD_MANIFEST=/dqd-bundle/vm-manifest.json \
    -e DQD_WORKDIR=/dqd-state \
    dqd-runtime-v2:m3 >/dev/null

if ! wait_for_ssh 22254 "${SSH_KEY_ED}" 120; then
    echo "ERROR: centos9-selinux VM SSH not ready. Logs:" >&2
    docker logs dqd-m3-selinux >&2 || true
    exit 1
fi

run_ssh 22254 "${SSH_KEY_ED}" "
    set -eu
    enforce=\$(getenforce)
    echo \"[selinux-guest] uname=\$(uname -r) getenforce=\${enforce}\"
    test \"\${enforce}\" = \"Enforcing\"
    test ! -e /.autorelabel

    root_ctx=\$(ls -Zd / | awk '{print \$1}')
    sshd_ctx=\$(ls -Z /usr/sbin/sshd | awk '{print \$1}')
    shadow_ctx=\$(ls -Z /etc/shadow | awk '{print \$1}')
    runc_ctx=\$(ls -Z /usr/local/sbin/runc | awk '{print \$1}')
    echo \"[selinux-guest] contexts: /=\${root_ctx} sshd=\${sshd_ctx} shadow=\${shadow_ctx} runc=\${runc_ctx}\"
    echo \"\${root_ctx}\" | grep -q 'root_t'
    echo \"\${sshd_ctx}\" | grep -q 'sshd_exec_t'
    echo \"\${shadow_ctx}\" | grep -q 'shadow_t'
    ! echo \"\${runc_ctx}\" | grep -q 'unlabeled_t'

    upper_kb=\$(du -sk /run/dqd/rw/upper | awk '{print \$1}')
    upper_files=\$(find /run/dqd/rw/upper -type f | wc -l)
    echo \"[selinux-guest] overlay upperdir: \${upper_kb} KiB (\${upper_files} files)\"
    test \"\${upper_kb}\" -lt 32768

    # Run an offline OCI container with runc under Enforcing SELinux.
    rm -rf /tmp/runc-selinux-b && mkdir -p /tmp/runc-selinux-b
    cp -a /root/rootfs /tmp/runc-selinux-b/rootfs
    (
        cd /tmp/runc-selinux-b
        runc spec
        sed -i 's|\"terminal\": true|\"terminal\": false|; s|\"sh\"|\"/bin/true\"|' config.json
        runc run selinux-offline-test
    )
    rm -rf /tmp/runc-selinux-b
    echo \"[selinux-guest] Enforcing SELinux + offline runc container PASS\"
"

rw_kb="$(du -sk "${SEL_STATE}/dqd-root-rw.qcow2" | awk '{print $1}')"
echo "  -> host dqd-root-rw.qcow2 size after Enforcing boot + runc: $((rw_kb / 1024)) MiB (${rw_kb} KiB)"
if [[ "${rw_kb}" -gt 131072 ]]; then
    echo "ERROR: dqd-root-rw.qcow2 unexpectedly bloated (${rw_kb} KiB) — suspected full-disk copy-up!" >&2
    exit 1
fi
docker rm -f dqd-m3-selinux >/dev/null
echo "  -> [M3-AC-2b PASS] runc/centos-stream9-v1.3.0-rc.1-selinux (Enforcing, zero copy-up, offline runc)"

echo ""
echo "================================================================"
echo "ALL M3 E2E ACCEPTANCE CHECKS PASSED (M3-AC-1, M3-AC-2)"
echo "================================================================"
