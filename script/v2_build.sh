#!/usr/bin/env bash
set -euo pipefail

# Unprivileged rootless v2 build, pack, and push orchestration for Makefile.
# Uses dqd-builder without --privileged, CAP_SYS_ADMIN, docker.sock inside the
# builder container, libguestfs, or virt-sparsify.

ACTION="${1:?action (vm|dqd|push-dqd) is required}"
ENV_DIR="${2:?ENV directory is required}"

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
TOOLCHAIN_DIR="${TOOLCHAIN_DIR:-$(cd "${SCRIPT_DIR}/.." && pwd)}"
TOOLCHAIN_ABS="$(cd "${TOOLCHAIN_DIR}" && pwd)"
ENV_ABS="$(cd "${ENV_DIR}" && pwd)"
ENV_FILE="${ENV_ABS}/.env"

detect_host_arch() {
    case "$(uname -m)" in
        x86_64|amd64) echo "amd64" ;;
        aarch64|arm64) echo "arm64" ;;
        *) echo "amd64" ;;
    esac
}

REGISTRY="${REGISTRY:-ghcr.io}"
NAMESPACE="${NAMESPACE:-ctrsploit}"
DQD_V2_RUNTIME_NAMESPACE="${DQD_V2_RUNTIME_NAMESPACE:-ctrsploit}"
SIZE="${SIZE:-10G}"
PUSH_RETRIES="${PUSH_RETRIES:-3}"
PUSH_RETRY_DELAY="${PUSH_RETRY_DELAY:-10}"
DQD_BUILDER_IMAGE="${DQD_BUILDER_IMAGE:-dqd-builder:local}"
DQD_V2_RUNTIME_IMAGE="${DQD_V2_RUNTIME_IMAGE:-${REGISTRY}/${DQD_V2_RUNTIME_NAMESPACE}/dqd:ctr_v2.0.4}"
DQD_V2_PLAIN_HTTP="${DQD_V2_PLAIN_HTTP:-}"

# Resolve a referenced environment directory (V2_PARENT_ENV, V2_KERNEL_ENV,
# V2_SHARED_DATA_ENV): check CURDIR first (using NAMESPACE), then fall back to
# TOOLCHAIN_ABS (using DQD_V2_RUNTIME_NAMESPACE) so sibling derivative repos
# (TOOLCHAIN_DIR != CURDIR) can inherit upstream bases or kernels directly.
resolve_ref_env() {
    local rel="$1"
    if [[ -d "${rel}" ]]; then
        printf '%s\t%s\n' "$(cd "${rel}" && pwd)" "${NAMESPACE}"
    elif [[ -d "${TOOLCHAIN_ABS}/${rel}" ]]; then
        printf '%s\t%s\n' "$(cd "${TOOLCHAIN_ABS}/${rel}" && pwd)" "${DQD_V2_RUNTIME_NAMESPACE}"
    else
        echo "v2_build.sh: referenced env ${rel} not found under ${PWD} or ${TOOLCHAIN_ABS}" >&2
        exit 1
    fi
}

read_env_key() {
    local file="$1"
    local key="$2"
    if [[ ! -f "${file}" ]]; then
        return 0
    fi
    sed -n "s/^${key}=//p" "${file}" | head -n1 | tr -d '"' | tr -d '\r'
}

V2_ARCH="${V2_ARCH:-$(read_env_key "${ENV_FILE}" V2_ARCH)}"
V2_ARCH="${V2_ARCH:-amd64}"
V2_RUNTIME_ARCH="${V2_RUNTIME_ARCH:-$(detect_host_arch)}"

parse_size_mb() {
    local raw="${1:-10G}"
    local num unit
    if [[ "${raw}" =~ ^([0-9]+)([GgMm]?)$ ]]; then
        num="${BASH_REMATCH[1]}"
        unit="${BASH_REMATCH[2]}"
        case "${unit}" in
            G|g|"") echo $((num * 1024)) ;;
            M|m) echo "${num}" ;;
        esac
    else
        echo "10240"
    fi
}

is_local_registry() {
    local host="${REGISTRY%%:*}"
    [[ "${host}" == "127.0.0.1" || "${host}" == "localhost" || "${DQD_V2_PLAIN_HTTP}" == "1" ]]
}

ensure_builder_image() {
    if [[ "${DQD_BUILDER_IMAGE}" == "dqd-builder:local" ]]; then
        docker build -q -f "${TOOLCHAIN_ABS}/builder/Dockerfile.builder" -t "${DQD_BUILDER_IMAGE}" "${TOOLCHAIN_ABS}" >/dev/null
        return 0
    fi
    if ! docker image inspect "${DQD_BUILDER_IMAGE}" >/dev/null 2>&1; then
        docker pull "${DQD_BUILDER_IMAGE}"
    fi
}

# Run dqd-builder strictly unprivileged: no --privileged, no CAP_SYS_ADMIN, no docker.sock.
# Usage: run_builder_container <offline|net> [docker run args...] -- [dqd-builder args...]
run_builder_container() {
    local mode="$1"
    shift

    local docker_args=(
        --rm
        --cap-drop=ALL
        --security-opt=no-new-privileges
    )
    local uid gid
    uid="$(id -u)"
    gid="$(id -g)"
    if [[ "${uid}" != "0" ]]; then
        docker_args+=(--user "${uid}:${gid}")
    fi

    if [[ "${mode}" == "offline" ]]; then
        docker_args+=(--network=none)
    elif is_local_registry; then
        docker_args+=(--network=host)
    fi

    local builder_args=()
    while [[ $# -gt 0 ]]; do
        if [[ "$1" == "--" ]]; then
            shift
            builder_args=("$@")
            break
        fi
        docker_args+=("$1")
        shift
    done

    docker run "${docker_args[@]}" "${DQD_BUILDER_IMAGE}" "${builder_args[@]}"
}

export_docker_image_oci() {
    local ref="$1"
    local out_dir="$2"
    local platform_arch="${3:-}"

    rm -rf "${out_dir}"
    mkdir -p "${out_dir}"
    local local_arch
    local_arch="$(docker image inspect --format '{{.Architecture}}' "${ref}" 2>/dev/null || true)"
    if [[ -z "${local_arch}" || ( -n "${platform_arch}" && "${local_arch}" != "${platform_arch}" ) ]]; then
        if [[ -n "${platform_arch}" ]]; then
            docker pull --platform "linux/${platform_arch}" "${ref}"
        else
            docker pull "${ref}"
        fi
    fi
    docker save "${ref}" | tar -C "${out_dir}" -xf -
    if [[ ! -f "${out_dir}/oci-layout" ]]; then
        if command -v skopeo >/dev/null 2>&1; then
            rm -rf "${out_dir}"
            skopeo copy "docker-daemon:${ref}" "oci:${out_dir}:latest"
        else
            echo "v2_build.sh: docker save did not emit oci-layout (need Docker >= 25 or skopeo)" >&2
            exit 1
        fi
    fi
}

resolve_registry_auth_args() {
    local -n out_arr="$1"
    if [[ -n "${GITHUB_ACTOR:-}" ]]; then
        out_arr+=(-e "GITHUB_ACTOR=${GITHUB_ACTOR}")
    fi
    if [[ -n "${GITHUB_TOKEN:-}" ]]; then
        out_arr+=(-e "GITHUB_TOKEN=${GITHUB_TOKEN}")
    fi
    if [[ -n "${GHCR_TOKEN:-}" ]]; then
        out_arr+=(-e "GHCR_TOKEN=${GHCR_TOKEN}")
    fi
    if [[ -n "${DQD_REGISTRY_USER:-}" ]]; then
        out_arr+=(-e "DQD_REGISTRY_USER=${DQD_REGISTRY_USER}")
    fi
    if [[ -n "${DQD_REGISTRY_TOKEN:-}" ]]; then
        out_arr+=(-e "DQD_REGISTRY_TOKEN=${DQD_REGISTRY_TOKEN}")
    fi
    local docker_cfg_dir="${DOCKER_CONFIG:-${HOME}/.docker}"
    if [[ -f "${docker_cfg_dir}/config.json" ]]; then
        out_arr+=(-v "${docker_cfg_dir}:/tmp/docker-cfg:ro" -e "DOCKER_CONFIG=/tmp/docker-cfg")
    fi
}

cmd_vm() {
    local image version ctr_version ctr_ref
    image="${IMAGE:-$(read_env_key "${ENV_FILE}" IMAGE)}"
    version="${VERSION:-$(read_env_key "${ENV_FILE}" VERSION)}"
    ctr_version="${V2_CTR_VERSION:-$(read_env_key "${ENV_FILE}" V2_CTR_VERSION)}"
    if [[ -z "${image}" || -z "${version}" ]]; then
        echo "v2_build.sh: IMAGE and VERSION are required in ${ENV_FILE}" >&2
        exit 1
    fi
    ctr_ref="${REGISTRY}/${NAMESPACE}/${image}:ctr_${ctr_version:-${version}}"

    local v2_mode include_debug
    v2_mode="${V2_MODE:-$(read_env_key "${ENV_FILE}" V2_MODE)}"
    include_debug="${V2_KERNEL_INCLUDE_DEBUG:-$(read_env_key "${ENV_FILE}" V2_KERNEL_INCLUDE_DEBUG)}"

    local parent_env shared_data_env kernel_env layer_id storage_mode fmt data_mounts seeded_size_mb hostname ssh_pubkey_file kernel_bundle rw_size_mb enable_agent ready_probes
    parent_env="${V2_PARENT_ENV:-$(read_env_key "${ENV_FILE}" V2_PARENT_ENV)}"
    shared_data_env="${V2_SHARED_DATA_ENV:-$(read_env_key "${ENV_FILE}" V2_SHARED_DATA_ENV)}"
    kernel_env="${V2_KERNEL_ENV:-$(read_env_key "${ENV_FILE}" V2_KERNEL_ENV)}"
    layer_id="${V2_LAYER_ID:-$(read_env_key "${ENV_FILE}" V2_LAYER_ID)}"
    storage_mode="${V2_STORAGE_MODE:-$(read_env_key "${ENV_FILE}" V2_STORAGE_MODE)}"
    fmt="${V2_FORMAT:-$(read_env_key "${ENV_FILE}" V2_FORMAT)}"
    data_mounts="${V2_DATA_MOUNTS:-$(read_env_key "${ENV_FILE}" V2_DATA_MOUNTS)}"
    seeded_size_mb="${V2_SEEDED_DATA_SIZE_MB:-$(read_env_key "${ENV_FILE}" V2_SEEDED_DATA_SIZE_MB)}"
    hostname="${V2_HOSTNAME:-$(read_env_key "${ENV_FILE}" V2_HOSTNAME)}"
    ssh_pubkey_file="${V2_SSH_PUBKEY_FILE:-$(read_env_key "${ENV_FILE}" V2_SSH_PUBKEY_FILE)}"
    kernel_bundle="${V2_KERNEL_BUNDLE:-$(read_env_key "${ENV_FILE}" V2_KERNEL_BUNDLE)}"
    enable_agent="${V2_ENABLE_AGENT:-$(read_env_key "${ENV_FILE}" V2_ENABLE_AGENT)}"
    ready_probes="${V2_READY_PROBES:-$(read_env_key "${ENV_FILE}" V2_READY_PROBES)}"
    rw_size_mb="$(parse_size_mb "${SIZE}")"

    local bundle_dir="${ENV_ABS}/.v2-bundle"
    local work_dir="${ENV_ABS}/.v2-work"
    local ctr_oci_dir="${work_dir}/ctr-oci"
    local tmp_spool="${work_dir}/tmp"

    rm -rf "${bundle_dir}" "${work_dir}"
    mkdir -p "${bundle_dir}" "${ctr_oci_dir}" "${tmp_spool}"

    ensure_builder_image

    echo "[v2] exporting ${ctr_ref} to OCI layout (arch=${V2_ARCH})"
    export_docker_image_oci "${ctr_ref}" "${ctr_oci_dir}" "${V2_ARCH}"

    if [[ "${v2_mode}" == "kernel" ]]; then
        local kb_args=(
            kernel-bundle
            --from-oci /in-oci
            --out /out
            --temp-dir /tmp
            --arch "${V2_ARCH}"
        )
        if [[ -n "${fmt}" ]]; then
            kb_args+=(--format "${fmt}")
        fi
        if [[ "${include_debug}" == "0" || "${include_debug}" == "false" ]]; then
            kb_args+=(--include-debug=false)
        fi
        echo "[v2] extracting standalone Kernel Bundle for ${ENV_DIR} (arch=${V2_ARCH})"
        run_builder_container offline \
            -v "${ctr_oci_dir}:/in-oci:ro" \
            -v "${bundle_dir}:/out" \
            -v "${tmp_spool}:/tmp" \
            -- \
            "${kb_args[@]}"

        echo "[v2] validating standalone kernel-meta.json and artifact SHA256s"
        run_builder_container offline \
            -v "${bundle_dir}:/bundle:ro" \
            -- \
            validate --kernel-meta /bundle/kernel-meta.json --verify-hashes

        rm -rf "${work_dir}"
        return 0
    fi

    local docker_mounts=(
        -v "${ctr_oci_dir}:/in-oci:ro"
        -v "${bundle_dir}:/out"
        -v "${tmp_spool}:/tmp"
    )
    local build_args=(
        build
        --oci-layout /in-oci
        --out /out
        --temp-dir /tmp
        --arch "${V2_ARCH}"
        --rw-size-mb "${rw_size_mb}"
    )

    if [[ -n "${parent_env}" ]]; then
        local parent_abs p_ns
        IFS=$'\t' read -r parent_abs p_ns <<< "$(resolve_ref_env "${parent_env}")"
        local p_image p_version p_ctr_version p_ctr_ref p_dqd_ref
        p_image="$(read_env_key "${parent_abs}/.env" IMAGE)"
        p_version="$(read_env_key "${parent_abs}/.env" VERSION)"
        p_ctr_version="$(read_env_key "${parent_abs}/.env" V2_CTR_VERSION)"
        if [[ -z "${p_image}" || -z "${p_version}" ]]; then
            echo "v2_build.sh: parent ${parent_env}/.env missing IMAGE or VERSION" >&2
            exit 1
        fi
        p_ctr_ref="${REGISTRY}/${p_ns}/${p_image}:ctr_${p_ctr_version:-${p_version}}"
        p_dqd_ref="${REGISTRY}/${p_ns}/${p_image}:${p_version}"

        local parent_oci_dir="${work_dir}/parent-ctr-oci"
        echo "[v2] exporting parent ${p_ctr_ref} for layer slicing (arch=${V2_ARCH})"
        export_docker_image_oci "${p_ctr_ref}" "${parent_oci_dir}" "${V2_ARCH}"

        local parent_bundle_dir="${parent_abs}/.v2-bundle"
        if [[ -f "${parent_bundle_dir}/vm-manifest.json" ]]; then
            echo "[v2] reusing local parent bundle ${parent_bundle_dir}"
        else
            parent_bundle_dir="${work_dir}/parent-bundle"
            mkdir -p "${parent_bundle_dir}"
            echo "[v2] extracting parent v2 bundle from ${p_dqd_ref}"
            if ! docker image inspect "${p_dqd_ref}" >/dev/null 2>&1; then
                docker pull "${p_dqd_ref}"
            fi
            local cid
            cid="$(docker create "${p_dqd_ref}")"
            if ! docker cp "${cid}:/dqd/." "${parent_bundle_dir}/"; then
                docker rm -f "${cid}" >/dev/null 2>&1 || true
                exit 1
            fi
            docker rm -f "${cid}" >/dev/null
            chmod -R a+rX "${parent_bundle_dir}"
        fi

        if [[ -z "${layer_id}" ]]; then
            local parent_layer_count="1"
            if command -v jq >/dev/null 2>&1 && [[ -f "${parent_bundle_dir}/vm-manifest.json" ]]; then
                parent_layer_count="$(jq -r '.rootfs_layers | length' "${parent_bundle_dir}/vm-manifest.json")"
            fi
            layer_id="$(printf '%02d-%s' "${parent_layer_count}" "${image}")"
        fi
        docker_mounts+=(
            -v "${parent_oci_dir}:/parent-oci:ro"
            -v "${parent_bundle_dir}:/parent-bundle:ro"
        )
        build_args+=(
            --parent-oci-layout /parent-oci
            --parent-bundle /parent-bundle
        )
    else
        if [[ -z "${layer_id}" ]]; then
            layer_id="00-${image}"
        fi
        if [[ -z "${ssh_pubkey_file}" ]]; then
            if [[ -f "${PWD}/ssh_config/dqd.pub" ]]; then
                ssh_pubkey_file="${PWD}/ssh_config/dqd.pub"
            elif [[ -f "${TOOLCHAIN_ABS}/ssh_config/dqd.pub" ]]; then
                ssh_pubkey_file="${TOOLCHAIN_ABS}/ssh_config/dqd.pub"
            fi
        fi
    fi

    if [[ -n "${shared_data_env}" ]]; then
        local sd_abs sd_ns sd_bundle_dir
        IFS=$'\t' read -r sd_abs sd_ns <<< "$(resolve_ref_env "${shared_data_env}")"
        sd_bundle_dir="${sd_abs}/.v2-bundle"
        if [[ -f "${sd_bundle_dir}/vm-manifest.json" ]]; then
            echo "[v2] reusing local shared seeded data bundle ${sd_bundle_dir}"
        else
            local sd_image sd_version sd_dqd_ref
            sd_image="$(read_env_key "${sd_abs}/.env" IMAGE)"
            sd_version="$(read_env_key "${sd_abs}/.env" VERSION)"
            if [[ -z "${sd_image}" || -z "${sd_version}" ]]; then
                echo "v2_build.sh: shared data env ${shared_data_env}/.env missing IMAGE or VERSION" >&2
                exit 1
            fi
            sd_dqd_ref="${REGISTRY}/${sd_ns}/${sd_image}:${sd_version}"
            sd_bundle_dir="${work_dir}/shared-data-bundle"
            mkdir -p "${sd_bundle_dir}"
            echo "[v2] extracting shared seeded data bundle from ${sd_dqd_ref}"
            if ! docker image inspect "${sd_dqd_ref}" >/dev/null 2>&1; then
                docker pull "${sd_dqd_ref}"
            fi
            local sdcid
            sdcid="$(docker create "${sd_dqd_ref}")"
            if ! docker cp "${sdcid}:/dqd/." "${sd_bundle_dir}/"; then
                docker rm -f "${sdcid}" >/dev/null 2>&1 || true
                exit 1
            fi
            docker rm -f "${sdcid}" >/dev/null
            chmod -R a+rX "${sd_bundle_dir}"
        fi
        docker_mounts+=(-v "${sd_bundle_dir}:/shared-data-bundle:ro")
        build_args+=(--shared-data-bundle /shared-data-bundle)
    fi

    if [[ -z "${kernel_bundle}" && -n "${kernel_env}" ]]; then
        local k_abs k_ns k_meta k_dir_rel
        IFS=$'\t' read -r k_abs k_ns <<< "$(resolve_ref_env "${kernel_env}")"
        if [[ -f "${k_abs}/.v2-bundle/kernel-meta.json" ]]; then
            kernel_bundle="${k_abs}/.v2-bundle"
            echo "[v2] reusing local standalone kernel bundle ${kernel_bundle}"
        fi
        if [[ -z "${kernel_bundle}" && -f "${k_abs}/.v2-bundle/vm-manifest.json" ]] && command -v jq >/dev/null 2>&1; then
            k_dir_rel="$(jq -r '.kernel.dir // empty' "${k_abs}/.v2-bundle/vm-manifest.json")"
            if [[ -n "${k_dir_rel}" && -f "${k_abs}/.v2-bundle/${k_dir_rel}/kernel-meta.json" ]]; then
                kernel_bundle="${k_abs}/.v2-bundle/${k_dir_rel}"
                echo "[v2] reusing local kernel bundle ${kernel_bundle}"
            fi
        fi
        if [[ -z "${kernel_bundle}" && -d "${k_abs}/.v2-bundle/kernel" ]]; then
            k_meta="$(find "${k_abs}/.v2-bundle/kernel" -maxdepth 2 -name kernel-meta.json | sort | head -n1 || true)"
            if [[ -n "${k_meta}" ]]; then
                kernel_bundle="$(dirname "${k_meta}")"
                echo "[v2] reusing local kernel bundle ${kernel_bundle}"
            fi
        fi
        if [[ -z "${kernel_bundle}" ]]; then
            local k_image k_version k_dqd_ref k_root kcid
            k_image="$(read_env_key "${k_abs}/.env" IMAGE)"
            k_version="$(read_env_key "${k_abs}/.env" VERSION)"
            if [[ -z "${k_image}" || -z "${k_version}" ]]; then
                echo "v2_build.sh: kernel env ${kernel_env}/.env missing IMAGE or VERSION" >&2
                exit 1
            fi
            k_dqd_ref="${REGISTRY}/${k_ns}/${k_image}:${k_version}"
            k_root="${work_dir}/kernel-env-root"
            mkdir -p "${k_root}"
            echo "[v2] extracting kernel bundle from ${k_dqd_ref}"
            if ! docker image inspect "${k_dqd_ref}" >/dev/null 2>&1; then
                docker pull "${k_dqd_ref}"
            fi
            # Provide a fallback command for FROM-scratch pure-kernel OCI images without a default Cmd.
            kcid="$(docker create "${k_dqd_ref}" 2>/dev/null || docker create "${k_dqd_ref}" /dqd-kernel)"
            if ! docker cp "${kcid}:/dqd/kernel/." "${k_root}/"; then
                docker rm -f "${kcid}" >/dev/null 2>&1 || true
                exit 1
            fi
            docker rm -f "${kcid}" >/dev/null
            chmod -R a+rX "${k_root}"
            k_meta="$(find "${k_root}" -maxdepth 2 -name kernel-meta.json | sort | head -n1 || true)"
            if [[ -z "${k_meta}" ]]; then
                echo "v2_build.sh: no kernel-meta.json found in ${k_dqd_ref}:/dqd/kernel" >&2
                exit 1
            fi
            kernel_bundle="$(dirname "${k_meta}")"
        fi
    fi

    build_args+=(--layer-id "${layer_id}")
    if [[ -n "${storage_mode}" ]]; then
        build_args+=(--storage-mode "${storage_mode}")
    fi
    if [[ -n "${fmt}" ]]; then
        build_args+=(--format "${fmt}")
    fi
    if [[ -n "${seeded_size_mb}" ]]; then
        build_args+=(--seeded-data-size-mb "${seeded_size_mb}")
    fi
    if [[ -n "${hostname}" ]]; then
        build_args+=(--hostname "${hostname}")
    fi
    if [[ -n "${ssh_pubkey_file}" && -f "${ssh_pubkey_file}" ]]; then
        local pub_abs
        pub_abs="$(cd "$(dirname "${ssh_pubkey_file}")" && pwd)/$(basename "${ssh_pubkey_file}")"
        docker_mounts+=(-v "${pub_abs}:/in-ssh.pub:ro")
        build_args+=(--ssh-pubkey-file /in-ssh.pub)
    fi
    if [[ -n "${kernel_bundle}" ]]; then
        local kb_abs
        kb_abs="$(cd "${kernel_bundle}" && pwd)"
        docker_mounts+=(-v "${kb_abs}:/in-kernel-bundle:ro")
        build_args+=(--kernel-bundle /in-kernel-bundle)
    fi
    if [[ -n "${data_mounts}" ]]; then
        local dm
        for dm in ${data_mounts//,/ }; do
            [[ -n "${dm}" ]] || continue
            build_args+=(--data-mount "${dm}")
        done
    fi
    if [[ "${enable_agent}" == "1" || "${enable_agent}" == "true" ]]; then
        build_args+=(--enable-agent)
        if [[ -n "${ready_probes}" ]]; then
            local rp
            for rp in ${ready_probes//,/ }; do
                [[ -n "${rp}" ]] || continue
                build_args+=(--ready-probe "${rp}")
            done
        fi
    fi

    echo "[v2] building rootless offline bundle for ${ENV_DIR} (layer=${layer_id})"
    run_builder_container offline "${docker_mounts[@]}" -- "${build_args[@]}"

    echo "[v2] validating bundle manifest and artifact SHA256s"
    run_builder_container offline \
        -v "${bundle_dir}:/bundle:ro" \
        -- \
        validate --manifest /bundle/vm-manifest.json --verify-hashes

    rm -rf "${work_dir}"
}

cmd_dqd() {
    local image version dqd_version dqd_latest
    image="${IMAGE:-$(read_env_key "${ENV_FILE}" IMAGE)}"
    version="${VERSION:-$(read_env_key "${ENV_FILE}" VERSION)}"
    if [[ -z "${image}" || -z "${version}" ]]; then
        echo "v2_build.sh: IMAGE and VERSION are required in ${ENV_FILE}" >&2
        exit 1
    fi
    dqd_version="${REGISTRY}/${NAMESPACE}/${image}:${version}"
    dqd_latest="${REGISTRY}/${NAMESPACE}/${image}:latest"

    local v2_mode include_debug publish_dbg
    v2_mode="${V2_MODE:-$(read_env_key "${ENV_FILE}" V2_MODE)}"
    include_debug="${V2_KERNEL_INCLUDE_DEBUG:-$(read_env_key "${ENV_FILE}" V2_KERNEL_INCLUDE_DEBUG)}"
    publish_dbg="${V2_KERNEL_PUBLISH_DBG:-$(read_env_key "${ENV_FILE}" V2_KERNEL_PUBLISH_DBG)}"

    local bundle_dir="${ENV_ABS}/.v2-bundle"
    local out_oci="${ENV_ABS}/.v2-oci"
    local out_oci_dbg="${ENV_ABS}/.v2-oci-dbg"
    local work_dir="${ENV_ABS}/.v2-work"
    local runtime_oci="${work_dir}/runtime-oci"

    if [[ "${v2_mode}" == "kernel" ]]; then
        if [[ ! -f "${bundle_dir}/kernel-meta.json" ]]; then
            echo "v2_build.sh: missing ${bundle_dir}/kernel-meta.json (run make vm ENV=${ENV_DIR} first)" >&2
            exit 1
        fi
        rm -rf "${out_oci}" "${out_oci_dbg}"
        mkdir -p "${out_oci}"
        ensure_builder_image

        local pk_args=(
            pack-kernel
            --kernel-dir /bundle
            --out-oci /out-oci
            --docker-load-ref "${dqd_version}"
            --docker-load-ref "${dqd_latest}"
        )
        if [[ "${include_debug}" == "1" || "${include_debug}" == "true" ]]; then
            pk_args+=(--include-debug)
        fi
        echo "[v2] packing FROM-scratch pure Kernel Bundle OCI image for ${dqd_version} (arch=${V2_ARCH})"
        run_builder_container offline \
            -v "${bundle_dir}:/bundle:ro" \
            -v "${out_oci}:/out-oci" \
            -- \
            "${pk_args[@]}"

        echo "[v2] loading ${dqd_version} into local docker daemon"
        tar -C "${out_oci}" -cf - . | docker load

        if [[ "${publish_dbg}" == "1" || "${publish_dbg}" == "true" ]]; then
            local dqd_dbg_version="${dqd_version}-dbg"
            local dqd_dbg_latest="${REGISTRY}/${NAMESPACE}/${image}:latest-dbg"
            mkdir -p "${out_oci_dbg}"
            echo "[v2] packing FROM-scratch debug Kernel Bundle OCI image for ${dqd_dbg_version} (arch=${V2_ARCH})"
            run_builder_container offline \
                -v "${bundle_dir}:/bundle:ro" \
                -v "${out_oci_dbg}:/out-oci" \
                -- \
                pack-kernel \
                --kernel-dir /bundle \
                --out-oci /out-oci \
                --include-debug \
                --docker-load-ref "${dqd_dbg_version}" \
                --docker-load-ref "${dqd_dbg_latest}"

            echo "[v2] loading ${dqd_dbg_version} into local docker daemon"
            tar -C "${out_oci_dbg}" -cf - . | docker load
        fi
        return 0
    fi

    if [[ ! -f "${bundle_dir}/vm-manifest.json" ]]; then
        echo "v2_build.sh: missing ${bundle_dir}/vm-manifest.json (run make vm ENV=${ENV_DIR} first)" >&2
        exit 1
    fi

    rm -rf "${out_oci}" "${runtime_oci}"
    mkdir -p "${out_oci}" "${runtime_oci}"

    ensure_builder_image

    # Prefer pulling remote runtime OCI layout verbatim so packed runtime layers
    # preserve exact registry blob digests for zero-upload cross-repo mounting.
    # Use V2_RUNTIME_ARCH (container host arch) rather than V2_ARCH (guest VM arch)
    # so cross-arch builds (e.g. arm64 guest on amd64 host) pull the matching runtime.
    local pull_args=(pull --ref "${DQD_V2_RUNTIME_IMAGE}" --out-oci /out-rt --arch "${V2_RUNTIME_ARCH}")
    if is_local_registry; then
        pull_args+=(--plain-http)
    fi
    local auth_args=()
    resolve_registry_auth_args auth_args

    local pull_err=""
    if pull_err="$(run_builder_container net "${auth_args[@]}" -v "${runtime_oci}:/out-rt" -- "${pull_args[@]}" 2>&1)"; then
        echo "[v2] pulled runtime OCI layout verbatim from ${DQD_V2_RUNTIME_IMAGE} (runtime_arch=${V2_RUNTIME_ARCH})"
    else
        echo "[v2] remote runtime ${DQD_V2_RUNTIME_IMAGE} pull failed (${pull_err}); using local runtime image" >&2
        if ! docker image inspect "${DQD_V2_RUNTIME_IMAGE}" >/dev/null 2>&1; then
            docker build -f "${TOOLCHAIN_ABS}/dqd/v2/Dockerfile" -t "${DQD_V2_RUNTIME_IMAGE}" "${TOOLCHAIN_ABS}"
        fi
        export_docker_image_oci "${DQD_V2_RUNTIME_IMAGE}" "${runtime_oci}" "${V2_RUNTIME_ARCH}"
    fi

    local kernel_env kernel_bundle
    kernel_env="${V2_KERNEL_ENV:-$(read_env_key "${ENV_FILE}" V2_KERNEL_ENV)}"
    kernel_bundle="${V2_KERNEL_BUNDLE:-$(read_env_key "${ENV_FILE}" V2_KERNEL_BUNDLE)}"
    local pack_args=(
        pack
        --runtime-oci /rt-oci
        --runtime-arch "${V2_RUNTIME_ARCH}"
        --bundle /bundle
        --out-oci /out-oci
        --docker-load-ref "${dqd_version}"
        --docker-load-ref "${dqd_latest}"
    )
    if [[ -n "${kernel_env}" || -n "${kernel_bundle}" ]]; then
        pack_args+=(--split-kernel-payload)
    fi

    echo "[v2] packing deterministic multi-layer OCI image for ${dqd_version} (guest_arch=${V2_ARCH}, runtime_arch=${V2_RUNTIME_ARCH})"
    run_builder_container offline \
        -v "${runtime_oci}:/rt-oci:ro" \
        -v "${bundle_dir}:/bundle:ro" \
        -v "${out_oci}:/out-oci" \
        -- \
        "${pack_args[@]}"

    echo "[v2] loading ${dqd_version} into local docker daemon"
    tar -C "${out_oci}" -cf - . | docker load

    rm -rf "${work_dir}"
}

cmd_push_dqd() {
    local image version dqd_version dqd_latest parent_env
    image="${IMAGE:-$(read_env_key "${ENV_FILE}" IMAGE)}"
    version="${VERSION:-$(read_env_key "${ENV_FILE}" VERSION)}"
    if [[ -z "${image}" || -z "${version}" ]]; then
        echo "v2_build.sh: IMAGE and VERSION are required in ${ENV_FILE}" >&2
        exit 1
    fi
    dqd_version="${REGISTRY}/${NAMESPACE}/${image}:${version}"
    dqd_latest="${REGISTRY}/${NAMESPACE}/${image}:latest"
    parent_env="${V2_PARENT_ENV:-$(read_env_key "${ENV_FILE}" V2_PARENT_ENV)}"
    local shared_data_env kernel_env
    shared_data_env="${V2_SHARED_DATA_ENV:-$(read_env_key "${ENV_FILE}" V2_SHARED_DATA_ENV)}"
    kernel_env="${V2_KERNEL_ENV:-$(read_env_key "${ENV_FILE}" V2_KERNEL_ENV)}"

    local out_oci="${ENV_ABS}/.v2-oci"
    if [[ ! -f "${out_oci}/index.json" ]]; then
        echo "v2_build.sh: missing ${out_oci}/index.json (run make dqd ENV=${ENV_DIR} first)" >&2
        exit 1
    fi

    ensure_builder_image

    local v2_mode push_arch
    v2_mode="${V2_MODE:-$(read_env_key "${ENV_FILE}" V2_MODE)}"
    push_arch="${V2_RUNTIME_ARCH}"
    if [[ "${v2_mode}" == "kernel" ]]; then
        push_arch="${V2_ARCH}"
    fi

    local mount_flags=()
    # Derive runtime mount-from repository for full VM images (not pure-kernel FROM-scratch images).
    if [[ "${v2_mode}" != "kernel" && "${DQD_V2_RUNTIME_IMAGE}" == "${REGISTRY}/"* ]]; then
        local rt_rest="${DQD_V2_RUNTIME_IMAGE#"${REGISTRY}/"}"
        local rt_repo="${rt_rest%%@*}"
        rt_repo="${rt_repo%:*}"
        if [[ -n "${rt_repo}" ]]; then
            mount_flags+=(--mount-from "${rt_repo}")
        fi
    fi
    if [[ -n "${kernel_env}" ]]; then
        local k_abs k_ns k_image
        IFS=$'\t' read -r k_abs k_ns <<< "$(resolve_ref_env "${kernel_env}")"
        k_image="$(read_env_key "${k_abs}/.env" IMAGE)"
        if [[ -n "${k_image}" ]]; then
            mount_flags=(--mount-from "${k_ns}/${k_image}" "${mount_flags[@]}")
        fi
    fi
    if [[ -n "${shared_data_env}" ]]; then
        local sd_abs sd_ns sd_image
        IFS=$'\t' read -r sd_abs sd_ns <<< "$(resolve_ref_env "${shared_data_env}")"
        sd_image="$(read_env_key "${sd_abs}/.env" IMAGE)"
        if [[ -n "${sd_image}" ]]; then
            mount_flags=(--mount-from "${sd_ns}/${sd_image}" "${mount_flags[@]}")
        fi
    fi
    if [[ -n "${parent_env}" ]]; then
        local parent_abs p_ns p_image
        IFS=$'\t' read -r parent_abs p_ns <<< "$(resolve_ref_env "${parent_env}")"
        p_image="$(read_env_key "${parent_abs}/.env" IMAGE)"
        if [[ -n "${p_image}" ]]; then
            mount_flags=(--mount-from "${p_ns}/${p_image}" "${mount_flags[@]}")
        fi
    fi

    local auth_args=()
    resolve_registry_auth_args auth_args

    local plain_flags=()
    if is_local_registry; then
        plain_flags=(--plain-http)
    fi

    local ref attempt
    push_oci_refs() {
        local oci_dir="$1"
        shift
        local r
        for r in "$@"; do
            attempt=1
            until run_builder_container net \
                "${auth_args[@]}" \
                -v "${oci_dir}:/in-oci:ro" \
                -- \
                push \
                --oci-layout /in-oci \
                --ref "${r}" \
                --arch "${push_arch}" \
                "${plain_flags[@]}" \
                "${mount_flags[@]}"; do
                if [[ "${attempt}" -ge "${PUSH_RETRIES}" ]]; then
                    echo "v2_build.sh: push failed after ${attempt} attempt(s): ${r}" >&2
                    exit 1
                fi
                attempt=$((attempt + 1))
                echo "v2_build.sh: push failed; retrying ${r} in ${PUSH_RETRY_DELAY}s (attempt ${attempt}/${PUSH_RETRIES})" >&2
                sleep "${PUSH_RETRY_DELAY}"
            done
        done
    }

    push_oci_refs "${out_oci}" "${dqd_version}" "${dqd_latest}"

    local out_oci_dbg="${ENV_ABS}/.v2-oci-dbg"
    if [[ "${v2_mode}" == "kernel" && -f "${out_oci_dbg}/index.json" ]]; then
        push_oci_refs "${out_oci_dbg}" "${dqd_version}-dbg" "${REGISTRY}/${NAMESPACE}/${image}:latest-dbg"
    fi
}

case "${ACTION}" in
    vm)
        cmd_vm
        ;;
    dqd)
        cmd_dqd
        ;;
    push-dqd)
        cmd_push_dqd
        ;;
    *)
        echo "Usage: $0 <vm|dqd|push-dqd> <env-dir>" >&2
        exit 2
        ;;
esac
