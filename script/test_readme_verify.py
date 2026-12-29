#!/usr/bin/env python3
"""Unit tests for script/readme_verify.py."""

from __future__ import annotations

import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import readme_verify  # noqa: E402

SCRIPT_PATH = Path(__file__).resolve().parent / "readme_verify.py"

SAMPLE_README = """# runc v1.5.2

## usage

### Run a container with runc

```shell
root@runc-1-5-2:~# runc list
<!-- VERIFY -->
```

### versions

```shell
root@runc-1-5-2:~# runc --version
<!-- VERIFY -->
root@runc-1-5-2:~# uname -r
<!-- VERIFY -->
root@runc-1-5-2:~# true
<!-- VERIFY -->
```
"""


class TestReadmeVerify(unittest.TestCase):
    def test_parse_entries_and_versions_only_filter(self) -> None:
        all_entries = readme_verify.parse_verify_entries(SAMPLE_README)
        self.assertEqual(
            [e.command for e in all_entries],
            ["runc list", "runc --version", "uname -r", "true"],
        )
        self.assertEqual(
            [e.in_versions_section for e in all_entries],
            [False, True, True, True],
        )

        ver_entries = readme_verify.parse_verify_entries(SAMPLE_README, versions_only=True)
        self.assertEqual(
            [e.command for e in ver_entries],
            ["runc --version", "uname -r", "true"],
        )

    def test_parse_rejects_inline_placeholder_and_missing_prompt(self) -> None:
        with self.assertRaises(ValueError):
            readme_verify.parse_verify_entries("root@host:~# uname -r <!-- VERIFY -->\n")
        with self.assertRaises(ValueError):
            readme_verify.parse_verify_entries("not a prompt line\n<!-- VERIFY -->\n")

    def test_dry_run_and_write_fill_outputs_and_strip_ssh_noise(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            env_dir = root / "runc" / "v1.5.2"
            env_dir.mkdir(parents=True)
            readme = env_dir / "README.md"
            readme.write_text(SAMPLE_README, encoding="utf-8")

            exec_cmd = (
                'case "$DQD_VERIFY_CMD" in '
                '"runc list") printf "Warning: Permanently added \'[127.0.0.1]:10152\' (ED25519) to the list of known hosts.\\nID   PID   STATUS\\n";; '
                '"runc --version") printf "runc version 1.5.2\\ncommit: abc123   \\n";; '
                '"uname -r") printf "6.8.0-142-generic\\r\\n";; '
                '"true") true;; '
                'esac'
            )

            # Dry run prints diff and leaves file untouched
            dry = subprocess.run(
                [
                    sys.executable,
                    str(SCRIPT_PATH),
                    "--repo",
                    str(root),
                    "--runner",
                    "custom",
                    "--exec-cmd",
                    exec_cmd,
                    "runc/v1.5.2",
                ],
                capture_output=True,
                text=True,
            )
            self.assertEqual(dry.returncode, 0, dry.stderr)
            self.assertIn("-<!-- VERIFY -->", dry.stdout)
            self.assertIn("+runc version 1.5.2", dry.stdout)
            self.assertEqual(readme.read_text(encoding="utf-8"), SAMPLE_README)

            # --write updates file cleanly
            write_proc = subprocess.run(
                [
                    sys.executable,
                    str(SCRIPT_PATH),
                    "--repo",
                    str(root),
                    "--runner",
                    "custom",
                    "--exec-cmd",
                    exec_cmd,
                    "--write",
                    "runc/v1.5.2",
                ],
                capture_output=True,
                text=True,
            )
            self.assertEqual(write_proc.returncode, 0, write_proc.stderr)
            updated = readme.read_text(encoding="utf-8")
            self.assertNotIn("<!-- VERIFY -->", updated)
            self.assertNotIn("Warning: Permanently added", updated)
            self.assertIn("runc version 1.5.2\ncommit: abc123\n", updated)
            self.assertIn("6.8.0-142-generic\n", updated)
            # Empty stdout command replaces placeholder with blank line
            self.assertIn("root@runc-1-5-2:~# true\n\n```", updated)

            # --check passes after --write
            chk = subprocess.run(
                [sys.executable, str(SCRIPT_PATH), "--repo", str(root), "--check", "runc/v1.5.2"],
                capture_output=True,
                text=True,
            )
            self.assertEqual(chk.returncode, 0, chk.stderr)

    def test_nonzero_command_blocks_and_preserves_file(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            env_dir = root / "runc" / "v1.5.2"
            env_dir.mkdir(parents=True)
            readme = env_dir / "README.md"
            readme.write_text(SAMPLE_README, encoding="utf-8")

            exec_cmd = (
                'if [ "$DQD_VERIFY_CMD" = "runc --version" ]; then '
                'echo "runc: command not found" >&2; exit 127; fi; echo ok'
            )
            proc = subprocess.run(
                [
                    sys.executable,
                    str(SCRIPT_PATH),
                    "--repo",
                    str(root),
                    "--runner",
                    "custom",
                    "--exec-cmd",
                    exec_cmd,
                    "--write",
                    "runc/v1.5.2",
                ],
                capture_output=True,
                text=True,
            )
            self.assertNotEqual(proc.returncode, 0)
            self.assertIn("exit 127", proc.stderr)
            self.assertIn("runc --version", proc.stderr)
            # File must remain untouched on failure
            self.assertEqual(readme.read_text(encoding="utf-8"), SAMPLE_README)

    def test_check_fails_on_stale_markers(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            env_dir = root / "ubuntu" / "24.04"
            env_dir.mkdir(parents=True)
            (env_dir / "README.md").write_text(
                "root@u:~# docker ps\n<container-id>\n<!-- VERIFY -->\n",
                encoding="utf-8",
            )
            chk = subprocess.run(
                [sys.executable, str(SCRIPT_PATH), "--repo", str(root), "--check", "ubuntu/24.04"],
                capture_output=True,
                text=True,
            )
            self.assertNotEqual(chk.returncode, 0)
            self.assertIn("<container-id>", chk.stderr)
            self.assertIn("<!-- VERIFY -->", chk.stderr)

    def test_dqd_runner_passes_single_command_arg(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            env_dir = root / "runc" / "v1.5.2"
            env_dir.mkdir(parents=True)
            (env_dir / "README.md").write_text(
                "### versions\n\n```shell\nroot@runc:~# runc --version\n<!-- VERIFY -->\n```\n",
                encoding="utf-8",
            )
            mock_dqd = root / "mock-dqd"
            mock_dqd.write_text(
                '#!/usr/bin/env bash\n'
                'set -euo pipefail\n'
                'if [ "$#" -ne 3 ] || [ "$1" != "ssh" ] || [ "$2" != "runc/v1.5.2" ]; then\n'
                '    echo "unexpected args ($#): $*" >&2\n'
                '    exit 2\n'
                'fi\n'
                'if [ "$3" != "runc --version" ]; then\n'
                '    echo "unexpected cmd arg: $3" >&2\n'
                '    exit 2\n'
                'fi\n'
                'echo "runc version 1.5.2"\n',
                encoding="utf-8",
            )
            mock_dqd.chmod(0o755)

            proc = subprocess.run(
                [
                    sys.executable,
                    str(SCRIPT_PATH),
                    "--repo",
                    str(root),
                    "--runner",
                    "dqd",
                    "--dqd-bin",
                    str(mock_dqd),
                    "runc/v1.5.2",
                ],
                capture_output=True,
                text=True,
            )
            self.assertEqual(proc.returncode, 0, proc.stderr)
            self.assertIn("+runc version 1.5.2", proc.stdout)


if __name__ == "__main__":
    unittest.main()
