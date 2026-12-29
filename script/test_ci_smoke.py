#!/usr/bin/env python3
"""Unit tests for script/ci_smoke.sh and script/v2_audit.py validate-bundle."""

from __future__ import annotations

import hashlib
import json
import os
import stat
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

REPO_ROOT = Path(__file__).resolve().parent.parent
CI_SMOKE = REPO_ROOT / "script" / "ci_smoke.sh"


def sha256_bytes(data: bytes) -> str:
    return hashlib.sha256(data).hexdigest()


def write_file(path: Path, data: bytes | str) -> str:
    path.parent.mkdir(parents=True, exist_ok=True)
    raw = data.encode("utf-8") if isinstance(data, str) else data
    path.write_bytes(raw)
    return sha256_bytes(raw)


def write_oci_layout(oci_dir: Path, layer_blobs: list[bytes], arch: str = "amd64") -> list[str]:
    blob_dir = oci_dir / "blobs" / "sha256"
    blob_dir.mkdir(parents=True, exist_ok=True)
    write_file(oci_dir / "oci-layout", '{"imageLayoutVersion":"1.0.0"}\n')

    layer_descs = []
    digests = []
    for raw in layer_blobs:
        h = sha256_bytes(raw)
        (blob_dir / h).write_bytes(raw)
        d = f"sha256:{h}"
        digests.append(d)
        layer_descs.append(
            {
                "mediaType": "application/vnd.oci.image.layer.v1.tar+gzip",
                "digest": d,
                "size": len(raw),
            }
        )

    cfg_raw = json.dumps({"architecture": arch, "os": "linux"}).encode("utf-8")
    cfg_h = sha256_bytes(cfg_raw)
    (blob_dir / cfg_h).write_bytes(cfg_raw)

    mf_raw = json.dumps(
        {
            "schemaVersion": 2,
            "mediaType": "application/vnd.oci.image.manifest.v1+json",
            "config": {
                "mediaType": "application/vnd.oci.image.config.v1+json",
                "digest": f"sha256:{cfg_h}",
                "size": len(cfg_raw),
            },
            "layers": layer_descs,
        }
    ).encode("utf-8")
    mf_h = sha256_bytes(mf_raw)
    (blob_dir / mf_h).write_bytes(mf_raw)

    idx_raw = json.dumps(
        {
            "schemaVersion": 2,
            "manifests": [
                {
                    "mediaType": "application/vnd.oci.image.manifest.v1+json",
                    "digest": f"sha256:{mf_h}",
                    "size": len(mf_raw),
                    "platform": {"os": "linux", "architecture": arch},
                }
            ],
        }
    ).encode("utf-8")
    (oci_dir / "index.json").write_bytes(idx_raw)
    return digests


def create_v2_vm_env(
    root: Path,
    rel: str,
    *,
    image: str,
    version: str = "v0.1.0",
    extra_env: str = "",
    compose_content: str = "services:\n  vm:\n    image: test\n",
    include_kvm_compose: bool = True,
    layer_blobs: list[bytes] | None = None,
    kver: str = "6.8.0-142-generic",
) -> Path:
    env_dir = root / rel
    env_dir.mkdir(parents=True, exist_ok=True)
    write_file(
        env_dir / ".env",
        f"VERSION={version}\nIMAGE={image}\nBUILDER=v2\nV2_ENABLE_AGENT=true\n{extra_env}",
    )
    if compose_content is not None:
        write_file(env_dir / "docker-compose.yml", compose_content)
        if include_kvm_compose:
            write_file(env_dir / "docker-compose.kvm.yml", "services:\n  vm:\n    devices:\n      - /dev/kvm:/dev/kvm\n")

    bundle = env_dir / ".v2-bundle"
    kdir = bundle / "kernel"
    img_sha = write_file(kdir / "vmlinuz", b"fake-vmlinuz-bytes")
    boot_sha = write_file(kdir / "boot-modules.cpio.gz", b"fake-boot-mods")
    mod_sha = write_file(kdir / "modules.img", b"fake-modules-img")
    write_file(
        kdir / "kernel-meta.json",
        json.dumps(
            {
                "schema_version": "2.0",
                "version": kver,
                "arch": "amd64",
                "artifacts": {
                    "image": "vmlinuz",
                    "image_sha256": f"sha256:{img_sha}",
                    "boot_modules": "boot-modules.cpio.gz",
                    "boot_modules_sha256": f"sha256:{boot_sha}",
                    "modules_img": "modules.img",
                    "modules_img_sha256": f"sha256:{mod_sha}",
                },
            }
        ),
    )

    rootfs_sha = write_file(bundle / "layers" / "00-base.erofs", b"fake-rootfs-layer")
    write_file(
        bundle / "vm-manifest.json",
        json.dumps(
            {
                "schema_version": "2.0",
                "arch": "amd64",
                "kernel": {"dir": "kernel"},
                "rootfs_layers": [
                    {"id": "00-base", "path": "layers/00-base.erofs", "sha256": f"sha256:{rootfs_sha}"}
                ],
            }
        ),
    )
    write_oci_layout(env_dir / ".v2-oci", layer_blobs or [b"runtime-layer", b"rootfs-layer"])
    return env_dir


def make_mock_dqd(path: Path, log_file: Path, *, ready_rc: int = 0, ssh_rc: int = 0, nodes_output: str = "") -> Path:
    script = f"""#!/usr/bin/env bash
set -euo pipefail
echo "$*" >> "{log_file}"
cmd="${{1:-}}"
shift || true
case "${{cmd}}" in
    up)
        exit 0
        ;;
    ready)
        if [[ "{ready_rc}" != "0" ]]; then
            echo "ready_probes failed: tcp://127.0.0.1:9999 refused" >&2
            exit {ready_rc}
        fi
        exit 0
        ;;
    ssh)
        if [[ "$#" -ne 2 ]]; then
            echo "dqd ssh expected exactly 2 args (<env> <cmd>), got $# ($*)" >&2
            exit 2
        fi
        if [[ "$2" == "sh -lc"* ]]; then
            echo "dqd ssh should not wrap command in 'sh -lc': $2" >&2
            exit 2
        fi
        if [[ "{ssh_rc}" != "0" ]]; then
            echo "guest check failed: kernel module overlay missing" >&2
            exit {ssh_rc}
        fi
        if [[ -n "{nodes_output}" ]]; then
            printf '%s\\n' "{nodes_output}"
        else
            echo "guest_uname=6.8.0-142-generic"
        fi
        exit 0
        ;;
    logs)
        echo "[serial] kernel panic / probe diagnostic tail for $*"
        exit 0
        ;;
    down)
        exit 0
        ;;
    *)
        echo "unexpected dqd subcommand: ${{cmd}}" >&2
        exit 2
        ;;
esac
"""
    write_file(path, script)
    path.chmod(path.stat().st_mode | stat.S_IXUSR)
    return path


class TestCiSmoke(unittest.TestCase):
    def _run_smoke(self, repo: Path, args: list[str], extra_env: dict[str, str] | None = None) -> subprocess.CompletedProcess:
        env = dict(os.environ)
        env["REPO_ROOT"] = str(repo)
        env.pop("GITHUB_STEP_SUMMARY", None)
        if extra_env:
            env.update(extra_env)
        return subprocess.run(
            ["bash", str(CI_SMOKE), *args],
            env=env,
            capture_output=True,
            text=True,
        )

    def test_classify_real_repo_environments(self) -> None:
        cases = [
            ("kernel/ubuntu-24.04/6.8.0-142", "build-only"),
            ("kubernetes/v1.34.0/containerd/v2.1.4/base", "build-only"),
            ("dqd/v2", "build-only"),
            ("ubuntu/24.04", "os-base"),
            ("docker/v29.4.1", "runtime"),
            ("runc/v1.5.2", "runtime"),
            ("kubernetes/v1.34.0/containerd/v2.1.4/cluster", "cluster"),
        ]
        for rel, expected in cases:
            if not (REPO_ROOT / rel).is_dir():
                continue
            proc = self._run_smoke(REPO_ROOT, ["--classify", rel])
            self.assertEqual(proc.returncode, 0, proc.stderr)
            self.assertEqual(proc.stdout.strip(), expected, f"wrong class for {rel}")

    def test_build_only_kernel_bundle_and_dbg_layer_sharing(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            rel = "kernel/ubuntu-24.04/6.8.0-142"
            env_dir = root / rel
            write_file(
                env_dir / ".env",
                "VERSION=v0.1.0\nIMAGE=kernel-ubuntu-24.04-6.8.0-142\n"
                "SKIP_SSH_CONFIG=true\nBUILDER=v2\nV2_MODE=kernel\nV2_KERNEL_PUBLISH_DBG=true\n",
            )
            bundle = env_dir / ".v2-bundle"
            img_sha = write_file(bundle / "vmlinuz", b"kernel-image")
            mod_sha = write_file(bundle / "modules.img", b"kernel-modules")
            vmlinux_sha = write_file(bundle / "debug" / "vmlinux", b"debug-vmlinux")
            write_file(bundle / "debug" / "config", "CONFIG_OVERLAY_FS=y\n")
            write_file(
                bundle / "kernel-meta.json",
                json.dumps(
                    {
                        "schema_version": "2.0",
                        "version": "6.8.0-142-generic",
                        "arch": "amd64",
                        "artifacts": {
                            "image": "vmlinuz",
                            "image_sha256": f"sha256:{img_sha}",
                            "modules_img": "modules.img",
                            "modules_img_sha256": f"sha256:{mod_sha}",
                        },
                        "debug": {
                            "vmlinux": "debug/vmlinux",
                            "vmlinux_sha256": f"sha256:{vmlinux_sha}",
                            "config": "debug/config",
                        },
                    }
                ),
            )
            payload_layer = b"shared-kernel-payload-layer"
            write_oci_layout(env_dir / ".v2-oci", [payload_layer, b"std-meta"])
            write_oci_layout(env_dir / ".v2-oci-dbg", [payload_layer, b"dbg-vmlinux-layer", b"dbg-meta"])

            summary = root / "summary.md"
            proc = self._run_smoke(root, [rel], {"CI_SMOKE_SUMMARY_FILE": str(summary)})
            self.assertEqual(proc.returncode, 0, proc.stderr + proc.stdout)
            self.assertIn("build-only", summary.read_text(encoding="utf-8"))

            # Break layer 0 sharing between .v2-oci and .v2-oci-dbg -> must fail!
            write_oci_layout(env_dir / ".v2-oci-dbg", [b"different-payload", b"dbg-layer", b"dbg-meta"])
            bad_layer = self._run_smoke(root, [rel])
            self.assertNotEqual(bad_layer.returncode, 0)
            self.assertIn("layer[0] digest does not match", bad_layer.stderr)

            # Restore .v2-oci-dbg, corrupt vmlinuz hash -> must fail!
            write_oci_layout(env_dir / ".v2-oci-dbg", [payload_layer, b"dbg-vmlinux-layer", b"dbg-meta"])
            write_file(bundle / "vmlinuz", b"tampered-kernel")
            bad_hash = self._run_smoke(root, [rel])
            self.assertNotEqual(bad_hash.returncode, 0)
            self.assertIn("sha256 mismatch", bad_hash.stderr)

    def test_no_kvm_degrades_gracefully_with_step_summary(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            create_v2_vm_env(root, "ubuntu/24.04", image="ubuntu-24.04")
            summary = root / "step_summary.md"
            proc = self._run_smoke(
                root,
                ["ubuntu/24.04"],
                {
                    "CI_SMOKE_KVM_DEVICE": str(root / "no-such-kvm"),
                    "CI_SMOKE_SUMMARY_FILE": str(summary),
                },
            )
            self.assertEqual(proc.returncode, 0, proc.stderr + proc.stdout)
            self.assertIn("DEGRADED", proc.stdout)
            summary_txt = summary.read_text(encoding="utf-8")
            self.assertIn("DEGRADED (PASSED)", summary_txt)
            self.assertIn("offline", summary_txt)

    def test_kvm_single_node_pass_and_fault_interception(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            create_v2_vm_env(root, "ubuntu/24.04", image="ubuntu-24.04", layer_blobs=[b"rt", b"os-base"])
            create_v2_vm_env(
                root,
                "docker/v29.4.1",
                image="docker-v29.4.1",
                extra_env="V2_PARENT_ENV=ubuntu/24.04\n",
                layer_blobs=[b"rt", b"os-base", b"docker-delta"],
            )

            fake_kvm = root / "fake-kvm"
            write_file(fake_kvm, b"")
            dqd_log = root / "dqd.log"
            mock_dqd = make_mock_dqd(root / "mock-dqd", dqd_log, ready_rc=0, ssh_rc=0)
            summary = root / "summary.md"

            proc = self._run_smoke(
                root,
                ["docker/v29.4.1"],
                {
                    "CI_SMOKE_KVM_DEVICE": str(fake_kvm),
                    "CI_SMOKE_DQD_BIN": str(mock_dqd),
                    "CI_SMOKE_SUMMARY_FILE": str(summary),
                },
            )
            self.assertEqual(proc.returncode, 0, proc.stderr + proc.stdout)
            log_text = dqd_log.read_text(encoding="utf-8")
            self.assertIn("up --kvm true docker/v29.4.1", log_text)
            self.assertIn("ready --timeout 30s --interval 1s docker/v29.4.1", log_text)
            self.assertIn("ssh docker/v29.4.1 set -e", log_text)
            self.assertNotIn("ssh docker/v29.4.1 sh -lc", log_text)
            self.assertIn("down docker/v29.4.1", log_text)
            self.assertIn("PASSED", summary.read_text(encoding="utf-8"))

            # Env without docker-compose.kvm.yml omits --kvm true on dqd up
            create_v2_vm_env(
                root,
                "ubuntu/22.04-dbg",
                image="ubuntu-22.04-dbg",
                include_kvm_compose=False,
            )
            dqd_log.unlink()
            no_kvm_yml = self._run_smoke(
                root,
                ["ubuntu/22.04-dbg"],
                {
                    "CI_SMOKE_KVM_DEVICE": str(fake_kvm),
                    "CI_SMOKE_DQD_BIN": str(mock_dqd),
                },
            )
            self.assertEqual(no_kvm_yml.returncode, 0, no_kvm_yml.stderr + no_kvm_yml.stdout)
            no_kvm_log = dqd_log.read_text(encoding="utf-8")
            self.assertIn("up ubuntu/22.04-dbg", no_kvm_log)
            self.assertNotIn("up --kvm true ubuntu/22.04-dbg", no_kvm_log)

            # Fault sample: ready_probes fails -> blocks push, dumps serial logs, cleans up VM
            dqd_log.unlink()
            bad_dqd = make_mock_dqd(root / "mock-dqd-bad", dqd_log, ready_rc=1)
            fail_proc = self._run_smoke(
                root,
                ["docker/v29.4.1"],
                {
                    "CI_SMOKE_KVM_DEVICE": str(fake_kvm),
                    "CI_SMOKE_DQD_BIN": str(bad_dqd),
                    "CI_SMOKE_SUMMARY_FILE": str(summary),
                },
            )
            self.assertNotEqual(fail_proc.returncode, 0)
            self.assertIn("serial / container logs tail", fail_proc.stderr)
            self.assertIn("kernel panic / probe diagnostic tail", fail_proc.stderr)
            fail_log = dqd_log.read_text(encoding="utf-8")
            self.assertIn("logs --tail 80 docker/v29.4.1", fail_log)
            self.assertIn("down docker/v29.4.1", fail_log)

    def test_kvm_cluster_dual_node_pass_and_not_ready_fail(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            cluster = "kubernetes/v1.34.0/containerd/v2.1.4/cluster"
            write_file(root / cluster / ".env", "COMPOSE_PROJECT_NAME=k8s-cluster\nBUILDER=v2\n")
            write_file(root / cluster / "docker-compose.yml", "services:\n  master: {}\n  worker: {}\n")
            shared_data = b"shared-containerd-data-layer"
            create_v2_vm_env(
                root,
                f"{cluster}/master",
                image="k8s-master",
                layer_blobs=[b"rt", b"os", shared_data, b"master-delta"],
            )
            create_v2_vm_env(
                root,
                f"{cluster}/worker",
                image="k8s-worker",
                extra_env=f"V2_SHARED_DATA_ENV={cluster}/master\n",
                layer_blobs=[b"rt", b"os", shared_data, b"worker-delta"],
            )

            fake_kvm = root / "fake-kvm"
            write_file(fake_kvm, b"")
            dqd_log = root / "cluster-dqd.log"
            mock_dqd = make_mock_dqd(
                root / "mock-dqd-cluster",
                dqd_log,
                nodes_output="k8s-master   Ready   control-plane   1m   v1.34.0\nk8s-worker   Ready   <none>          1m   v1.34.0",
            )
            proc = self._run_smoke(
                root,
                ["--cluster", cluster],
                {
                    "CI_SMOKE_KVM_DEVICE": str(fake_kvm),
                    "CI_SMOKE_DQD_BIN": str(mock_dqd),
                },
            )
            self.assertEqual(proc.returncode, 0, proc.stderr + proc.stdout)
            self.assertIn("all cluster nodes Ready (2 nodes)", proc.stdout)
            self.assertIn(f"down {cluster}", dqd_log.read_text(encoding="utf-8"))

            # Fail when worker stays NotReady
            dqd_log.unlink()
            bad_cluster_dqd = make_mock_dqd(
                root / "mock-dqd-cluster-bad",
                dqd_log,
                nodes_output="k8s-master   Ready      control-plane   1m   v1.34.0\nk8s-worker   NotReady   <none>          1m   v1.34.0",
            )
            fail_proc = self._run_smoke(
                root,
                ["--cluster", cluster],
                {
                    "CI_SMOKE_KVM_DEVICE": str(fake_kvm),
                    "CI_SMOKE_DQD_BIN": str(bad_cluster_dqd),
                    "CI_SMOKE_CLUSTER_TIMEOUT": "1",
                },
            )
            self.assertNotEqual(fail_proc.returncode, 0)
            fail_log = dqd_log.read_text(encoding="utf-8")
            self.assertIn(f"logs --service master --tail 80 {cluster}", fail_log)
            self.assertIn(f"logs --service worker --tail 80 {cluster}", fail_log)
            self.assertIn(f"down {cluster}", fail_log)

    def test_container_only_build_target_and_missing_parent_env_detection(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            # Container-only BUILDER=v2 target (e.g. dqd/v2-builder) has no .v2-bundle and should pass.
            write_file(
                root / "dqd/v2-builder/.env",
                "VERSION=v2.1.1\nIMAGE=dqd-builder\nCI_MAKE_TARGETS=ctr push-ctr\nBUILDER=v2\n",
            )
            proc = self._run_smoke(root, ["dqd/v2-builder"])
            self.assertEqual(proc.returncode, 0, proc.stderr + proc.stdout)
            self.assertIn("container-only CI_MAKE_TARGETS", proc.stdout)

            # Derived v2 env whose Dockerfile FROMs a repo v2 base but omits V2_PARENT_ENV must fail static smoke.
            create_v2_vm_env(root, "ubuntu/24.04", image="ubuntu-24.04", version="v0.5.0")
            create_v2_vm_env(root, "runc/v1.6.1", image="runc-v1.6.1", version="v0.1.0")
            write_file(
                root / "runc/v1.6.1/Dockerfile",
                "FROM ghcr.io/ctrsploit/ubuntu-24.04:ctr_v0.5.0\n",
            )
            bad = self._run_smoke(
                root,
                ["runc/v1.6.1"],
                {"CI_SMOKE_KVM_DEVICE": str(root / "no-kvm")},
            )
            self.assertNotEqual(bad.returncode, 0)
            self.assertIn("V2_PARENT_ENV", bad.stderr)


if __name__ == "__main__":
    unittest.main()
