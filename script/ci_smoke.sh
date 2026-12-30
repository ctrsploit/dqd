#!/usr/bin/env bash
# Pre-push smoke validation for dqd environments (M3.3).
#
# Runs after `make dqd` and before `make push-dqd`:
#   - build-only envs (kernel/*, kubernetes/.../base, dqd/v2, ...):
#       always skip QEMU boot; verify local bundle/kernel-meta, SHA256s, OCI layout,
#       and parent layer reuse config/layout.
#   - bootable single-node envs (os-base, runtime, kubernetes):
#       run static checks first; if /dev/kvm is usable (and mode != offline), boot
#       locally loaded image via `dqd up`, wait `dqd ready` (agent + V2_READY_PROBES),
#       and run type-specific guest health checks. On failure, dump serial console tail
#       and exit non-zero to block push-dqd.
#   - multi-node cluster envs (*/cluster with master/ + worker/):
#       run static checks on both nodes (+ shared layer check); with /dev/kvm, boot
#       master + worker together and wait for `kubectl get nodes` all Ready.
#   - without /dev/kvm (standard GitHub-hosted runners):
#       automatically degrade to static manifest/hash/OCI/reuse validation and record
#       the degradation reason in GITHUB_STEP_SUMMARY without false-positive failures.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="${REPO_ROOT:-$(cd "${SCRIPT_DIR}/.." && pwd)}"

CI_SMOKE_ENABLE="${CI_SMOKE_ENABLE:-1}"
CI_SMOKE_MODE="${CI_SMOKE_MODE:-auto}" # auto | kvm | offline
CI_SMOKE_KVM_DEVICE="${CI_SMOKE_KVM_DEVICE:-/dev/kvm}"
CI_SMOKE_SINGLE_TIMEOUT="${CI_SMOKE_SINGLE_TIMEOUT:-}"
CI_SMOKE_CLUSTER_TIMEOUT="${CI_SMOKE_CLUSTER_TIMEOUT:-180}"
CI_SMOKE_DQD_BIN="${CI_SMOKE_DQD_BIN:-}"
CI_SMOKE_SUMMARY_FILE="${CI_SMOKE_SUMMARY_FILE:-${GITHUB_STEP_SUMMARY:-}}"
CI_SMOKE_SKIP_REUSE="${CI_SMOKE_SKIP_REUSE:-0}"
CI_SMOKE_LOG_TAIL="${CI_SMOKE_LOG_TAIL:-80}"

FORCE_CLUSTER=0
CLASSIFY_ONLY=0
ENV_DIR=""

usage() {
    cat <<'EOF'
Usage: script/ci_smoke.sh [--mode auto|kvm|offline] [--cluster] [--classify] <env-dir>
EOF
}

while [[ $# -gt 0 ]]; do
    case "$1" in
        --mode)
            CI_SMOKE_MODE="${2:?--mode requires auto|kvm|offline}"
            shift 2
            ;;
        --cluster)
            FORCE_CLUSTER=1
            shift
            ;;
        --classify)
            CLASSIFY_ONLY=1
            shift
            ;;
        -h|--help)
            usage
            exit 0
            ;;
        -*)
            echo "[ci_smoke] unknown option: $1" >&2
            usage >&2
            exit 2
            ;;
        *)
            ENV_DIR="$1"
            shift
            ;;
    esac
done

if [[ -z "${ENV_DIR}" ]]; then
    echo "[ci_smoke] ENV path is required" >&2
    usage >&2
    exit 2
fi

# Normalize relative env path (strip leading ./ and trailing /)
ENV_DIR="${ENV_DIR#./}"
ENV_DIR="${ENV_DIR%/}"
ENV_ABS="${REPO_ROOT}/${ENV_DIR}"
if [[ ! -d "${ENV_ABS}" ]]; then
    echo "[ci_smoke] environment directory not found: ${ENV_ABS}" >&2
    exit 1
fi

log() {
    echo "[ci_smoke] $*"
}

warn() {
    echo "[ci_smoke] WARN: $*" >&2
}

read_env_key() {
    local file="$1"
    local key="$2"
    [[ -f "${file}" ]] || return 0
    local line
    line="$(grep -E "^${key}=" "${file}" | tail -n 1 || true)"
    [[ -n "${line}" ]] || return 0
    local val="${line#*=}"
    val="${val%\"}"
    val="${val#\"}"
    val="${val%\'}"
    val="${val#\'}"
    val="${val%$'\r'}"
    printf '%s' "${val}"
}

classify_env() {
    local rel="$1"
    local abs="${REPO_ROOT}/${rel}"
    local image
    image="$(read_env_key "${abs}/.env" IMAGE)"

    if [[ "${FORCE_CLUSTER}" == "1" ]] || { [[ -z "${image}" && -d "${abs}/master" && -d "${abs}/worker" ]]; }; then
        echo "cluster"
        return 0
    fi
    if [[ ! -f "${abs}/docker-compose.yml" ]]; then
        echo "build-only"
        return 0
    fi
    if [[ "${rel}" == kubernetes/* ]] || grep -qE ':6443\b' "${abs}/docker-compose.yml" 2>/dev/null; then
        echo "kubernetes"
        return 0
    fi
    case "${rel}" in
        docker/*|containerd/*|runc/*|podman/*|buildkit/*|nerdctl/*|cri-o/*|cri-dockerd/*|crun/*|youki/*|gvisor/*|kata-containers/*|nvidia-container-toolkit/*)
            echo "runtime"
            return 0
            ;;
    esac
    echo "os-base"
}

ENV_CLASS="$(classify_env "${ENV_DIR}")"
if [[ "${CLASSIFY_ONLY}" == "1" ]]; then
    echo "${ENV_CLASS}"
    exit 0
fi

if [[ "${CI_SMOKE_ENABLE}" == "0" || "${CI_SMOKE_ENABLE}" == "false" ]]; then
    log "CI_SMOKE_ENABLE=${CI_SMOKE_ENABLE}; skipping pre-push smoke validation for ${ENV_DIR}"
    exit 0
fi

append_summary() {
    local status="$1"
    local mode="$2"
    local detail="$3"
    [[ -n "${CI_SMOKE_SUMMARY_FILE}" ]] || return 0
    {
        if [[ ! -s "${CI_SMOKE_SUMMARY_FILE}" ]] || ! grep -q '^### Pre-Push Smoke Validation' "${CI_SMOKE_SUMMARY_FILE}" 2>/dev/null; then
            echo ""
            echo "### Pre-Push Smoke Validation"
            echo ""
            echo "| Environment | Class | Mode | Status | Detail |"
            echo "| :--- | :--- | :--- | :--- | :--- |"
        fi
        printf '| `%s` | `%s` | `%s` | %s | %s |\n' "${ENV_DIR}" "${ENV_CLASS}" "${mode}" "${status}" "${detail}"
    } >> "${CI_SMOKE_SUMMARY_FILE}"
}

has_usable_kvm() {
    [[ -r "${CI_SMOKE_KVM_DEVICE}" && -w "${CI_SMOKE_KVM_DEVICE}" ]]
}

resolve_effective_mode() {
    case "${CI_SMOKE_MODE}" in
        auto)
            if has_usable_kvm; then
                echo "kvm"
            else
                echo "offline"
            fi
            ;;
        kvm)
            if ! has_usable_kvm; then
                echo "[ci_smoke] --mode kvm requested but ${CI_SMOKE_KVM_DEVICE} is not readable/writable" >&2
                exit 1
            fi
            echo "kvm"
            ;;
        offline)
            echo "offline"
            ;;
        *)
            echo "[ci_smoke] invalid CI_SMOKE_MODE: ${CI_SMOKE_MODE} (expected auto|kvm|offline)" >&2
            exit 2
            ;;
    esac
}

resolve_dqd_bin() {
    if [[ -n "${CI_SMOKE_DQD_BIN}" ]]; then
        if [[ ! -x "${CI_SMOKE_DQD_BIN}" ]]; then
            echo "[ci_smoke] CI_SMOKE_DQD_BIN is not executable: ${CI_SMOKE_DQD_BIN}" >&2
            exit 1
        fi
        printf '%s' "${CI_SMOKE_DQD_BIN}"
        return 0
    fi
    if [[ -x "${REPO_ROOT}/bin/dqd" ]]; then
        printf '%s' "${REPO_ROOT}/bin/dqd"
        return 0
    fi
    if command -v dqd >/dev/null 2>&1; then
        command -v dqd
        return 0
    fi
    log "building Go dqd CLI (make cli) for KVM smoke verification"
    (cd "${REPO_ROOT}" && make cli >/dev/null)
    if [[ ! -x "${REPO_ROOT}/bin/dqd" ]]; then
        echo "[ci_smoke] failed to build ${REPO_ROOT}/bin/dqd" >&2
        exit 1
    fi
    printf '%s' "${REPO_ROOT}/bin/dqd"
}

run_dqd() {
    local dqd_bin="$1"
    shift
    (cd "${REPO_ROOT}" && "${dqd_bin}" "$@")
}

run_static_checks_single() {
    local rel="$1"
    local abs="${REPO_ROOT}/${rel}"
    local builder v2_mode parent_env shared_data_env kernel_env ci_make_targets
    builder="$(read_env_key "${abs}/.env" BUILDER)"
    v2_mode="$(read_env_key "${abs}/.env" V2_MODE)"
    parent_env="$(read_env_key "${abs}/.env" V2_PARENT_ENV)"
    shared_data_env="$(read_env_key "${abs}/.env" V2_SHARED_DATA_ENV)"
    kernel_env="$(read_env_key "${abs}/.env" V2_KERNEL_ENV)"
    ci_make_targets="$(read_env_key "${abs}/.env" CI_MAKE_TARGETS)"

    if [[ -n "${ci_make_targets}" ]] && ! grep -qE '(^|[[:space:]])(vm|dqd|all)([[:space:]]|$)' <<<"${ci_make_targets}"; then
        log "container-only CI_MAKE_TARGETS (${ci_make_targets}) for ${rel}; skipping VM bundle validation"
        return 0
    fi

    if [[ "${builder}" == "v2" ]]; then
        log "validating v2 bundle, SHA256s, and OCI layout for ${rel} (mode=${v2_mode:-vm})"
        python3 "${SCRIPT_DIR}/v2_audit.py" --repo "${REPO_ROOT}" validate-bundle --env "${rel}"

        if [[ "${CI_SMOKE_SKIP_REUSE}" != "1" && "${v2_mode}" != "kernel" ]]; then
            log "checking V2_PARENT_ENV configuration for ${rel}"
            python3 "${SCRIPT_DIR}/v2_audit.py" --repo "${REPO_ROOT}" check-reuse \
                --env "${rel}" --check-config-only
        fi

        if [[ "${CI_SMOKE_SKIP_REUSE}" != "1" && -n "${parent_env}" ]]; then
            local parent_oci="${REPO_ROOT}/${parent_env}/.v2-oci"
            local target_oci="${abs}/.v2-oci"
            if [[ -f "${parent_oci}/index.json" && -f "${target_oci}/index.json" ]]; then
                log "verifying local OCI layer reuse: ${rel} against ${parent_env}"
                python3 "${SCRIPT_DIR}/v2_audit.py" --repo "${REPO_ROOT}" check-reuse \
                    --manifest-file "${target_oci}" \
                    --parent-manifest-file "${parent_oci}" \
                    --min-shared-layers 1
            fi
        fi

        if [[ "${CI_SMOKE_SKIP_REUSE}" != "1" && -n "${shared_data_env}" ]]; then
            local sd_oci="${REPO_ROOT}/${shared_data_env}/.v2-oci"
            local target_oci="${abs}/.v2-oci"
            if [[ -f "${sd_oci}/index.json" && -f "${target_oci}/index.json" ]]; then
                log "verifying local OCI shared-data layer reuse: ${rel} against ${shared_data_env}"
                python3 "${SCRIPT_DIR}/v2_audit.py" --repo "${REPO_ROOT}" check-reuse \
                    --manifest-file "${target_oci}" \
                    --parent-manifest-file "${sd_oci}" \
                    --min-shared-layers 1
            fi
        fi

        if [[ "${CI_SMOKE_SKIP_REUSE}" != "1" && -n "${kernel_env}" ]]; then
            local k_oci="${REPO_ROOT}/${kernel_env}/.v2-oci"
            local target_oci="${abs}/.v2-oci"
            if [[ -f "${k_oci}/index.json" && -f "${target_oci}/index.json" ]]; then
                log "verifying local OCI kernel layer reuse: ${rel} against ${kernel_env}"
                python3 "${SCRIPT_DIR}/v2_audit.py" --repo "${REPO_ROOT}" check-reuse \
                    --manifest-file "${target_oci}" \
                    --parent-manifest-file "${k_oci}" \
                    --min-shared-layers 1
            fi
        fi
        return 0
    fi

    # Non-v2 (v1 or runtime/builder container image): verify .env has IMAGE & VERSION
    local image version
    image="$(read_env_key "${abs}/.env" IMAGE)"
    version="$(read_env_key "${abs}/.env" VERSION)"
    if [[ -z "${image}" || -z "${version}" ]]; then
        echo "[ci_smoke] ${rel}/.env missing IMAGE or VERSION" >&2
        exit 1
    fi
    if [[ -f "${abs}/docker-compose.yml" && -f "${abs}/vm.qcow2" ]]; then
        log "verified v1 artifact ${rel}/vm.qcow2"
    else
        log "static .env check passed for non-v2 environment ${rel} (${image}:${version})"
    fi
}

expected_kernel_version() {
    local abs="$1"
    local kmeta="${abs}/.v2-bundle/kernel/kernel-meta.json"
    [[ -f "${kmeta}" ]] || return 0
    python3 -c '
import json, sys
data = json.load(open(sys.argv[1], encoding="utf-8"))
print(data.get("version", ""))
' "${kmeta}"
}

dump_serial_logs_single() {
    local dqd_bin="$1"
    local rel="$2"
    warn "--- serial / container logs tail (${rel}) ---"
    run_dqd "${dqd_bin}" logs --tail "${CI_SMOKE_LOG_TAIL}" "${rel}" >&2 || true
    warn "--- end logs (${rel}) ---"
}

dump_serial_logs_cluster() {
    local dqd_bin="$1"
    local rel="$2"
    local svc
    for svc in master worker; do
        warn "--- serial / container logs tail (${rel}/${svc}) ---"
        run_dqd "${dqd_bin}" logs --service "${svc}" --tail "${CI_SMOKE_LOG_TAIL}" "${rel}" >&2 || true
        warn "--- end logs (${rel}/${svc}) ---"
    done
}

run_guest_health_single() {
    local dqd_bin="$1"
    local rel="$2"
    local env_class="$3"
    local expected_kver="$4"
    local guest_path='export PATH="/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin:$PATH"'
    local check_script=""

    case "${env_class}" in
        os-base)
            check_script="set -e
${guest_path}
kver=\$(uname -r)
echo \"guest_uname=\${kver}\"
if [ -n '${expected_kver}' ] && [ \"\${kver}\" != '${expected_kver}' ]; then
    echo \"kernel mismatch: got \${kver}, want ${expected_kver}\" >&2
    exit 1
fi
if ! grep -qE '(^|[[:space:]])(overlay|overlayfs)\$' /proc/filesystems; then
    if ! modprobe overlay 2>/dev/null && ! modprobe overlayfs 2>/dev/null; then
        case \"\${kver}\" in
            2.*|3.[0-9].*|3.1[0-7].*)
                echo \"legacy kernel \${kver}: overlay module not required\"
                ;;
            *)
                echo \"overlay module unavailable on \${kver}\" >&2
                exit 1
                ;;
        esac
    fi
fi
"
            ;;
        runtime)
            local rt_cmd="true"
            case "${rel}" in
                docker/*)     rt_cmd="docker info >/dev/null" ;;
                containerd/*) rt_cmd="ctr version >/dev/null" ;;
                runc/*)       rt_cmd="runc --version >/dev/null" ;;
                podman/*)     rt_cmd="podman info >/dev/null" ;;
                buildkit/*)   rt_cmd="buildctl --version >/dev/null" ;;
                nerdctl/*)    rt_cmd="nerdctl --version >/dev/null" ;;
                cri-o/*)      rt_cmd="crictl version >/dev/null" ;;
                crun/*)       rt_cmd="crun --version >/dev/null" ;;
            esac
            check_script="set -e
${guest_path}
kver=\$(uname -r)
echo \"guest_uname=\${kver}\"
if [ -n '${expected_kver}' ] && [ \"\${kver}\" != '${expected_kver}' ]; then
    echo \"kernel mismatch: got \${kver}, want ${expected_kver}\" >&2
    exit 1
fi
grep -qw overlay /proc/filesystems || modprobe overlay
for d in /var/lib/docker /var/lib/containerd /var/lib/containers; do
    if [ -d \"\${d}\" ]; then
        fstype=\$(findmnt -n -o FSTYPE -T \"\${d}\" 2>/dev/null || df -T \"\${d}\" | awk 'NR==2 {print \$2}')
        echo \"data_mount \${d}=\${fstype}\"
        if [ \"\${fstype}\" != 'ext4' ] && [ \"\${fstype}\" != 'xfs' ]; then
            echo \"unexpected filesystem on \${d}: \${fstype} (expected real ext4/xfs)\" >&2
            exit 1
        fi
    fi
done
${rt_cmd}
"
            ;;
        kubernetes)
            check_script="set -e
${guest_path}
kver=\$(uname -r)
echo \"guest_uname=\${kver}\"
nodes=\$(kubectl get nodes --no-headers)
echo \"\${nodes}\"
[ -n \"\${nodes}\" ]
echo \"\${nodes}\" | grep -qw Ready
if echo \"\${nodes}\" | grep -qw NotReady; then
    echo 'kubernetes node is NotReady' >&2
    exit 1
fi
"
            ;;
        *)
            check_script="uname -a"
            ;;
    esac

    # dqd ssh joins extra args and passes them directly to guest /bin/sh -c (or remote SSH shell).
    run_dqd "${dqd_bin}" ssh "${rel}" "${check_script}"
}

run_kvm_smoke_single() {
    local rel="$1"
    local abs="${REPO_ROOT}/${rel}"
    local env_class="$2"
    local dqd_bin timeout enable_agent expected_kver start_ts elapsed

    dqd_bin="$(resolve_dqd_bin)"
    enable_agent="$(read_env_key "${abs}/.env" V2_ENABLE_AGENT)"
    if [[ -n "${CI_SMOKE_SINGLE_TIMEOUT}" ]]; then
        timeout="${CI_SMOKE_SINGLE_TIMEOUT}"
    elif [[ "${env_class}" == "kubernetes" ]]; then
        timeout="120"
    elif [[ "${enable_agent}" == "true" || "${enable_agent}" == "1" ]]; then
        timeout="30"
    else
        timeout="90"
    fi
    expected_kver="$(expected_kernel_version "${abs}")"

    local up_args=(up)
    if [[ -f "${abs}/docker-compose.kvm.yml" ]]; then
        up_args+=(--kvm true)
    fi
    up_args+=("${rel}")

    start_ts="${SECONDS}"
    cleanup_single() {
        run_dqd "${dqd_bin}" down "${rel}" >/dev/null 2>&1 || true
    }
    trap cleanup_single EXIT

    log "starting ${rel} with KVM (class=${env_class}, timeout=${timeout}s)"
    if ! run_dqd "${dqd_bin}" "${up_args[@]}"; then
        dump_serial_logs_single "${dqd_bin}" "${rel}"
        append_summary "FAILED" "kvm" "dqd up failed"
        exit 1
    fi

    log "waiting for ${rel} readiness (timeout=${timeout}s)"
    if ! run_dqd "${dqd_bin}" ready --timeout "${timeout}s" --interval 1s "${rel}"; then
        warn "${rel} failed readiness check within ${timeout}s"
        dump_serial_logs_single "${dqd_bin}" "${rel}"
        append_summary "FAILED" "kvm" "ready check timed out or failed (${timeout}s)"
        exit 1
    fi

    log "running ${env_class} guest health checks on ${rel}"
    if ! run_guest_health_single "${dqd_bin}" "${rel}" "${env_class}" "${expected_kver}"; then
        warn "${rel} failed guest health checks"
        dump_serial_logs_single "${dqd_bin}" "${rel}"
        append_summary "FAILED" "kvm" "guest health check failed"
        exit 1
    fi

    elapsed=$((SECONDS - start_ts))
    cleanup_single
    trap - EXIT
    log "PASS: ${rel} (${env_class}) verified with KVM in ${elapsed}s"
    append_summary "PASSED" "kvm" "boot + ready + ${env_class} checks passed (${elapsed}s)"
}

run_kvm_smoke_cluster() {
    local rel="$1"
    local abs="${REPO_ROOT}/${rel}"
    local dqd_bin timeout start_ts deadline elapsed nodes_out ready_count not_ready

    dqd_bin="$(resolve_dqd_bin)"
    timeout="${CI_SMOKE_CLUSTER_TIMEOUT}"
    start_ts="${SECONDS}"
    deadline=$((start_ts + timeout))

    local up_args=(up)
    if [[ -f "${abs}/docker-compose.kvm.yml" ]]; then
        up_args+=(--kvm true)
    fi
    up_args+=("${rel}")

    cleanup_cluster() {
        run_dqd "${dqd_bin}" down "${rel}" >/dev/null 2>&1 || true
    }
    trap cleanup_cluster EXIT

    log "starting cluster ${rel} (master + worker) with KVM (timeout=${timeout}s)"
    if ! run_dqd "${dqd_bin}" "${up_args[@]}"; then
        dump_serial_logs_cluster "${dqd_bin}" "${rel}"
        append_summary "FAILED" "kvm" "cluster dqd up failed"
        exit 1
    fi

    log "waiting for cluster ${rel} readiness (timeout=${timeout}s)"
    if ! run_dqd "${dqd_bin}" ready --timeout "${timeout}s" --interval 3s "${rel}"; then
        warn "cluster ${rel} failed readiness check within ${timeout}s"
        dump_serial_logs_cluster "${dqd_bin}" "${rel}"
        append_summary "FAILED" "kvm" "cluster ready timed out (${timeout}s)"
        exit 1
    fi

    log "checking multi-node kubectl Ready state on ${rel}/master"
    while true; do
        nodes_out="$(run_dqd "${dqd_bin}" ssh "${rel}/master" 'export PATH="/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin:$PATH"; kubectl get nodes --no-headers 2>/dev/null' || true)"
        ready_count="$(printf '%s\n' "${nodes_out}" | awk '$2 == "Ready" {c++} END {print c+0}')"
        not_ready="$(printf '%s\n' "${nodes_out}" | awk 'NF > 0 && $2 != "Ready" {c++} END {print c+0}')"
        if [[ "${ready_count}" -ge 2 && "${not_ready}" -eq 0 ]]; then
            log "all cluster nodes Ready (${ready_count} nodes):"
            printf '%s\n' "${nodes_out}" | sed 's/^/[ci_smoke]   /'
            break
        fi
        if (( SECONDS >= deadline )); then
            warn "cluster ${rel} did not reach >=2 Ready nodes within ${timeout}s"
            warn "last kubectl get nodes output:"
            printf '%s\n' "${nodes_out}" >&2
            dump_serial_logs_cluster "${dqd_bin}" "${rel}"
            append_summary "FAILED" "kvm" "cluster nodes not all Ready within ${timeout}s"
            exit 1
        fi
        sleep 3
    done

    elapsed=$((SECONDS - start_ts))
    cleanup_cluster
    trap - EXIT
    log "PASS: cluster ${rel} verified with KVM in ${elapsed}s"
    append_summary "PASSED" "kvm" "master+worker Ready (${ready_count} nodes, ${elapsed}s)"
}

# ---------------------------------------------------------------------------
# Entrypoint
# ---------------------------------------------------------------------------
log "smoke target=${ENV_DIR} class=${ENV_CLASS} requested_mode=${CI_SMOKE_MODE}"

if [[ "${ENV_CLASS}" == "build-only" ]]; then
    run_static_checks_single "${ENV_DIR}"
    log "PASS: build-only environment ${ENV_DIR} passed static manifest/hash/OCI checks"
    append_summary "PASSED" "build-only" "manifest, SHA256, and OCI layout checks passed (no VM boot required)"
    exit 0
fi

if [[ "${ENV_CLASS}" == "cluster" ]]; then
    run_static_checks_single "${ENV_DIR}/master"
    run_static_checks_single "${ENV_DIR}/worker"
    EFFECTIVE_MODE="$(resolve_effective_mode)"
    if [[ "${EFFECTIVE_MODE}" == "offline" ]]; then
        log "DEGRADED (no ${CI_SMOKE_KVM_DEVICE}): skipped cluster QEMU boot for ${ENV_DIR}; static manifest/hash/OCI/reuse checks passed"
        append_summary "DEGRADED (PASSED)" "offline" "no ${CI_SMOKE_KVM_DEVICE}; skipped QEMU boot, passed static manifest/SHA256/OCI/reuse checks"
        exit 0
    fi
    run_kvm_smoke_cluster "${ENV_DIR}"
    exit 0
fi

# Bootable single-node environment (os-base | runtime | kubernetes)
run_static_checks_single "${ENV_DIR}"
EFFECTIVE_MODE="$(resolve_effective_mode)"
if [[ "${EFFECTIVE_MODE}" == "offline" ]]; then
    log "DEGRADED (no ${CI_SMOKE_KVM_DEVICE}): skipped QEMU boot for ${ENV_DIR}; static manifest/hash/OCI/reuse checks passed"
    append_summary "DEGRADED (PASSED)" "offline" "no ${CI_SMOKE_KVM_DEVICE}; skipped QEMU boot, passed static manifest/SHA256/OCI/reuse checks"
    exit 0
fi

run_kvm_smoke_single "${ENV_DIR}" "${ENV_CLASS}"
