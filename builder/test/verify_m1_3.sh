#!/usr/bin/env bash
set -euo pipefail

# End-to-end verification for M1.3 dual-track CI/Makefile/Catalog/CLI integration:
#   - Validates catalog freshness, SSH port uniqueness, Go CLI build, and v1 control routing
#   - Builds and pushes dqd/v2 via script/ci_run.sh against an ephemeral local registry
#   - For any of ubuntu/24.04, runc/v1.5.2, docker/v29.4.1 with BUILDER=v2 enabled,
#     runs full unprivileged script/ci_run.sh, verifies cross-repo pull reuse, and
#     runs Go CLI (dqd up/ready/ssh/down).

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/../.." && pwd)"

REG_PORT="${DQD_M1_3_REG_PORT:-5056}"
REG_HOST="127.0.0.1:${REG_PORT}"
REG_CTR="dqd-m1-3-registry"

is_v2_env() {
    local env_dir="$1"
    [[ -f "${env_dir}/.env" ]] && grep -q '^BUILDER=v2$' "${env_dir}/.env"
}

cleanup() {
    set +e
    cd "${REPO_ROOT}"
    for e in ubuntu/24.04 runc/v1.5.2 docker/v29.4.1; do
        ./bin/dqd --no-update down "${e}" >/dev/null 2>&1 || true
    done
    docker rm -f "${REG_CTR}" >/dev/null 2>&1 || true
    git checkout -- ssh_config/config >/dev/null 2>&1 || true
}
trap cleanup EXIT

cd "${REPO_ROOT}"

echo "==> [1/4] Preflight: catalog, SSH ports, CLI build, and v1 control checks"
make check-ssh-ports
make check-catalog
make cli
make env ENV=dqd/v2
make env ENV=ubuntu/22.04

# Control check: v1 env must still use d2vm + virt-sparsify unchanged.
v1_plan="$(make -n vm ENV=ubuntu/22.04)"
grep -q "d2vm" <<< "${v1_plan}"
grep -q "virt-sparsify" <<< "${v1_plan}"
v1_info="$(./bin/dqd --no-update info ubuntu/22.04)"
if grep -q "^builder: v2$" <<< "${v1_info}"; then
    echo "ERROR: v1 env ubuntu/22.04 unexpectedly reported builder: v2" >&2
    exit 1
fi
echo "[ok] v1 control (ubuntu/22.04) unchanged"

echo "==> [2/4] Building & pushing dqd/v2 via script/ci_run.sh to local registry (${REG_HOST})"
docker rm -f "${REG_CTR}" >/dev/null 2>&1 || true
docker run -d --rm --name "${REG_CTR}" -p "127.0.0.1:${REG_PORT}:5000" registry:2 >/dev/null
for _ in $(seq 1 30); do
    if curl -fsS "http://${REG_HOST}/v2/" >/dev/null 2>&1; then break; fi
    sleep 0.5
done

export REGISTRY="${REG_HOST}"
export NAMESPACE="ctrsploit"
export DQD_V2_PLAIN_HTTP="1"

bash script/ci_run.sh dqd/v2

echo "==> [3/4] Running rootless v2 CI for any enabled v2 envs"
v2_enabled=()
for e in ubuntu/24.04 runc/v1.5.2 docker/v29.4.1; do
    if is_v2_env "${e}"; then
        info_out="$(./bin/dqd --no-update info "${e}")"
        grep -q "^builder: v2$" <<< "${info_out}"
        bash script/ci_run.sh "${e}"
        git checkout -- ssh_config/config
        v2_enabled+=("${e}")
    fi
done

if [[ ${#v2_enabled[@]} -eq 0 ]]; then
    echo "[ok] no migrated v2 envs yet (infrastructure + dqd/v2 verified)"
    make check-ssh-ports
    make check-catalog
    echo "==> ALL M1.3 CHECKS PASSED"
    exit 0
fi

echo "==> [4/4] Verifying Go CLI (dqd up/ready/ssh/down) on enabled v2 envs: ${v2_enabled[*]}"
for e in "${v2_enabled[@]}"; do
    img="$(sed -n 's/^IMAGE=//p' "${e}/.env" | head -n1 | tr -d '"')"
    ver="$(sed -n 's/^VERSION=//p' "${e}/.env" | head -n1 | tr -d '"')"
    docker tag "${REG_HOST}/ctrsploit/${img}:${ver}" "ghcr.io/ctrsploit/${img}:${ver}"
    ./bin/dqd --no-update up "${e}"
    ./bin/dqd --no-update ready "${e}" --timeout 90s --interval 2s
    ./bin/dqd --no-update ssh "${e}" 'echo "[guest] host=$(hostname) kernel=$(uname -r)"'
    ./bin/dqd --no-update down "${e}"
done

make check-ssh-ports
make check-catalog
echo "==> ALL M1.3 CHECKS PASSED"
