#!/usr/bin/env bash
# Measure v1 build & distribution baseline metrics for M1.0-AC-3.
#
# Modes:
#   manifest  (default) Inspect remote OCI manifests (fast, no blob download)
#             to compute per-env compressed OCI sizes and deduplicated
#             multi-env cumulative pull bytes.
#   build     Run make ctr / vm / dqd for selected single-node envs while
#             sampling TMPDIR peak bytes and wall-clock stage timings.
#
# Usage:
#   bash script/measure_v1_baseline.sh [--mode manifest|build] [--out baseline-v1.json] [--envs e1,e2]
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/.." && pwd)"
REGISTRY="${REGISTRY:-ghcr.io}"
NAMESPACE="${NAMESPACE:-ctrsploit}"

DEFAULT_ENVS=(
    "ubuntu/24.04"
    "runc/v1.5.2"
    "docker/v29.4.1"
    "vul/cve-2026-23111/kernel-6.8.0-79"
    "kubernetes/v1.34.0/containerd/v2.1.4/cluster/master"
    "kubernetes/v1.34.0/containerd/v2.1.4/cluster/worker"
)

MODE="manifest"
OUT_JSON=""
CUSTOM_ENVS=""
CLEANUP_PATHS=()
SAMPLER_PID=""

cleanup() {
    if [[ -n "${SAMPLER_PID}" ]]; then
        kill "${SAMPLER_PID}" 2>/dev/null || true
        wait "${SAMPLER_PID}" 2>/dev/null || true
        SAMPLER_PID=""
    fi
    local path
    for path in "${CLEANUP_PATHS[@]}"; do
        [[ -n "${path}" ]] && rm -rf -- "${path}"
    done
}
trap cleanup EXIT

usage() {
    cat <<'EOF'
Usage: measure_v1_baseline.sh [--mode manifest|build] [--out <json-path>] [--envs <comma-separated>]

Modes:
  manifest   Inspect remote OCI manifests (compressed size & deduplicated pull bytes).
  build      Run make ctr / vm / dqd and sample TMPDIR disk peak + stage timings.
EOF
}

require_cmd() {
    local cmd="${1:?command required}"
    if ! command -v "${cmd}" >/dev/null 2>&1; then
        echo "measure_v1_baseline: required command not found: ${cmd}" >&2
        exit 1
    fi
}

parse_args() {
    while [[ $# -gt 0 ]]; do
        case "$1" in
            --mode)
                MODE="${2:?--mode requires a value}"
                shift 2
                ;;
            --out)
                OUT_JSON="${2:?--out requires a value}"
                shift 2
                ;;
            --envs)
                CUSTOM_ENVS="${2:?--envs requires a value}"
                shift 2
                ;;
            -h|--help)
                usage
                exit 0
                ;;
            *)
                echo "measure_v1_baseline: unknown argument: $1" >&2
                usage >&2
                exit 2
                ;;
        esac
    done
    case "${MODE}" in
        manifest|build) ;;
        *)
            echo "measure_v1_baseline: invalid --mode ${MODE} (expected manifest or build)" >&2
            exit 2
            ;;
    esac
}

env_field() {
    local env_dir="${1:?env_dir required}"
    local key="${2:?key required}"
    local env_file="${REPO_ROOT}/${env_dir}/.env"
    if [[ ! -f "${env_file}" ]]; then
        echo "measure_v1_baseline: missing ${env_file}" >&2
        exit 1
    fi
    sed -n "s/^${key}=//p" "${env_file}" | head -n1 | tr -d '\r"'
}

fetch_manifest_json() {
    local ref="${1:?image ref required}"
    if command -v crane >/dev/null 2>&1; then
        crane manifest --platform linux/amd64 "${ref}"
    else
        docker manifest inspect "${ref}"
    fi
}

measure_manifests() {
    require_cmd jq
    if ! command -v crane >/dev/null 2>&1; then
        require_cmd docker
    fi

    local -a envs=("$@")
    local seen_file records_file
    seen_file="$(mktemp)"
    records_file="$(mktemp)"
    CLEANUP_PATHS+=("${seen_file}" "${records_file}")

    local cumulative_unique=0
    local cumulative_raw=0

    printf '| 环境 | 镜像 | 压缩体积 (MiB) | 新增下载量 (MiB) | 累计唯一拉取 (MiB) |\n'
    printf '| :--- | :--- | ---: | ---: | ---: |\n'

    for env_dir in "${envs[@]}"; do
        local img ver ref raw_manifest layers_json total_bytes added_bytes
        img="$(env_field "${env_dir}" IMAGE)"
        ver="$(env_field "${env_dir}" VERSION)"
        ref="${REGISTRY}/${NAMESPACE}/${img}:${ver}"

        raw_manifest="$(fetch_manifest_json "${ref}")"
        # Handle OCI image index / manifest list by resolving linux/amd64 manifest.
        if jq -e '.manifests != null' >/dev/null 2>&1 <<<"${raw_manifest}"; then
            local digest
            digest="$(jq -r '.manifests[] | select(.platform.architecture=="amd64" and .platform.os=="linux") | .digest' <<<"${raw_manifest}" | head -n1)"
            if [[ -z "${digest}" ]]; then
                echo "measure_v1_baseline: no linux/amd64 manifest in index for ${ref}" >&2
                exit 1
            fi
            raw_manifest="$(fetch_manifest_json "${REGISTRY}/${NAMESPACE}/${img}@${digest}")"
        fi

        layers_json="$(jq -c '[.layers[] | {digest: .digest, size: .size}]' <<<"${raw_manifest}")"
        total_bytes="$(jq '[.[].size] | add // 0' <<<"${layers_json}")"
        added_bytes=0

        while IFS=$'\t' read -r l_digest l_size; do
            [[ -n "${l_digest}" ]] || continue
            if ! grep -qxF "${l_digest}" "${seen_file}"; then
                printf '%s\n' "${l_digest}" >> "${seen_file}"
                added_bytes=$((added_bytes + l_size))
            fi
        done < <(jq -r '.[] | "\(.digest)\t\(.size)"' <<<"${layers_json}")

        cumulative_raw=$((cumulative_raw + total_bytes))
        cumulative_unique=$((cumulative_unique + added_bytes))

        local total_mib added_mib cum_mib
        total_mib="$(awk -v b="${total_bytes}" 'BEGIN { printf "%.1f", b / 1048576 }')"
        added_mib="$(awk -v b="${added_bytes}" 'BEGIN { printf "%.1f", b / 1048576 }')"
        cum_mib="$(awk -v b="${cumulative_unique}" 'BEGIN { printf "%.1f", b / 1048576 }')"

        printf '| `%s` | `%s` | %s | %s | %s |\n' \
            "${env_dir}" "${ref}" "${total_mib}" "${added_mib}" "${cum_mib}"

        jq -n \
            --arg env "${env_dir}" \
            --arg ref "${ref}" \
            --argjson compressed_bytes "${total_bytes}" \
            --argjson incremental_pull_bytes "${added_bytes}" \
            --argjson cumulative_unique_bytes "${cumulative_unique}" \
            --argjson layers "${layers_json}" \
            '{env: $env, ref: $ref, compressed_bytes: $compressed_bytes, incremental_pull_bytes: $incremental_pull_bytes, cumulative_unique_bytes: $cumulative_unique_bytes, layer_count: ($layers | length)}' \
            >> "${records_file}"
    done

    local raw_mib unique_mib
    raw_mib="$(awk -v b="${cumulative_raw}" 'BEGIN { printf "%.1f", b / 1048576 }')"
    unique_mib="$(awk -v b="${cumulative_unique}" 'BEGIN { printf "%.1f", b / 1048576 }')"
    printf '\nTotal raw compressed: %s MiB | Deduplicated cumulative pull: %s MiB\n' "${raw_mib}" "${unique_mib}"

    if [[ -n "${OUT_JSON}" ]]; then
        jq -s \
            --arg generated_at "$(date -u +%Y-%m-%dT%H:%M:%SZ)" \
            --arg mode "${MODE}" \
            --argjson total_raw_bytes "${cumulative_raw}" \
            --argjson total_unique_pull_bytes "${cumulative_unique}" \
            '{generated_at: $generated_at, mode: $mode, total_raw_bytes: $total_raw_bytes, total_unique_pull_bytes: $total_unique_pull_bytes, envs: .}' \
            "${records_file}" > "${OUT_JSON}"
        echo "wrote ${OUT_JSON}"
    fi
}

sample_tmpdir_peak() {
    local watch_dir="${1:?watch_dir required}"
    local peak_file="${2:?peak_file required}"
    local peak=0
    printf '0\n' > "${peak_file}"
    while true; do
        local cur=0
        if [[ -d "${watch_dir}" ]]; then
            cur="$(du -s -B1 "${watch_dir}" 2>/dev/null | awk '{print $1}' || echo 0)"
        fi
        if [[ "${cur}" -gt "${peak}" ]]; then
            peak="${cur}"
            printf '%s\n' "${peak}" > "${peak_file}"
        fi
        sleep 1
    done
}

run_timed_stage() {
    local target="${1:?make target required}"
    local env_dir="${2:?env_dir required}"
    local tmp_dir="${3:-}"
    local t0 t1
    t0="$(date +%s)"
    if [[ -n "${tmp_dir}" ]]; then
        (cd "${REPO_ROOT}" && TMPDIR="${tmp_dir}" make "${target}" ENV="${env_dir}" TIME_STATS=0 >&2)
    else
        (cd "${REPO_ROOT}" && make "${target}" ENV="${env_dir}" TIME_STATS=0 >&2)
    fi
    t1="$(date +%s)"
    echo $((t1 - t0))
}

measure_builds() {
    require_cmd jq
    require_cmd docker
    require_cmd make

    local -a envs=("$@")
    local records_file
    records_file="$(mktemp)"
    CLEANUP_PATHS+=("${records_file}")

    printf '| 环境 | make ctr (s) | make vm (s) | make dqd (s) | vm.qcow2 (MiB) | TMPDIR 峰值 (MiB) |\n'
    printf '| :--- | ---: | ---: | ---: | ---: | ---: |\n'

    for env_dir in "${envs[@]}"; do
        local tmp_root peak_file t_ctr t_vm t_dqd qcow2_bytes peak_bytes
        tmp_root="$(mktemp -d -t dqd-baseline-tmp-XXXXXX)"
        peak_file="${tmp_root}.peak"
        CLEANUP_PATHS+=("${tmp_root}" "${peak_file}")

        (cd "${REPO_ROOT}" && make clean ENV="${env_dir}" TIME_STATS=0 >&2)
        t_ctr="$(run_timed_stage ctr "${env_dir}")"

        sample_tmpdir_peak "${tmp_root}" "${peak_file}" &
        SAMPLER_PID=$!
        t_vm="$(run_timed_stage vm "${env_dir}" "${tmp_root}")"
        kill "${SAMPLER_PID}" 2>/dev/null || true
        wait "${SAMPLER_PID}" 2>/dev/null || true
        SAMPLER_PID=""

        qcow2_bytes="$(stat -c%s "${REPO_ROOT}/${env_dir}/vm.qcow2" 2>/dev/null || echo 0)"
        peak_bytes="$(cat "${peak_file}" 2>/dev/null || echo 0)"
        t_dqd="$(run_timed_stage dqd "${env_dir}")"
        (cd "${REPO_ROOT}" && make post-clean ENV="${env_dir}" TIME_STATS=0 >&2)
        rm -rf -- "${tmp_root}" "${peak_file}"

        local qcow2_mib peak_mib
        qcow2_mib="$(awk -v b="${qcow2_bytes}" 'BEGIN { printf "%.1f", b / 1048576 }')"
        peak_mib="$(awk -v b="${peak_bytes}" 'BEGIN { printf "%.1f", b / 1048576 }')"

        printf '| `%s` | %s | %s | %s | %s | %s |\n' \
            "${env_dir}" "${t_ctr}" "${t_vm}" "${t_dqd}" "${qcow2_mib}" "${peak_mib}"

        jq -n \
            --arg env "${env_dir}" \
            --argjson ctr_sec "${t_ctr}" \
            --argjson vm_sec "${t_vm}" \
            --argjson dqd_sec "${t_dqd}" \
            --argjson qcow2_bytes "${qcow2_bytes}" \
            --argjson tmpdir_peak_bytes "${peak_bytes}" \
            '{env: $env, ctr_sec: $ctr_sec, vm_sec: $vm_sec, dqd_sec: $dqd_sec, qcow2_bytes: $qcow2_bytes, tmpdir_peak_bytes: $tmpdir_peak_bytes}' \
            >> "${records_file}"
    done

    if [[ -n "${OUT_JSON}" ]]; then
        jq -s \
            --arg generated_at "$(date -u +%Y-%m-%dT%H:%M:%SZ)" \
            --arg mode "${MODE}" \
            '{generated_at: $generated_at, mode: $mode, envs: .}' \
            "${records_file}" > "${OUT_JSON}"
        echo "wrote ${OUT_JSON}"
    fi
}

main() {
    parse_args "$@"
    local -a envs=()
    if [[ -n "${CUSTOM_ENVS}" ]]; then
        IFS=',' read -r -a envs <<< "${CUSTOM_ENVS}"
    else
        envs=("${DEFAULT_ENVS[@]}")
    fi

    if [[ "${MODE}" == "manifest" ]]; then
        measure_manifests "${envs[@]}"
    else
        measure_builds "${envs[@]}"
    fi
}

main "$@"
