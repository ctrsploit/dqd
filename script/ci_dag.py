#!/usr/bin/env python3
"""Resolve topological CI build waves (DAG) for changed dqd environments.

Reads changed environment directories (or .env paths) and derives intra-change
dependencies from:
  1. Explicit .env references:
       - V2_PARENT_ENV
       - V2_KERNEL_ENV
       - V2_SHARED_DATA_ENV
       - CI_DQD_BUILDER
  2. Dockerfile / Dockerfile.dbg external image references:
       - FROM <image> (with ARG expansion and stage-alias filtering)
       - COPY --from=<image>
  3. Implicit Builder v2 runtime dependency:
       - If dqd/v2 is in the change set, other BUILDER=v2 targets depend on it.

Cluster environments (*/cluster/master and */cluster/worker) are collapsed into
their parent */cluster node, matching script/ci_cluster.sh.
"""

from __future__ import annotations

import argparse
import json
import posixpath
import re
import sys
from collections import defaultdict
from pathlib import Path
from typing import Dict, List, Optional, Sequence, Set, Tuple

DEFAULT_MAX_WAVES = 8
DEFAULT_REGISTRY = "ghcr.io"
DEFAULT_NAMESPACE = "ctrsploit"

ENV_DEP_KEYS = (
    "V2_PARENT_ENV",
    "V2_KERNEL_ENV",
    "V2_SHARED_DATA_ENV",
    "CI_DQD_BUILDER",
)

ARG_RE = re.compile(r"^\s*ARG\s+([A-Za-z_][A-Za-z0-9_]*)(?:\s*=\s*(.*))?$", re.IGNORECASE)
FROM_RE = re.compile(
    r"^\s*FROM\s+(?:--platform=\S+\s+)?(\S+)(?:\s+AS\s+([A-Za-z0-9._-]+))?\s*$",
    re.IGNORECASE,
)
COPY_FROM_RE = re.compile(r"^\s*COPY\b.*?--from=(\S+)", re.IGNORECASE)
VAR_RE = re.compile(r"\$\{([A-Za-z_][A-Za-z0-9_]*)(?::-([^}]*))?\}|\$([A-Za-z_][A-Za-z0-9_]*)")


def normalize_env_dir(raw: str) -> str:
    """Normalize a relative env dir or .env file path."""
    path = raw.strip().replace("\\", "/")
    if not path:
        return ""
    norm = posixpath.normpath(path)
    if norm in (".", ".env"):
        return ""
    if norm.endswith("/.env"):
        norm = norm[:-5]
    return norm.strip("/")


def collapse_cluster_node(env_dir: str) -> str:
    """Collapse */cluster/{master,worker} into */cluster."""
    if env_dir.endswith("/cluster/master"):
        return env_dir[: -len("/master")]
    if env_dir.endswith("/cluster/worker"):
        return env_dir[: -len("/worker")]
    return env_dir


def parse_env_file(path: Path) -> Dict[str, str]:
    """Parse KEY=VALUE pairs from a dqd .env file."""
    values: Dict[str, str] = {}
    if not path.is_file():
        return values
    for raw_line in path.read_text(encoding="utf-8", errors="replace").splitlines():
        line = raw_line.strip()
        if not line or line.startswith("#") or "=" not in line:
            continue
        key, val = line.split("=", 1)
        key = key.strip()
        val = val.strip()
        if len(val) >= 2 and val[0] == val[-1] and val[0] in ("'", '"'):
            val = val[1:-1]
        values[key] = val
    return values


def expand_vars(text: str, variables: Dict[str, str]) -> str:
    """Expand ${VAR}, ${VAR:-default}, and $VAR iteratively."""
    current = text
    for _ in range(8):
        def _repl(match: re.Match[str]) -> str:
            name = match.group(1) or match.group(3)
            default = match.group(2)
            if name in variables and variables[name] != "":
                return variables[name]
            if default is not None:
                return default
            return match.group(0)

        updated = VAR_RE.sub(_repl, current)
        if updated == current:
            break
        current = updated
    return current


def logical_dockerfile_lines(path: Path) -> List[str]:
    """Join Dockerfile backslash line continuations and drop full-line comments."""
    if not path.is_file():
        return []
    lines: List[str] = []
    buf = ""
    for raw_line in path.read_text(encoding="utf-8", errors="replace").splitlines():
        stripped = raw_line.strip()
        if not buf and (not stripped or stripped.startswith("#")):
            continue
        if buf and stripped.startswith("#"):
            continue
        if raw_line.rstrip().endswith("\\"):
            buf += raw_line.rstrip()[:-1] + " "
        else:
            buf += raw_line
            lines.append(buf)
            buf = ""
    if buf:
        lines.append(buf)
    return lines


def parse_image_ref(ref: str) -> Tuple[str, str, str]:
    """Extract (repo_prefix, image_name, tag) from an image reference.

    Drops any @digest suffix. For ``ghcr.io/ctrsploit/foo:ctr_v0.1.0``, returns
    ``("ghcr.io/ctrsploit", "foo", "ctr_v0.1.0")``. For ``ubuntu:24.04``,
    returns ``("", "ubuntu", "24.04")``.
    """
    cleaned = ref.strip().strip('"').strip("'")
    if not cleaned:
        return "", "", ""
    if "@" in cleaned:
        cleaned = cleaned.split("@", 1)[0]
    last_slash = cleaned.rfind("/")
    last_colon = cleaned.rfind(":")
    if last_colon > last_slash:
        repo = cleaned[:last_colon]
        tag = cleaned[last_colon + 1 :]
    else:
        repo = cleaned
        tag = ""
    if "/" in repo:
        prefix, image_name = repo.rsplit("/", 1)
    else:
        prefix, image_name = "", repo
    return prefix, image_name, tag


def parse_dockerfile_external_refs(
    path: Path,
    registry: str = DEFAULT_REGISTRY,
    namespace: str = DEFAULT_NAMESPACE,
) -> List[Tuple[str, str, str]]:
    """Return external (repo_prefix, image_name, tag) references from a Dockerfile."""
    global_args: Dict[str, str] = {
        "REGISTRY": registry,
        "NAMESPACE": namespace,
    }
    stage_args: Dict[str, str] = {}
    stages: Set[str] = set()
    in_stage = False
    refs: List[Tuple[str, str, str]] = []

    for line in logical_dockerfile_lines(path):
        arg_m = ARG_RE.match(line)
        if arg_m:
            key = arg_m.group(1)
            raw_val = arg_m.group(2)
            scope = stage_args if in_stage else global_args
            if raw_val is not None:
                val = raw_val.strip()
                if len(val) >= 2 and val[0] == val[-1] and val[0] in ("'", '"'):
                    val = val[1:-1]
                merged = {**global_args, **stage_args}
                scope[key] = expand_vars(val, merged)
            elif in_stage and key in global_args:
                stage_args[key] = global_args[key]
            continue

        from_m = FROM_RE.match(line)
        if from_m:
            raw_ref = from_m.group(1)
            alias = from_m.group(2)
            expanded = expand_vars(raw_ref, global_args)
            if expanded.lower() != "scratch" and expanded.lower() not in stages:
                prefix, img, tag = parse_image_ref(expanded)
                if img:
                    refs.append((prefix, img, tag))
            if alias:
                stages.add(alias.lower())
            in_stage = True
            stage_args = {}
            continue

        copy_m = COPY_FROM_RE.match(line)
        if copy_m:
            raw_src = copy_m.group(1)
            expanded = expand_vars(raw_src, {**global_args, **stage_args})
            if not expanded.isdigit() and expanded.lower() not in stages:
                prefix, img, tag = parse_image_ref(expanded)
                if img:
                    refs.append((prefix, img, tag))

    return refs


def env_packs_v2_runtime(env: Dict[str, str]) -> bool:
    """Return True if a BUILDER=v2 env packs a VM onto the dqd/v2 runtime image."""
    if env.get("BUILDER") != "v2":
        return False
    ci_targets = env.get("CI_MAKE_TARGETS", "").strip()
    if not ci_targets:
        return True
    tokens = set(ci_targets.split())
    return bool(tokens & {"all", "dqd", "push-dqd", "push"})


def member_dirs_for_node(repo_root: Path, node: str) -> List[str]:
    """Return concrete env directories belonging to a CI node."""
    members: List[str] = []
    node_path = repo_root / node
    master = node_path / "master"
    worker = node_path / "worker"
    if (master / ".env").is_file() and (worker / ".env").is_file():
        if (node_path / ".env").is_file():
            members.append(node)
        members.append(f"{node}/master")
        members.append(f"{node}/worker")
    else:
        members.append(node)
    return members


def build_dag(
    repo_root: Path,
    raw_targets: Sequence[str],
    max_waves: int = DEFAULT_MAX_WAVES,
    registry: str = DEFAULT_REGISTRY,
    namespace: str = DEFAULT_NAMESPACE,
) -> Dict[str, object]:
    """Resolve dependency edges and topological build waves for raw_targets."""
    expected_prefix = f"{registry.strip('/')}/{namespace.strip('/')}"
    nodes_set: Set[str] = set()
    for raw in raw_targets:
        norm = normalize_env_dir(raw)
        if not norm:
            continue
        nodes_set.add(collapse_cluster_node(norm))

    nodes = sorted(nodes_set)
    if not nodes:
        return {
            "changed": False,
            "nodes": [],
            "edges": {},
            "waves": [],
            "wave_count": 0,
        }

    # Index provided images per impacted node.
    provided_exact: Dict[Tuple[str, str], Set[str]] = defaultdict(set)
    provided_by_image: Dict[str, Set[str]] = defaultdict(set)
    node_packs_v2: Dict[str, bool] = {}

    for node in nodes:
        packs_v2 = False
        for member in member_dirs_for_node(repo_root, node):
            env = parse_env_file(repo_root / member / ".env")
            if env_packs_v2_runtime(env):
                packs_v2 = True
            image = env.get("IMAGE", "").strip()
            version = env.get("VERSION", "").strip()
            ctr_version = env.get("V2_CTR_VERSION", "").strip() or version
            if not image:
                continue
            provided_by_image[image].add(node)
            if ctr_version:
                provided_exact[(image, f"ctr_{ctr_version}")].add(node)
            if version:
                provided_exact[(image, version)].add(node)
            provided_exact[(image, "latest")].add(node)
        node_packs_v2[node] = packs_v2

    # Collect intra-PR dependency edges: deps[node] = {upstream_nodes}.
    deps: Dict[str, Set[str]] = {n: set() for n in nodes}
    edge_reasons: Dict[str, Dict[str, List[str]]] = {n: defaultdict(list) for n in nodes}

    def add_dep(consumer: str, provider: str, reason: str) -> None:
        if provider == consumer or provider not in nodes_set:
            return
        deps[consumer].add(provider)
        if reason not in edge_reasons[consumer][provider]:
            edge_reasons[consumer][provider].append(reason)

    for node in nodes:
        for member in member_dirs_for_node(repo_root, node):
            member_path = repo_root / member
            env = parse_env_file(member_path / ".env")

            # 1. Explicit .env path dependencies.
            for key in ENV_DEP_KEYS:
                val = env.get(key, "").strip()
                if not val:
                    continue
                target = collapse_cluster_node(normalize_env_dir(val))
                add_dep(node, target, key)

            # 2. Dockerfile / Dockerfile.dbg FROM and COPY --from references.
            for df_name in ("Dockerfile", "Dockerfile.dbg"):
                df_path = member_path / df_name
                if not df_path.is_file():
                    continue
                for prefix, img, tag in parse_dockerfile_external_refs(
                    df_path, registry=registry, namespace=namespace
                ):
                    if prefix != expected_prefix:
                        continue
                    matched: Set[str] = set()
                    if tag and "$" not in tag:
                        matched = provided_exact.get((img, tag), set())
                    elif "$" in tag or tag == "":
                        candidates = provided_by_image.get(img, set())
                        if len(candidates) == 1:
                            matched = candidates
                    for provider in sorted(matched):
                        ref_label = f"{img}:{tag}" if tag else img
                        add_dep(node, provider, f"{df_name}({ref_label})")

        # 3. Implicit dqd/v2 runtime dependency for BUILDER=v2 VM-packing targets.
        if "dqd/v2" in nodes_set and node != "dqd/v2" and node_packs_v2.get(node):
            add_dep(node, "dqd/v2", "BUILDER=v2")

    # Kahn's topological sort grouped by wave (level).
    in_degree: Dict[str, int] = {n: len(deps[n]) for n in nodes}
    dependents: Dict[str, Set[str]] = defaultdict(set)
    for consumer, providers in deps.items():
        for provider in providers:
            dependents[provider].add(consumer)

    waves: List[List[str]] = []
    remaining: Set[str] = set(nodes)
    while remaining:
        ready = sorted(n for n in remaining if in_degree[n] == 0)
        if not ready:
            blocked = {
                n: sorted(p for p in deps[n] if p in remaining)
                for n in sorted(remaining)
            }
            raise ValueError(f"dependency cycle detected among targets: {json.dumps(blocked)}")
        waves.append(ready)
        for n in ready:
            remaining.remove(n)
            for child in dependents.get(n, ()):
                in_degree[child] -= 1

    if len(waves) > max_waves:
        raise ValueError(
            f"DAG requires {len(waves)} wave(s), exceeding --max-waves={max_waves}: "
            f"{json.dumps(waves)}"
        )

    edges_out = {
        n: {p: edge_reasons[n][p] for p in sorted(deps[n])}
        for n in nodes
        if deps[n]
    }
    return {
        "changed": True,
        "nodes": nodes,
        "edges": edges_out,
        "waves": waves,
        "wave_count": len(waves),
    }


def render_markdown_summary(result: Dict[str, object]) -> str:
    """Render a concise GitHub Actions job summary for the resolved DAG."""
    waves: List[List[str]] = result["waves"]  # type: ignore[assignment]
    edges: Dict[str, Dict[str, List[str]]] = result["edges"]  # type: ignore[assignment]
    if not waves:
        return "### CI Build DAG\n\nNo `VERSION=` changes detected; skipping build waves.\n"

    lines = [
        "### CI Build DAG",
        "",
        f"Resolved **{len(result['nodes'])}** target(s) across **{len(waves)}** wave(s):",
        "",
        "| Wave | Targets | Intra-PR Dependencies |",
        "| :--- | :--- | :--- |",
    ]
    for idx, wave in enumerate(waves):
        targets_md = "<br>".join(f"`{t}`" for t in wave)
        dep_parts: List[str] = []
        for t in wave:
            for provider, reasons in edges.get(t, {}).items():
                dep_parts.append(f"`{t}` ← `{provider}` ({', '.join(reasons)})")
        deps_md = "<br>".join(dep_parts) if dep_parts else "—"
        lines.append(f"| Wave {idx} | {targets_md} | {deps_md} |")
    lines.append("")
    return "\n".join(lines)


def write_github_outputs(path: Path, result: Dict[str, object], max_waves: int) -> None:
    """Emit wave outputs for GitHub Actions."""
    waves: List[List[str]] = result["waves"]  # type: ignore[assignment]
    out_lines = [
        f"changed={'true' if result['changed'] else 'false'}",
        f"wave_count={result['wave_count']}",
    ]
    for idx in range(max_waves):
        wave = waves[idx] if idx < len(waves) else []
        out_lines.append(f"has_wave_{idx}={'true' if wave else 'false'}")
        out_lines.append(f"wave_{idx}={json.dumps(wave)}")
    with path.open("a", encoding="utf-8") as fh:
        fh.write("\n".join(out_lines) + "\n")


def main(argv: Optional[Sequence[str]] = None) -> int:
    parser = argparse.ArgumentParser(description="Compute DAG build waves for dqd CI")
    parser.add_argument("--repo", default=".", help="Repository root directory")
    parser.add_argument(
        "--max-waves",
        type=int,
        default=DEFAULT_MAX_WAVES,
        help=f"Maximum supported waves (default: {DEFAULT_MAX_WAVES})",
    )
    parser.add_argument(
        "--registry",
        default=DEFAULT_REGISTRY,
        help=f"Target registry for Dockerfile FROM matching (default: {DEFAULT_REGISTRY})",
    )
    parser.add_argument(
        "--namespace",
        default=DEFAULT_NAMESPACE,
        help=f"Target namespace for Dockerfile FROM matching (default: {DEFAULT_NAMESPACE})",
    )
    parser.add_argument(
        "--env-files-stdin",
        action="store_true",
        help="Read changed .env file or env directory paths from stdin (one per line)",
    )
    parser.add_argument("--github-output", help="Append GitHub Actions outputs to file")
    parser.add_argument("--github-summary", help="Append Markdown summary to file")
    parser.add_argument("--json", action="store_true", help="Print resolved DAG JSON to stdout")
    parser.add_argument("targets", nargs="*", help="Changed env directories or .env file paths")
    args = parser.parse_args(argv)

    targets: List[str] = list(args.targets)
    if args.env_files_stdin:
        targets.extend(line.strip() for line in sys.stdin if line.strip())

    repo_root = Path(args.repo).resolve()
    try:
        result = build_dag(
            repo_root,
            targets,
            max_waves=args.max_waves,
            registry=args.registry,
            namespace=args.namespace,
        )
    except ValueError as exc:
        print(f"ci_dag.py: error: {exc}", file=sys.stderr)
        return 1

    if args.github_output:
        write_github_outputs(Path(args.github_output), result, max_waves=args.max_waves)
    if args.github_summary:
        with Path(args.github_summary).open("a", encoding="utf-8") as fh:
            fh.write(render_markdown_summary(result))
    if args.json or not args.github_output:
        print(json.dumps(result, indent=2, sort_keys=True))
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
