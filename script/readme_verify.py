#!/usr/bin/env python3
"""Automate filling <!-- VERIFY --> placeholders in environment README.md files.

Zero third-party dependencies (Python 3 standard library + sibling script/ci_dag.py).

Examples:
  # List placeholders and extracted commands without executing
  python3 script/readme_verify.py --list runc/v1.5.2

  # Execute commands in running environment and preview unified diff
  python3 script/readme_verify.py runc/v1.5.2

  # Execute commands and update README.md in place (aborts on any non-zero exit)
  python3 script/readme_verify.py --write runc/v1.5.2

  # Verify no <!-- VERIFY --> placeholders or SSH noise remain
  python3 script/readme_verify.py --check runc/v1.5.2
"""

from __future__ import annotations

import argparse
import difflib
import os
import re
import shutil
import subprocess
import sys
from dataclasses import dataclass
from pathlib import Path
from typing import Callable, List, Optional, Sequence, Tuple

sys.path.insert(0, str(Path(__file__).resolve().parent))
import ci_dag  # noqa: E402

PLACEHOLDER = "<!-- VERIFY -->"
PROMPT_RE = re.compile(
    r"^(?P<prompt>[A-Za-z0-9._-]+@[A-Za-z0-9._-]+:[^#$\n]*[#$])\s+(?P<cmd>.+?)\s*$"
)
SSH_NOISE_RE = re.compile(
    r"^Warning:\s+Permanently added\b.*to the list of known hosts\.\s*$"
)
STALE_CHECK_RE = re.compile(r"<!--\s*VERIFY\s*-->|<container-id>|Warning:\s+Permanently added")


@dataclass(frozen=True)
class VerifyEntry:
    line_index: int  # 0-based index of the <!-- VERIFY --> line
    prompt_line: str
    command: str
    in_versions_section: bool


def parse_verify_entries(
    readme_text: str, versions_only: bool = False
) -> List[VerifyEntry]:
    """Parse all standalone <!-- VERIFY --> lines and their preceding prompt commands."""
    lines = readme_text.splitlines()
    entries: List[VerifyEntry] = []
    in_versions = False

    for idx, line in enumerate(lines):
        stripped = line.strip()
        if stripped.startswith("#"):
            heading = stripped.lstrip("#").strip().lower()
            if heading == "versions":
                in_versions = True
            elif in_versions and (stripped.startswith("## ") or stripped.startswith("### ")):
                in_versions = False

        if PLACEHOLDER not in line:
            continue
        if stripped != PLACEHOLDER:
            raise ValueError(
                f"line {idx + 1}: {PLACEHOLDER} must appear on its own line (got: {line!r})"
            )
        if idx == 0:
            raise ValueError(
                f"line {idx + 1}: {PLACEHOLDER} has no preceding prompt command line"
            )
        prev = lines[idx - 1]
        match = PROMPT_RE.match(prev.strip())
        if not match:
            raise ValueError(
                f"line {idx + 1}: line above {PLACEHOLDER} is not a valid prompt command: {prev!r}"
            )
        if versions_only and not in_versions:
            continue
        entries.append(
            VerifyEntry(
                line_index=idx,
                prompt_line=prev,
                command=match.group("cmd"),
                in_versions_section=in_versions,
            )
        )
    return entries


def normalize_captured_output(raw: str) -> List[str]:
    """Normalize command stdout for README insertion (trim noise and trailing blanks)."""
    text = raw.replace("\r\n", "\n").replace("\r", "\n")
    out_lines: List[str] = []
    for line in text.split("\n"):
        if SSH_NOISE_RE.match(line.strip()):
            continue
        out_lines.append(line.rstrip())
    while out_lines and out_lines[-1] == "":
        out_lines.pop()
    if not out_lines:
        # Per dqd-verify convention: command with empty stdout replaces placeholder with a blank line.
        return [""]
    return out_lines


def render_verified_readme(
    readme_text: str,
    entries: Sequence[VerifyEntry],
    outputs: Sequence[str],
) -> str:
    """Replace each VerifyEntry line with normalized command output."""
    if len(entries) != len(outputs):
        raise ValueError("entries and outputs length mismatch")
    trailing_newline = readme_text.endswith("\n")
    lines = readme_text.splitlines()
    replacements = {
        entry.line_index: normalize_captured_output(raw)
        for entry, raw in zip(entries, outputs)
    }
    new_lines: List[str] = []
    for idx, line in enumerate(lines):
        if idx in replacements:
            new_lines.extend(replacements[idx])
        else:
            new_lines.append(line)
    result = "\n".join(new_lines)
    if trailing_newline:
        result += "\n"
    return result


def check_readme_clean(readme_text: str) -> List[Tuple[int, str]]:
    """Return list of (1-based line_no, line) containing stale placeholders or SSH noise."""
    issues: List[Tuple[int, str]] = []
    for idx, line in enumerate(readme_text.splitlines(), start=1):
        if STALE_CHECK_RE.search(line):
            issues.append((idx, line))
    return issues


def resolve_runner(
    repo_root: Path,
    env_rel: str,
    runner: str,
    dqd_bin: Optional[str] = None,
    ssh_host: Optional[str] = None,
    exec_cmd: Optional[str] = None,
    timeout: int = 60,
) -> Callable[[str], subprocess.CompletedProcess]:
    """Build an executor callable(command) -> CompletedProcess."""
    if runner == "custom":
        if not exec_cmd:
            raise ValueError("--exec-cmd is required when --runner=custom")

        def run_custom(cmd: str) -> subprocess.CompletedProcess:
            env = dict(os.environ)
            env["DQD_VERIFY_CMD"] = cmd
            return subprocess.run(
                ["bash", "-lc", exec_cmd],
                env=env,
                capture_output=True,
                text=True,
                timeout=timeout,
            )

        return run_custom

    chosen_dqd: Optional[str] = None
    if runner in ("auto", "dqd"):
        if dqd_bin:
            chosen_dqd = dqd_bin
        elif (repo_root / "bin" / "dqd").is_file() and os.access(
            repo_root / "bin" / "dqd", os.X_OK
        ):
            chosen_dqd = str(repo_root / "bin" / "dqd")
        else:
            chosen_dqd = shutil.which("dqd")
        if runner == "dqd" and not chosen_dqd:
            raise RuntimeError("dqd binary not found (pass --dqd-bin or run `make cli`)")

    if chosen_dqd:
        def run_dqd(cmd: str) -> subprocess.CompletedProcess:
            # dqd ssh joins args[1:] and passes the command string directly to guest /bin/sh -c.
            return subprocess.run(
                [chosen_dqd, "ssh", env_rel, cmd],
                cwd=str(repo_root),
                capture_output=True,
                text=True,
                timeout=timeout,
            )

        return run_dqd

    host = ssh_host
    if not host:
        env_file = repo_root / env_rel / ".env"
        kv = ci_dag.parse_env_file(env_file) if env_file.is_file() else {}
        image = kv.get("IMAGE", "").strip()
        if not image:
            raise RuntimeError(
                f"cannot derive SSH host alias (missing IMAGE in {env_file}); pass --ssh-host"
            )
        host = f"dqd-{image}"

    def run_ssh(cmd: str) -> subprocess.CompletedProcess:
        return subprocess.run(
            ["ssh", "-o", "BatchMode=yes", host, cmd],
            capture_output=True,
            text=True,
            timeout=timeout,
        )

    return run_ssh


def execute_and_capture(
    entries: Sequence[VerifyEntry],
    executor: Callable[[str], subprocess.CompletedProcess],
) -> List[str]:
    """Run every entry command in order; fail fast on any non-zero exit code."""
    outputs: List[str] = []
    for entry in entries:
        proc = executor(entry.command)
        if proc.returncode != 0:
            err_detail = (proc.stderr or proc.stdout or "").strip()
            raise RuntimeError(
                f"line {entry.line_index + 1}: command failed (exit {proc.returncode}): "
                f"{entry.command!r}"
                + (f"\n{err_detail}" if err_detail else "")
            )
        outputs.append(proc.stdout)
    return outputs


def build_unified_diff(old_text: str, new_text: str, rel_label: str) -> str:
    return "".join(
        difflib.unified_diff(
            old_text.splitlines(keepends=True),
            new_text.splitlines(keepends=True),
            fromfile=f"a/{rel_label}",
            tofile=f"b/{rel_label}",
        )
    )


def main(argv: Optional[Sequence[str]] = None) -> int:
    parser = argparse.ArgumentParser(
        description="Capture live command outputs for <!-- VERIFY --> placeholders in <ENV>/README.md."
    )
    parser.add_argument("env", help="Environment path (e.g. runc/v1.5.2) or path to README.md")
    parser.add_argument(
        "--repo",
        default=".",
        help="Repository root directory (default: current working directory)",
    )
    parser.add_argument(
        "--versions-only",
        action="store_true",
        help="Only process placeholders inside the '### versions' section",
    )
    parser.add_argument(
        "--list",
        action="store_true",
        help="List detected placeholders and extracted commands without executing",
    )
    parser.add_argument(
        "--check",
        action="store_true",
        help="Fail non-zero if any <!-- VERIFY -->, <container-id>, or SSH warning remains",
    )
    parser.add_argument(
        "--write",
        action="store_true",
        help="Update README.md in place after all commands succeed (default: dry-run diff only)",
    )
    parser.add_argument(
        "--runner",
        choices=("auto", "dqd", "ssh", "custom"),
        default="auto",
        help="Command execution backend (default: auto)",
    )
    parser.add_argument("--dqd-bin", help="Explicit path to dqd CLI binary")
    parser.add_argument("--ssh-host", help="Explicit SSH host alias (default: dqd-<IMAGE>)")
    parser.add_argument(
        "--exec-cmd",
        help="Shell command for --runner=custom (receives target command in $DQD_VERIFY_CMD)",
    )
    parser.add_argument(
        "--timeout",
        type=int,
        default=60,
        help="Per-command timeout in seconds (default: 60)",
    )

    args = parser.parse_args(argv)
    repo_root = Path(args.repo).resolve()

    target = Path(args.env)
    if target.name == "README.md" and (target.is_file() or (repo_root / target).is_file()):
        readme_path = target if target.is_file() else (repo_root / target)
        try:
            env_rel = ci_dag.normalize_env_dir(str(readme_path.resolve().parent.relative_to(repo_root)))
        except ValueError:
            env_rel = str(readme_path.parent)
    else:
        env_rel = ci_dag.normalize_env_dir(args.env)
        readme_path = repo_root / env_rel / "README.md"

    if not readme_path.is_file():
        print(f"readme_verify.py: README.md not found: {readme_path}", file=sys.stderr)
        return 1

    readme_text = readme_path.read_text(encoding="utf-8")

    if args.check:
        issues = check_readme_clean(readme_text)
        if issues:
            for lineno, line in issues:
                print(
                    f"readme_verify.py: {readme_path}:{lineno}: unverified marker/noise: {line.strip()}",
                    file=sys.stderr,
                )
            return 1
        print(f"[OK] {readme_path} has no remaining <!-- VERIFY --> placeholders or SSH noise")
        return 0

    try:
        entries = parse_verify_entries(readme_text, versions_only=args.versions_only)
    except ValueError as exc:
        print(f"readme_verify.py: parse error in {readme_path}: {exc}", file=sys.stderr)
        return 1

    if args.list:
        for entry in entries:
            sec = "versions" if entry.in_versions_section else "usage"
            print(f"L{entry.line_index + 1} [{sec}] {entry.command}")
        if not entries:
            print(f"No {PLACEHOLDER} placeholders found in {readme_path}")
        return 0

    if not entries:
        print(f"No {PLACEHOLDER} placeholders found in {readme_path}")
        return 0

    try:
        executor = resolve_runner(
            repo_root=repo_root,
            env_rel=env_rel,
            runner=args.runner,
            dqd_bin=args.dqd_bin,
            ssh_host=args.ssh_host,
            exec_cmd=args.exec_cmd,
            timeout=args.timeout,
        )
        outputs = execute_and_capture(entries, executor)
    except Exception as exc:
        print(f"readme_verify.py: ERROR: {exc}", file=sys.stderr)
        return 1

    updated = render_verified_readme(readme_text, entries, outputs)
    rel_label = f"{env_rel}/README.md" if env_rel else readme_path.name
    diff_text = build_unified_diff(readme_text, updated, rel_label)

    if args.write:
        tmp_path = readme_path.with_suffix(".md.tmp")
        tmp_path.write_text(updated, encoding="utf-8")
        tmp_path.replace(readme_path)
        print(f"Updated {readme_path} ({len(entries)} placeholder(s) filled)")

    if diff_text:
        print(diff_text, end="")

    return 0


if __name__ == "__main__":
    raise SystemExit(main())
