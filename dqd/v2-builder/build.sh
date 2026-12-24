#!/usr/bin/env bash
set -euo pipefail

TAG="${1:?image tag is required}"
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/../.." && pwd)"

docker build -f "${REPO_ROOT}/builder/Dockerfile.builder" -t "${TAG}" "${REPO_ROOT}"
