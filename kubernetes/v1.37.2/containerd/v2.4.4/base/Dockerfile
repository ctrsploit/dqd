# syntax=docker/dockerfile:1-labs
# ================================
# Configuration Variables
# ================================
ARG VERSION_K8S=1.37.2
# https://github.com/containerd/containerd/blob/main/RELEASES.md#kubernetes-1-37
ARG VERSION_CONTAINERD=2.4.4
# https://github.com/kubernetes-sigs/kubespray/blob/master/roles/kubespray_defaults/vars/main/checksums.yml
ARG VERSION_CNI_PLUGINS=1.8.0
# crictl tracks the k8s minor
ARG VERSION_CRICTL=1.37.0
# https://github.com/kubernetes-sigs/kubespray/blob/master/roles/kubespray_defaults/vars/main/checksums.yml
ARG VERSION_HELM=3.18.4
# https://github.com/containerd/nerdctl/blob/v2.3.1/Dockerfile
ARG VERSION_NERDCTL=2.3.1
# https://github.com/containerd/nerdctl/blob/v2.3.1/Dockerfile
ARG VERSION_BUILDKIT=0.30.0
ARG VERSION_IMAGE_CONTAINERD=0.1.0
ARG REGISTRY=ghcr.io
ARG NAMESPACE=ctrsploit

# ================================
# Internal Variables
# ================================
# the kubelet.service relies on '/usr/bin/kubelet'
ARG DIR_BIN=/usr/bin
ARG BASE_IMAGE=${REGISTRY}/${NAMESPACE}/containerd-v${VERSION_CONTAINERD}:ctr_v${VERSION_IMAGE_CONTAINERD}
ARG URL_ARTIFACT_CNI=https://github.com/containernetworking/plugins/releases/download/v${VERSION_CNI_PLUGINS}/cni-plugins-linux-amd64-v${VERSION_CNI_PLUGINS}.tgz
ARG URL_ARTIFACT_HELM=https://get.helm.sh/helm-v${VERSION_HELM}-linux-amd64.tar.gz
ARG URL_ARTIFACT_K8S_BIN=https://dl.k8s.io/release/v${VERSION_K8S}/bin/linux/amd64
ARG URL_ARTIFACT_CRICTL=https://github.com/kubernetes-sigs/cri-tools/releases/download/v${VERSION_CRICTL}/crictl-v${VERSION_CRICTL}-linux-amd64.tar.gz
ARG URL_ARTIFACT_NERDCTL=https://github.com/containerd/nerdctl/releases/download/v${VERSION_NERDCTL}/nerdctl-${VERSION_NERDCTL}-linux-amd64.tar.gz
ARG URL_ARTIFACT_BUILDKIT=https://github.com/moby/buildkit/releases/download/v${VERSION_BUILDKIT}/buildkit-v${VERSION_BUILDKIT}.linux-amd64.tar.gz

FROM ${BASE_IMAGE} AS prerequisite
ARG URL_ARTIFACT_CNI
RUN apt update && \
    DEBIAN_FRONTEND=noninteractive apt install -y \
        curl \
        iproute2 \
        iptables && \
    apt clean && \
    rm -rf /var/lib/apt/lists/*
# ipv4 forwarding
RUN echo "net.ipv4.ip_forward = 1" > /etc/sysctl.d/k8s.conf
    # not work in dockerfile
    # sysctl --system
# cgroup driver: systemd is the default

FROM prerequisite AS helm
ARG URL_ARTIFACT_HELM
ADD ${URL_ARTIFACT_HELM} /tmp/helm.tar.gz
RUN tar -C /tmp -xzvf /tmp/helm.tar.gz && \
    mv /tmp/linux-amd64/helm /usr/local/bin/helm && \
    rm -rf /tmp/linux-amd64 /tmp/helm.tar.gz

FROM helm AS cni
# install CNI plugins
ADD ${URL_ARTIFACT_CNI} /tmp/cni-plugins.tgz
RUN mkdir -p /opt/cni/bin && \
    tar Cxzvf /opt/cni/bin /tmp/cni-plugins.tgz && \
    rm /tmp/cni-plugins.tgz

FROM cni AS crictl
ARG URL_ARTIFACT_CRICTL
ARG DIR_BIN
RUN curl -L ${URL_ARTIFACT_CRICTL} | tar -C ${DIR_BIN} -xz && \
    echo 'runtime-endpoint: unix:///var/run/containerd/containerd.sock' > /etc/crictl.yaml

FROM crictl AS buildkit
ARG URL_ARTIFACT_BUILDKIT
# install buildkit
ADD ${URL_ARTIFACT_BUILDKIT} /tmp/buildkit.tar.gz
RUN tar Cxzvvf /usr/local/ /tmp/buildkit.tar.gz \
    && rm /tmp/buildkit.tar.gz
# enable containerd worker (upstream https://github.com/containerd/nerdctl/blob/v2.3.1/Dockerfile.d/etc_buildkit_buildkitd.toml)
COPY config/buildkitd.toml /etc/buildkit/buildkitd.toml
# config systemd (upstream https://github.com/moby/buildkit/tree/v0.30.0/examples/systemd/system)
COPY config/buildkit.service /usr/local/lib/systemd/system/buildkit.service
COPY config/buildkit.socket /usr/local/lib/systemd/system/buildkit.socket
RUN systemctl enable buildkit.service

FROM buildkit AS nerdctl
ARG URL_ARTIFACT_NERDCTL
# install nerdctl
ADD ${URL_ARTIFACT_NERDCTL} /tmp/nerdctl.tar.gz
RUN tar Cxzvvf /usr/local/bin /tmp/nerdctl.tar.gz \
    && rm /tmp/nerdctl.tar.gz

FROM nerdctl AS kube
ARG URL_ARTIFACT_K8S_BIN
ARG DIR_BIN
# install kubeadm, kubelet, kubectl
# systemd unit & drop-in from upstream https://github.com/kubernetes/release/tree/v0.16.2/cmd/kubepkg/templates/latest/deb
RUN set -ex && \
    cd ${DIR_BIN} && \
    curl -L --remote-name-all ${URL_ARTIFACT_K8S_BIN}/{kubeadm,kubelet,kubectl} && \
    chmod +x kubeadm kubelet kubectl
COPY config/kubelet.service /etc/systemd/system/kubelet.service
COPY config/10-kubeadm.conf /etc/systemd/system/kubelet.service.d/10-kubeadm.conf

FROM kube AS preflight
ARG VERSION_K8S
COPY --chmod=755 pull.sh /tmp/
RUN --security=insecure /tmp/pull.sh
