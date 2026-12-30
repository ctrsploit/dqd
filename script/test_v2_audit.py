#!/usr/bin/env python3
"""Unit tests for script/v2_audit.py."""

from __future__ import annotations

import hashlib
import json
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import v2_audit  # noqa: E402


class TestV2Audit(unittest.TestCase):
    def _write(self, root: Path, rel: str, content: str) -> Path:
        path = root / rel
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(content, encoding="utf-8")
        return path

    def _build_sample_repo(self, root: Path) -> None:
        self._write(
            root,
            "ubuntu/24.04/.env",
            "VERSION=v0.5.1\nIMAGE=ubuntu-24.04\nBUILDER=v2\nV2_ENABLE_AGENT=true\n",
        )
        self._write(root, "ubuntu/24.04/Dockerfile", "FROM ubuntu:24.04\n")

        self._write(
            root,
            "runc/v1.5.2/.env",
            "VERSION=v0.2.1\nIMAGE=runc-v1.5.2\nBUILDER=v2\nV2_PARENT_ENV=ubuntu/24.04\n",
        )
        self._write(
            root,
            "runc/v1.5.2/Dockerfile",
            "ARG REGISTRY=ghcr.io\nARG NAMESPACE=ctrsploit\nFROM ${REGISTRY}/${NAMESPACE}/ubuntu-24.04:ctr_v0.5.1\n",
        )

        self._write(
            root,
            "runc/v1.2.5/.env",
            "VERSION=v0.1.0\nIMAGE=runc-v1.2.5\n",
        )
        self._write(
            root,
            "runc/v1.2.5/Dockerfile",
            "FROM ghcr.io/ctrsploit/ubuntu-24.04:ctr_v0.5.1\n",
        )

        self._write(
            root,
            "vul/cve-2026-test/.env",
            "VERSION=v0.1.0\nIMAGE=cve-2026-test\nBUILDER=v2\nV2_PARENT_ENV=runc/v1.5.2\n",
        )
        self._write(
            root,
            "vul/cve-2026-test/Dockerfile",
            "FROM ghcr.io/ctrsploit/runc-v1.5.2:ctr_v0.2.1\n",
        )

    def test_stats_counts_and_component_filter(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            self._build_sample_repo(root)

            stats = v2_audit.compute_stats(root)
            self.assertEqual(stats["total"], 4)
            self.assertEqual(stats["v2"], 3)
            self.assertEqual(stats["v1"], 1)
            self.assertEqual(stats["v2_pct"], 75.0)

            runc_stats = v2_audit.compute_stats(root, component_filter="runc")
            self.assertEqual(runc_stats["total"], 2)
            self.assertEqual(runc_stats["v2"], 1)
            self.assertEqual(runc_stats["v1"], 1)

    def test_impact_direct_and_transitive(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            self._build_sample_repo(root)

            impact = v2_audit.compute_impact(root, "ubuntu/24.04")
            self.assertEqual(impact["direct_count"], 2)
            self.assertEqual(impact["transitive_count"], 3)
            direct_paths = [d["path"] for d in impact["direct_dependents"]]
            self.assertEqual(direct_paths, ["runc/v1.2.5", "runc/v1.5.2"])
            trans_paths = {d["path"] for d in impact["transitive_dependents"]}
            self.assertEqual(
                trans_paths, {"runc/v1.2.5", "runc/v1.5.2", "vul/cve-2026-test"}
            )

    def test_check_new_v2_gate(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            subprocess.run(["git", "-C", str(root), "init", "-q"], check=True)
            subprocess.run(
                ["git", "-C", str(root), "config", "user.email", "test@example.com"],
                check=True,
            )
            subprocess.run(
                ["git", "-C", str(root), "config", "user.name", "Test"], check=True
            )

            # Existing v1 env committed on base branch should be ignored.
            self._write(root, "runc/v1.0.0/.env", "VERSION=v0.1.0\nIMAGE=runc-v1.0.0\n")
            subprocess.run(["git", "-C", str(root), "add", "."], check=True)
            subprocess.run(
                [
                    "git",
                    "-C",
                    str(root),
                    "-c",
                    "commit.gpgsign=false",
                    "commit",
                    "-q",
                    "-m",
                    "base",
                ],
                check=True,
            )
            base_sha = subprocess.check_output(
                ["git", "-C", str(root), "rev-parse", "HEAD"], text=True
            ).strip()

            # Newly added v2 env passes.
            self._write(
                root,
                "runc/v1.6.0/.env",
                "VERSION=v0.1.0\nIMAGE=runc-v1.6.0\nBUILDER=v2\n",
            )
            # Newly added v1 env with explicit exemption passes.
            self._write(
                root,
                "runc/v0.0.9/.env",
                "# V1_LEGACY_OK: requires legacy 3.x d2vm workflow\nVERSION=v0.1.0\nIMAGE=runc-v0.0.9\n",
            )
            res_ok = v2_audit.check_new_v2(root, base_ref=base_sha)
            self.assertTrue(res_ok["ok"])
            self.assertEqual(res_ok["checked_count"], 2)
            statuses = {r["path"]: r["status"] for r in res_ok["results"]}
            self.assertEqual(statuses["runc/v1.6.0"], "ok")
            self.assertEqual(statuses["runc/v0.0.9"], "exempted")

            # Newly added unexempted v1 env fails with non-zero CLI exit code.
            self._write(
                root,
                "runc/v1.6.2/.env",
                "VERSION=v0.1.0\nIMAGE=runc-v1.6.2\n",
            )
            res_fail = v2_audit.check_new_v2(root, base_ref=base_sha)
            self.assertFalse(res_fail["ok"])
            self.assertEqual(res_fail["violation_count"], 1)
            self.assertEqual(res_fail["violations"][0]["path"], "runc/v1.6.2")
            rc = v2_audit.main(
                ["--repo", str(root), "check-new-v2", "--base-ref", base_sha]
            )
            self.assertEqual(rc, 1)

    def test_check_reuse_config_missing_parent_env_fails(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            self._build_sample_repo(root)
            # Negative sample: BUILDER=v2 referencing ubuntu/24.04 in Dockerfile but omitting V2_PARENT_ENV.
            self._write(
                root,
                "runc/v1.9.9/.env",
                "VERSION=v0.1.0\nIMAGE=runc-v1.9.9\nBUILDER=v2\n",
            )
            self._write(
                root,
                "runc/v1.9.9/Dockerfile",
                "FROM ghcr.io/ctrsploit/ubuntu-24.04:ctr_v0.5.1\n",
            )
            cfg = v2_audit.check_parent_env_config(root, "runc/v1.9.9")
            self.assertFalse(cfg["ok"])
            self.assertIn("V2_PARENT_ENV", cfg["issues"][0])
            rc = v2_audit.main(
                [
                    "--repo",
                    str(root),
                    "check-reuse",
                    "--env",
                    "runc/v1.9.9",
                    "--check-config-only",
                ]
            )
            self.assertEqual(rc, 1)

    def test_check_reuse_manifest_positive_and_negative(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            self._build_sample_repo(root)

            parent_mf = {
                "schemaVersion": 2,
                "layers": [
                    {"digest": "sha256:aaa", "size": 30 * 1024 * 1024},
                    {"digest": "sha256:bbb", "size": 100 * 1024 * 1024},
                    {"digest": "sha256:ccc", "size": 36 * 1024 * 1024},
                ],
            }
            good_child_mf = {
                "schemaVersion": 2,
                "layers": [
                    {"digest": "sha256:aaa", "size": 30 * 1024 * 1024},
                    {"digest": "sha256:bbb", "size": 100 * 1024 * 1024},
                    {"digest": "sha256:ccc", "size": 36 * 1024 * 1024},
                    {"digest": "sha256:ddd", "size": 6 * 1024 * 1024},
                ],
            }
            bad_child_mf = {
                "schemaVersion": 2,
                "layers": [
                    {"digest": "sha256:xxx", "size": 172 * 1024 * 1024},
                ],
            }

            p_path = self._write(root, "parent.json", json.dumps(parent_mf))
            g_path = self._write(root, "good.json", json.dumps(good_child_mf))
            b_path = self._write(root, "bad.json", json.dumps(bad_child_mf))

            res_ok = v2_audit.run_check_reuse(
                repo_root=root,
                env_rel="runc/v1.5.2",
                parent_envs=[],
                registry="ghcr.io",
                namespace="ctrsploit",
                arch="amd64",
                manifest_file=str(g_path),
                parent_manifest_files=[str(p_path)],
                min_shared_layers=3,
                check_config_only=False,
            )
            self.assertTrue(res_ok["ok"])
            self.assertEqual(res_ok["reuse"]["shared_layers"], 3)
            self.assertEqual(res_ok["reuse"]["shared_prefix_layers"], 3)
            self.assertEqual(res_ok["reuse"]["added_mib"], 6.0)

            rc_bad = v2_audit.main(
                [
                    "--repo",
                    str(root),
                    "check-reuse",
                    "--env",
                    "runc/v1.5.2",
                    "--manifest-file",
                    str(b_path),
                    "--parent-manifest-file",
                    str(p_path),
                    "--min-shared-layers",
                    "1",
                ]
            )
            self.assertEqual(rc_bad, 1)

    def test_load_local_oci_layout_dir(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            oci_dir = Path(tmp) / "oci"
            mf = {
                "schemaVersion": 2,
                "layers": [{"digest": "sha256:111", "size": 1024}],
            }
            mf_bytes = json.dumps(mf).encode("utf-8")
            mf_digest = "sha256:" + hashlib.sha256(mf_bytes).hexdigest()
            blob_dir = oci_dir / "blobs" / "sha256"
            blob_dir.mkdir(parents=True)
            (blob_dir / mf_digest.split(":", 1)[1]).write_bytes(mf_bytes)
            index = {
                "schemaVersion": 2,
                "manifests": [
                    {
                        "digest": mf_digest,
                        "size": len(mf_bytes),
                        "platform": {"os": "linux", "architecture": "amd64"},
                    }
                ],
            }
            (oci_dir / "index.json").write_text(json.dumps(index), encoding="utf-8")

            loaded = v2_audit.load_local_manifest(oci_dir, arch="amd64")
            self.assertEqual(loaded["layers"][0]["digest"], "sha256:111")

    def test_check_reuse_config_standalone_rootfs_exemption(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            self._write(
                root,
                "centos/stream9/.env",
                "VERSION=v0.3.0\nIMAGE=centos-stream9\nBUILDER=v2\n",
            )
            self._write(
                root,
                "runc/selinux/.env",
                "VERSION=v0.2.0\nIMAGE=runc-selinux\nBUILDER=v2\n"
                "# V2_STANDALONE_ROOTFS_OK: SELinux /.autorelabel needs full rootfs\n",
            )
            self._write(
                root,
                "runc/selinux/Dockerfile",
                "FROM ghcr.io/ctrsploit/centos-stream9:ctr_v0.3.0\n",
            )
            cfg = v2_audit.check_parent_env_config(root, "runc/selinux")
            self.assertTrue(cfg["ok"], cfg["issues"])


if __name__ == "__main__":
    unittest.main()
