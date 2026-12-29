#!/usr/bin/env python3
"""Unit tests for script/ci_dag.py."""

from __future__ import annotations

import json
import sys
import tempfile
import unittest
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import ci_dag  # noqa: E402


class TestCiDag(unittest.TestCase):
    def _write(self, root: Path, rel: str, content: str) -> None:
        path = root / rel
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(content, encoding="utf-8")

    def test_empty_targets(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            res = ci_dag.build_dag(Path(tmp), [])
            self.assertFalse(res["changed"])
            self.assertEqual(res["waves"], [])
            self.assertEqual(res["wave_count"], 0)

    def test_v2_kernel_and_vul_chain(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            self._write(
                root,
                "kernel/ubuntu-24.04/6.8.0-142/.env",
                "VERSION=v0.1.0\nIMAGE=kernel-ubuntu-24.04-6.8.0-142\nBUILDER=v2\n",
            )
            self._write(root, "kernel/ubuntu-24.04/6.8.0-142/Dockerfile", "FROM ubuntu:24.04\n")
            self._write(
                root,
                "kernel/ubuntu-24.04/6.8.0-146/.env",
                "VERSION=v0.1.0\nIMAGE=kernel-ubuntu-24.04-6.8.0-146\nBUILDER=v2\n",
            )
            self._write(root, "kernel/ubuntu-24.04/6.8.0-146/Dockerfile", "FROM ubuntu:24.04\n")
            self._write(
                root,
                "vul/cve-2026-52910/.env",
                "\n".join(
                    [
                        "VERSION=v0.1.0",
                        "IMAGE=cve-2026-52910",
                        "BUILDER=v2",
                        "V2_PARENT_ENV=docker/v29.4.1",
                        "V2_KERNEL_ENV=kernel/ubuntu-24.04/6.8.0-142",
                    ]
                )
                + "\n",
            )
            self._write(
                root,
                "vul/cve-2026-52910/Dockerfile",
                "ARG REGISTRY=ghcr.io\nARG NAMESPACE=ctrsploit\nFROM ${REGISTRY}/${NAMESPACE}/docker-v29.4.1:ctr_v0.3.1\n",
            )
            self._write(
                root,
                "vul/cve-2026-52910-fix/.env",
                "\n".join(
                    [
                        "VERSION=v0.1.0",
                        "IMAGE=cve-2026-52910-fix",
                        "BUILDER=v2",
                        "V2_PARENT_ENV=vul/cve-2026-52910",
                        "V2_KERNEL_ENV=kernel/ubuntu-24.04/6.8.0-146",
                    ]
                )
                + "\n",
            )
            self._write(
                root,
                "vul/cve-2026-52910-fix/Dockerfile",
                "ARG REGISTRY=ghcr.io\nARG NAMESPACE=ctrsploit\nARG VERSION_IMAGE=0.1.0\nFROM ${REGISTRY}/${NAMESPACE}/cve-2026-52910:ctr_v${VERSION_IMAGE}\n",
            )

            res = ci_dag.build_dag(
                root,
                [
                    "vul/cve-2026-52910-fix/.env",
                    "vul/cve-2026-52910/.env",
                    "kernel/ubuntu-24.04/6.8.0-146/.env",
                    "kernel/ubuntu-24.04/6.8.0-142/.env",
                ],
            )
            self.assertEqual(
                res["waves"],
                [
                    ["kernel/ubuntu-24.04/6.8.0-142", "kernel/ubuntu-24.04/6.8.0-146"],
                    ["vul/cve-2026-52910"],
                    ["vul/cve-2026-52910-fix"],
                ],
            )
            self.assertIn("kernel/ubuntu-24.04/6.8.0-142", res["edges"]["vul/cve-2026-52910"])
            self.assertIn("vul/cve-2026-52910", res["edges"]["vul/cve-2026-52910-fix"])
            self.assertIn("kernel/ubuntu-24.04/6.8.0-146", res["edges"]["vul/cve-2026-52910-fix"])

    def test_v1_dockerfile_from_and_ci_dqd_builder(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            self._write(root, "dqd/cgroup-v1-builder/.env", "VERSION=v0.1.0\nIMAGE=cgroup-v1-builder\n")
            self._write(root, "dqd/cgroup-v1-builder/Dockerfile", "FROM ubuntu:20.04\n")
            self._write(root, "k8s/base/.env", "VERSION=v0.1.0\nIMAGE=k8s-base\n")
            self._write(root, "k8s/base/Dockerfile", "FROM ubuntu:24.04\n")
            self._write(
                root,
                "k8s/init/.env",
                "VERSION=v0.1.0\nIMAGE=k8s-init\nCI_DQD_BUILDER=dqd/cgroup-v1-builder\n",
            )
            self._write(
                root,
                "k8s/init/Dockerfile",
                "ARG VERSION_IMAGE=0.1.0\nFROM ghcr.io/ctrsploit/k8s-base:ctr_v${VERSION_IMAGE} AS pre\nFROM pre AS final\n",
            )
            self._write(root, "k8s/calico/.env", "VERSION=v0.1.0\nIMAGE=k8s-calico\n")
            self._write(
                root,
                "k8s/calico/Dockerfile",
                "FROM ghcr.io/ctrsploit/k8s-init:ctr_v0.1.0\n",
            )

            res = ci_dag.build_dag(root, ["k8s/calico", "k8s/init", "k8s/base", "dqd/cgroup-v1-builder"])
            self.assertEqual(
                res["waves"],
                [
                    ["dqd/cgroup-v1-builder", "k8s/base"],
                    ["k8s/init"],
                    ["k8s/calico"],
                ],
            )

    def test_cluster_collapse_ignores_internal_self_edge(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            self._write(root, "k8s/base/.env", "VERSION=v0.1.0\nIMAGE=k8s-base\nBUILDER=v2\n")
            self._write(root, "k8s/base/Dockerfile", "FROM ubuntu:24.04\n")
            self._write(root, "k8s/calico/.env", "VERSION=v0.1.0\nIMAGE=k8s-calico\nBUILDER=v2\n")
            self._write(root, "k8s/calico/Dockerfile", "FROM ghcr.io/ctrsploit/k8s-base:ctr_v0.1.0\n")
            self._write(root, "k8s/cluster/.env", "BUILDER=v2\n")
            self._write(
                root,
                "k8s/cluster/master/.env",
                "VERSION=v0.1.0\nIMAGE=k8s-master\nBUILDER=v2\nV2_PARENT_ENV=k8s/base\n",
            )
            self._write(
                root,
                "k8s/cluster/master/Dockerfile",
                "FROM ghcr.io/ctrsploit/k8s-calico:ctr_v0.1.0\n",
            )
            self._write(
                root,
                "k8s/cluster/worker/.env",
                "VERSION=v0.1.0\nIMAGE=k8s-worker\nBUILDER=v2\nV2_PARENT_ENV=k8s/base\nV2_SHARED_DATA_ENV=k8s/cluster/master\n",
            )
            self._write(
                root,
                "k8s/cluster/worker/Dockerfile",
                "FROM ghcr.io/ctrsploit/k8s-base:ctr_v0.1.0\n",
            )

            res = ci_dag.build_dag(
                root,
                [
                    "k8s/cluster/master/.env",
                    "k8s/cluster/worker/.env",
                    "k8s/calico/.env",
                    "k8s/base/.env",
                ],
            )
            self.assertEqual(
                res["waves"],
                [
                    ["k8s/base"],
                    ["k8s/calico"],
                    ["k8s/cluster"],
                ],
            )

    def test_dqd_v2_runtime_precedes_v2_envs(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            self._write(root, "dqd/v2/.env", "VERSION=v2.0.5\nIMAGE=dqd\n")
            self._write(root, "dqd/v2/Dockerfile", "FROM alpine:3.21\n")
            self._write(
                root,
                "dqd/v2-builder/.env",
                "VERSION=v2.1.0\nIMAGE=dqd-builder\nBUILDER=v2\nCI_MAKE_TARGETS=ctr push-ctr\n",
            )
            self._write(root, "dqd/v2-builder/Dockerfile", "FROM alpine:3.21\n")
            self._write(root, "ubuntu/24.04/.env", "VERSION=v0.5.2\nIMAGE=ubuntu-24.04\nBUILDER=v2\n")
            self._write(root, "ubuntu/24.04/Dockerfile", "FROM ubuntu:24.04\n")

            res = ci_dag.build_dag(root, ["ubuntu/24.04", "dqd/v2", "dqd/v2-builder"])
            self.assertEqual(res["waves"], [["dqd/v2", "dqd/v2-builder"], ["ubuntu/24.04"]])

    def test_external_registry_image_does_not_create_false_edge(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            self._write(root, "base/ubuntu/.env", "VERSION=v0.1.0\nIMAGE=ubuntu\n")
            self._write(root, "base/ubuntu/Dockerfile", "FROM ubuntu:24.04\n")
            self._write(root, "app/foo/.env", "VERSION=v0.1.0\nIMAGE=foo\n")
            self._write(
                root,
                "app/foo/Dockerfile",
                "FROM docker.io/library/ubuntu:latest\nCOPY --from=quay.io/other/ubuntu:v0.1.0 /a /b\n",
            )

            res = ci_dag.build_dag(root, ["base/ubuntu", "app/foo"])
            self.assertEqual(res["waves"], [["app/foo", "base/ubuntu"]])

    def test_normalize_env_dir_dotdot(self) -> None:
        self.assertEqual(ci_dag.normalize_env_dir("./vul/../ubuntu/24.04/.env"), "ubuntu/24.04")
        self.assertEqual(ci_dag.normalize_env_dir("ubuntu//24.04/"), "ubuntu/24.04")

    def test_make_workflow_wave_consistency(self) -> None:
        try:
            import yaml  # type: ignore[import-not-found]
        except ImportError:
            self.skipTest("PyYAML not installed")
        repo_root = Path(__file__).resolve().parent.parent
        make_wf = yaml.safe_load((repo_root / ".github/workflows/make.yml").read_text(encoding="utf-8"))
        wave_wf = yaml.safe_load((repo_root / ".github/workflows/make-wave.yml").read_text(encoding="utf-8"))

        # Verify reusable wave workflow contract.
        self.assertIn("workflow_call", wave_wf[True])
        self.assertIn("env_paths", wave_wf[True]["workflow_call"]["inputs"])
        self.assertEqual(wave_wf["permissions"], {"contents": "read", "packages": "write"})
        self.assertEqual(
            wave_wf["jobs"]["build"]["strategy"]["matrix"]["env_path"],
            "${{ fromJson(inputs.env_paths) }}",
        )

        # Verify caller workflow outputs and wave chain.
        jobs = make_wf["jobs"]
        detect = jobs["detect-version-change"]
        self.assertEqual(
            detect["outputs"],
            {
                "wave_count": "${{ steps.collect.outputs.wave_count }}",
                "waves": "${{ steps.collect.outputs.waves }}",
            },
        )
        self.assertIn(f"--max-waves {ci_dag.DEFAULT_MAX_WAVES}", detect["steps"][1]["run"])
        for i in range(ci_dag.DEFAULT_MAX_WAVES):
            job = jobs[f"wave-{i}"]
            expected_needs = "detect-version-change" if i == 0 else ["detect-version-change", f"wave-{i - 1}"]
            self.assertEqual(job["needs"], expected_needs)
            self.assertEqual(
                job["if"],
                f"fromJson(needs.detect-version-change.outputs.wave_count) > {i}",
            )
            self.assertEqual(job["uses"], "./.github/workflows/make-wave.yml")
            self.assertEqual(
                job["with"]["env_paths"],
                f"${{{{ toJson(fromJson(needs.detect-version-change.outputs.waves)[{i}]) }}}}",
            )
            self.assertEqual(job["secrets"], "inherit")

    def test_old_tag_reference_does_not_create_false_edge(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            self._write(root, "parent/.env", "VERSION=v0.2.0\nIMAGE=parent\n")
            self._write(root, "parent/Dockerfile", "FROM ubuntu:24.04\n")
            self._write(root, "child/.env", "VERSION=v0.1.0\nIMAGE=child\n")
            self._write(root, "child/Dockerfile", "FROM ghcr.io/ctrsploit/parent:ctr_v0.1.0\n")

            res = ci_dag.build_dag(root, ["parent", "child"])
            self.assertEqual(res["waves"], [["child", "parent"]])

    def test_cycle_detection(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            self._write(root, "a/.env", "VERSION=v0.1.0\nIMAGE=a\nBUILDER=v2\nV2_PARENT_ENV=b\n")
            self._write(root, "b/.env", "VERSION=v0.1.0\nIMAGE=b\nBUILDER=v2\nV2_PARENT_ENV=a\n")
            with self.assertRaisesRegex(ValueError, "dependency cycle"):
                ci_dag.build_dag(root, ["a", "b"])

    def test_max_waves_enforced(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            self._write(root, "a/.env", "VERSION=v0.1.0\nIMAGE=a\nBUILDER=v2\n")
            self._write(root, "b/.env", "VERSION=v0.1.0\nIMAGE=b\nBUILDER=v2\nV2_PARENT_ENV=a\n")
            self._write(root, "c/.env", "VERSION=v0.1.0\nIMAGE=c\nBUILDER=v2\nV2_PARENT_ENV=b\n")
            with self.assertRaisesRegex(ValueError, "exceeding --max-waves=2"):
                ci_dag.build_dag(root, ["a", "b", "c"], max_waves=2)

    def test_github_outputs_format(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            out_file = root / "gh_out.txt"
            res = {
                "changed": True,
                "nodes": ["a", "b"],
                "edges": {"b": {"a": ["V2_PARENT_ENV"]}},
                "waves": [["a"], ["b"]],
                "wave_count": 2,
            }
            ci_dag.write_github_outputs(out_file, res)
            lines = dict(line.split("=", 1) for line in out_file.read_text().splitlines())
            self.assertEqual(lines["changed"], "true")
            self.assertEqual(lines["wave_count"], "2")
            self.assertEqual(json.loads(lines["waves"]), [["a"], ["b"]])

    def test_real_repo_kubernetes_chain(self) -> None:
        repo_root = Path(__file__).resolve().parent.parent
        chain = [
            "kubernetes/v1.37.2/containerd/v2.4.4/calico/default",
            "kubernetes/v1.37.2/containerd/v2.4.4/init",
            "kubernetes/v1.37.2/containerd/v2.4.4/base",
            "containerd/v2.4.4",
            "runc/v1.6.1",
            "ubuntu/24.04",
        ]
        res = ci_dag.build_dag(repo_root, chain)
        self.assertEqual(
            res["waves"],
            [
                ["ubuntu/24.04"],
                ["runc/v1.6.1"],
                ["containerd/v2.4.4"],
                ["kubernetes/v1.37.2/containerd/v2.4.4/base"],
                ["kubernetes/v1.37.2/containerd/v2.4.4/init"],
                ["kubernetes/v1.37.2/containerd/v2.4.4/calico/default"],
            ],
        )


    def test_v2_kernel_mode_does_not_depend_on_dqd_v2(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            self._write(root, "dqd/v2/.env", "VERSION=v2.0.5\nIMAGE=dqd\n")
            self._write(root, "dqd/v2/Dockerfile", "FROM alpine:3.21\n")
            self._write(
                root,
                "kernel/ubuntu-24.04/6.8.0-142/.env",
                "VERSION=v0.2.0\nIMAGE=kernel-ubuntu-24.04-6.8.0-142\nBUILDER=v2\nV2_MODE=kernel\n",
            )
            self._write(root, "kernel/ubuntu-24.04/6.8.0-142/Dockerfile", "FROM ubuntu:24.04\n")
            res = ci_dag.build_dag(root, ["dqd/v2/.env", "kernel/ubuntu-24.04/6.8.0-142/.env"])
            self.assertEqual(res["waves"], [["dqd/v2", "kernel/ubuntu-24.04/6.8.0-142"]])
            self.assertEqual(res["edges"], {})


if __name__ == "__main__":
    unittest.main()
