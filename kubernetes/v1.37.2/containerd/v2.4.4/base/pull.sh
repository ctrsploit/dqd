#!/bin/bash
set -euo pipefail
set -x
containerd &
CONTAINERD_PID=$!
sleep 5
kubeadm config images list --kubernetes-version "v${VERSION_K8S}" | xargs -n 1 ctr -n k8s.io images pull
crictl images
kill "${CONTAINERD_PID}" && wait "${CONTAINERD_PID}" || true
