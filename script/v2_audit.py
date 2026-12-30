#!/usr/bin/env python3
"""Governance, dependency, default-v2 gate, and OCI layer-reuse audit for dqd.

Zero third-party dependencies (Python 3 standard library + sibling script/ci_dag.py).
Subcommands:
  stats         Scan all repository .env files and report v1/v2 coverage.
  impact        Build full-repo dependency graph and show downstream impact.
  check-new-v2  Ensure newly added environments set BUILDER=v2 (or explicit exemption).
  check-reuse     Verify V2_PARENT_ENV configuration and OCI layer reuse against parents.
  validate-bundle Verify local .v2-bundle (manifest/kernel-meta + SHA256s) and .v2-oci blobs.
"""

from __future__ import annotations

import argparse
import base64
import hashlib
import json
import os
import re
import subprocess
import sys
import urllib.error
import urllib.parse
import urllib.request
from collections import defaultdict, deque
from pathlib import Path
from typing import Any, Dict, List, Optional, Sequence, Set, Tuple

sys.path.insert(0, str(Path(__file__).resolve().parent))
import ci_dag  # noqa: E402

SKIP_TOP_DIRS = {
    ".git",
    ".github",
    ".agents",
    ".claude",
    ".codex",
    ".opencode",
    "bin",
    "builder",
    "cli",
    "docs",
    "runtime",
    "script",
    "ssh_config",
}

EXEMPT_RE = re.compile(r"^\s*#\s*V1_LEGACY_OK\s*:\s*(.+?)\s*$")
STANDALONE_ROOTFS_RE = re.compile(r"^\s*#\s*V2_STANDALONE_ROOTFS_OK\s*:\s*(.+?)\s*$")

MANIFEST_ACCEPT = ", ".join(
    [
        "application/vnd.oci.image.index.v1+json",
        "application/vnd.oci.image.manifest.v1+json",
        "application/vnd.docker.distribution.manifest.list.v2+json",
        "application/vnd.docker.distribution.manifest.v2+json",
    ]
)

IMAGE_MANIFEST_ACCEPT = ", ".join(
    [
        "application/vnd.oci.image.manifest.v1+json",
        "application/vnd.docker.distribution.manifest.v2+json",
    ]
)


def parse_legacy_exemption(env_file: Path) -> Optional[str]:
    """Return exemption reason if .env contains '# V1_LEGACY_OK: <reason>'."""
    if not env_file.is_file():
        return None
    for raw in env_file.read_text(encoding="utf-8", errors="replace").splitlines():
        m = EXEMPT_RE.match(raw)
        if m:
            reason = m.group(1).strip()
            if reason:
                return reason
    return None


def parse_standalone_rootfs_exemption(env_file: Path) -> Optional[str]:
    """Return reason if .env contains '# V2_STANDALONE_ROOTFS_OK: <reason>'."""
    if not env_file.is_file():
        return None
    for raw in env_file.read_text(encoding="utf-8", errors="replace").splitlines():
        m = STANDALONE_ROOTFS_RE.match(raw)
        if m:
            reason = m.group(1).strip()
            if reason:
                return reason
    return None


def discover_envs(repo_root: Path) -> List[Dict[str, Any]]:
    """Scan repo_root for environment .env files and return sorted metadata records."""
    records: List[Dict[str, Any]] = []
    for root, dirs, files in os.walk(repo_root):
        rel_root = Path(root).relative_to(repo_root)
        if rel_root == Path("."):
            dirs[:] = sorted(
                d for d in dirs if d not in SKIP_TOP_DIRS and not d.startswith(".")
            )
        else:
            dirs[:] = sorted(
                d for d in dirs if not d.startswith(".") and not d.startswith(".v2-")
            )

        if ".env" not in files:
            continue
        if rel_root == Path("."):
            continue

        rel_str = rel_root.as_posix()
        env_path = Path(root) / ".env"
        env = ci_dag.parse_env_file(env_path)
        component = rel_root.parts[0]
        builder = env.get("BUILDER", "v1").strip() or "v1"
        records.append(
            {
                "path": rel_str,
                "component": component,
                "builder": builder,
                "image": env.get("IMAGE", "").strip(),
                "version": env.get("VERSION", "").strip(),
                "ctr_version": env.get("V2_CTR_VERSION", "").strip()
                or env.get("VERSION", "").strip(),
                "parent_env": ci_dag.normalize_env_dir(env.get("V2_PARENT_ENV", "")),
                "kernel_env": ci_dag.normalize_env_dir(env.get("V2_KERNEL_ENV", "")),
                "shared_data_env": ci_dag.normalize_env_dir(
                    env.get("V2_SHARED_DATA_ENV", "")
                ),
                "ci_dqd_builder": ci_dag.normalize_env_dir(
                    env.get("CI_DQD_BUILDER", "")
                ),
                "enable_agent": env.get("V2_ENABLE_AGENT", "").strip().lower()
                in ("1", "true"),
                "mode": env.get("V2_MODE", "").strip(),
                "legacy_exemption": parse_legacy_exemption(env_path),
                "standalone_rootfs_exemption": parse_standalone_rootfs_exemption(env_path),
                "has_compose": (Path(root) / "docker-compose.yml").is_file(),
            }
        )

    records.sort(key=lambda r: r["path"])
    return records


def compute_stats(
    repo_root: Path, component_filter: Optional[str] = None
) -> Dict[str, Any]:
    """Compute repository-wide and per-component v1/v2 statistics."""
    records = discover_envs(repo_root)
    if component_filter:
        records = [r for r in records if r["component"] == component_filter]

    by_comp: Dict[str, Dict[str, Any]] = {}
    v2_envs: List[Dict[str, Any]] = []
    v2_total = 0
    v1_total = 0

    for rec in records:
        comp = rec["component"]
        entry = by_comp.setdefault(
            comp, {"component": comp, "total": 0, "v2": 0, "v1": 0, "v2_pct": 0.0}
        )
        entry["total"] += 1
        if rec["builder"] == "v2":
            entry["v2"] += 1
            v2_total += 1
            v2_envs.append(
                {
                    "path": rec["path"],
                    "parent_env": rec["parent_env"],
                    "kernel_env": rec["kernel_env"],
                    "shared_data_env": rec["shared_data_env"],
                    "enable_agent": rec["enable_agent"],
                }
            )
        else:
            entry["v1"] += 1
            v1_total += 1

    comp_list = sorted(by_comp.values(), key=lambda c: (-c["total"], c["component"]))
    for entry in comp_list:
        entry["v2_pct"] = (
            round(100.0 * entry["v2"] / entry["total"], 1) if entry["total"] else 0.0
        )

    total = len(records)
    return {
        "total": total,
        "v2": v2_total,
        "v1": v1_total,
        "v2_pct": round(100.0 * v2_total / total, 1) if total else 0.0,
        "components": comp_list,
        "v2_envs": v2_envs,
    }


def build_full_dependency_graph(
    repo_root: Path,
    registry: str = ci_dag.DEFAULT_REGISTRY,
    namespace: str = ci_dag.DEFAULT_NAMESPACE,
) -> Dict[str, Any]:
    """Build dependency edges across all repository environments.

    Returns dict with:
      records: {env_path: record}
      upstreams: {env_path: {upstream_path: [reasons]}}
      downstreams: {upstream_path: {env_path: [reasons]}}
    """
    records_list = discover_envs(repo_root)
    records = {r["path"]: r for r in records_list}
    expected_prefix = f"{registry.strip('/')}/{namespace.strip('/')}"

    provided_exact: Dict[Tuple[str, str], Set[str]] = defaultdict(set)
    provided_by_image: Dict[str, Set[str]] = defaultdict(set)

    for path, rec in records.items():
        img = rec["image"]
        ver = rec["version"]
        ctr_ver = rec["ctr_version"]
        if not img:
            continue
        provided_by_image[img].add(path)
        if ctr_ver:
            provided_exact[(img, f"ctr_{ctr_ver}")].add(path)
        if ver:
            provided_exact[(img, ver)].add(path)
        provided_exact[(img, "latest")].add(path)

    upstreams: Dict[str, Dict[str, List[str]]] = {p: defaultdict(list) for p in records}
    downstreams: Dict[str, Dict[str, List[str]]] = {
        p: defaultdict(list) for p in records
    }

    def add_edge(consumer: str, provider: str, reason: str) -> None:
        if not provider or provider == consumer or provider not in records:
            return
        if reason not in upstreams[consumer][provider]:
            upstreams[consumer][provider].append(reason)
        if reason not in downstreams[provider][consumer]:
            downstreams[provider][consumer].append(reason)

    for path, rec in records.items():
        env_dir = repo_root / path

        for key, field in (
            ("V2_PARENT_ENV", "parent_env"),
            ("V2_KERNEL_ENV", "kernel_env"),
            ("V2_SHARED_DATA_ENV", "shared_data_env"),
            ("CI_DQD_BUILDER", "ci_dqd_builder"),
        ):
            target = rec[field]
            if target:
                add_edge(path, target, key)

        for df_name in ("Dockerfile", "Dockerfile.dbg"):
            df_path = env_dir / df_name
            if not df_path.is_file():
                continue
            for prefix, img, tag in ci_dag.parse_dockerfile_external_refs(
                df_path, registry=registry, namespace=namespace
            ):
                if prefix != expected_prefix:
                    continue
                matched: Set[str] = set()
                if tag and "$" not in tag:
                    matched = provided_exact.get((img, tag), set())
                if not matched:
                    candidates = provided_by_image.get(img, set())
                    if len(candidates) == 1:
                        matched = candidates
                for provider in sorted(matched):
                    ref_label = f"{img}:{tag}" if tag else img
                    add_edge(path, provider, f"{df_name}({ref_label})")

    return {
        "records": records,
        "upstreams": {k: dict(v) for k, v in upstreams.items() if v},
        "downstreams": {k: dict(v) for k, v in downstreams.items() if v},
    }


def compute_impact(
    repo_root: Path,
    target_env: str,
    registry: str = ci_dag.DEFAULT_REGISTRY,
    namespace: str = ci_dag.DEFAULT_NAMESPACE,
) -> Dict[str, Any]:
    """Compute direct and transitive downstream impact for target_env."""
    norm = ci_dag.normalize_env_dir(target_env)
    graph = build_full_dependency_graph(
        repo_root, registry=registry, namespace=namespace
    )
    records = graph["records"]
    if norm not in records:
        raise ValueError(f"environment not found: {norm}")

    downstreams = graph["downstreams"]
    upstreams = graph["upstreams"]

    direct = sorted(downstreams.get(norm, {}).keys())
    visited: Set[str] = set()
    depths: Dict[str, int] = {}
    q: deque[Tuple[str, int]] = deque()
    for d in direct:
        visited.add(d)
        depths[d] = 1
        q.append((d, 1))

    while q:
        cur, depth = q.popleft()
        for nxt in sorted(downstreams.get(cur, {}).keys()):
            if nxt not in visited:
                visited.add(nxt)
                depths[nxt] = depth + 1
                q.append((nxt, depth + 1))

    def build_tree(node: str, seen: Set[str]) -> Dict[str, Any]:
        children = []
        for child in sorted(downstreams.get(node, {}).keys()):
            if child in seen:
                continue
            children.append(
                {
                    "path": child,
                    "builder": records[child]["builder"],
                    "reasons": downstreams[node][child],
                    "children": build_tree(child, seen | {child})["children"],
                }
            )
        return {
            "path": node,
            "builder": records[node]["builder"],
            "children": children,
        }

    transitive = sorted(visited, key=lambda p: (depths[p], p))
    return {
        "target": norm,
        "builder": records[norm]["builder"],
        "upstreams": upstreams.get(norm, {}),
        "direct_count": len(direct),
        "transitive_count": len(transitive),
        "direct_dependents": [
            {
                "path": d,
                "builder": records[d]["builder"],
                "reasons": downstreams[norm][d],
            }
            for d in direct
        ],
        "transitive_dependents": [
            {"path": d, "builder": records[d]["builder"], "depth": depths[d]}
            for d in transitive
        ],
        "tree": build_tree(norm, {norm}),
    }


def git_added_env_files(repo_root: Path, base_ref: str) -> List[str]:
    """Return newly added .env environment directories relative to base_ref."""
    found: Set[str] = set()

    diff_proc = subprocess.run(
        [
            "git",
            "-C",
            str(repo_root),
            "diff",
            "--name-only",
            "--diff-filter=A",
            base_ref,
            "--",
            "**/.env",
        ],
        capture_output=True,
        text=True,
        check=False,
    )
    if diff_proc.returncode != 0:
        raise RuntimeError(
            f"git diff against {base_ref} failed: {diff_proc.stderr.strip()}"
        )
    for line in diff_proc.stdout.splitlines():
        norm = ci_dag.normalize_env_dir(line)
        if norm and norm.split("/")[0] not in SKIP_TOP_DIRS:
            found.add(norm)

    untracked_proc = subprocess.run(
        [
            "git",
            "-C",
            str(repo_root),
            "ls-files",
            "--others",
            "--exclude-standard",
            "--",
            "**/.env",
        ],
        capture_output=True,
        text=True,
        check=False,
    )
    if untracked_proc.returncode == 0:
        for line in untracked_proc.stdout.splitlines():
            norm = ci_dag.normalize_env_dir(line)
            if norm and norm.split("/")[0] not in SKIP_TOP_DIRS:
                found.add(norm)

    return sorted(found)


def check_new_v2(
    repo_root: Path,
    env_paths: Optional[Sequence[str]] = None,
    base_ref: str = "origin/main",
) -> Dict[str, Any]:
    """Verify newly added environments use BUILDER=v2 or explicit # V1_LEGACY_OK: <reason>."""
    if env_paths:
        candidates = sorted(
            {ci_dag.normalize_env_dir(p) for p in env_paths if ci_dag.normalize_env_dir(p)}
        )
    else:
        candidates = git_added_env_files(repo_root, base_ref)

    results: List[Dict[str, Any]] = []
    violations: List[Dict[str, Any]] = []

    for env_rel in candidates:
        env_file = repo_root / env_rel / ".env"
        if not env_file.is_file():
            continue
        env = ci_dag.parse_env_file(env_file)
        builder = env.get("BUILDER", "v1").strip() or "v1"
        exemption = parse_legacy_exemption(env_file)

        if builder == "v2":
            results.append({"path": env_rel, "status": "ok", "builder": "v2"})
        elif exemption:
            results.append(
                {
                    "path": env_rel,
                    "status": "exempted",
                    "builder": builder,
                    "reason": exemption,
                }
            )
        else:
            item = {
                "path": env_rel,
                "status": "violation",
                "builder": builder,
                "message": "new environment must set BUILDER=v2 or add '# V1_LEGACY_OK: <reason>' in .env",
            }
            results.append(item)
            violations.append(item)

    return {
        "ok": len(violations) == 0,
        "checked_count": len(results),
        "violation_count": len(violations),
        "results": results,
        "violations": violations,
    }


# ---------------------------------------------------------------------------
# OCI Manifest fetching & layer reuse verification
# ---------------------------------------------------------------------------


def parse_www_authenticate(header: str) -> Dict[str, str]:
    """Parse Bearer realm/service/scope parameters from WWW-Authenticate header."""
    if not header.lower().startswith("bearer "):
        return {}
    params: Dict[str, str] = {}
    for match in re.finditer(r'([a-zA-Z0-9_]+)="([^"]*)"', header):
        params[match.group(1)] = match.group(2)
    return params


def _registry_basic_auth_header(registry: str) -> Optional[str]:
    user = os.environ.get("DQD_REGISTRY_USER") or os.environ.get("GITHUB_ACTOR") or ""
    token = (
        os.environ.get("DQD_REGISTRY_TOKEN")
        or os.environ.get("GHCR_TOKEN")
        or os.environ.get("GITHUB_TOKEN")
        or ""
    )
    if user and token:
        raw = base64.b64encode(f"{user}:{token}".encode("utf-8")).decode("ascii")
        return f"Basic {raw}"
    if token and registry == "ghcr.io":
        raw = base64.b64encode(f"token:{token}".encode("utf-8")).decode("ascii")
        return f"Basic {raw}"
    return None


def _http_get_json(
    url: str, headers: Dict[str, str], timeout: int = 30
) -> Tuple[int, Dict[str, str], Any]:
    req = urllib.request.Request(url, headers=headers, method="GET")
    try:
        with urllib.request.urlopen(req, timeout=timeout) as resp:
            body = resp.read().decode("utf-8")
            resp_headers = {k.lower(): v for k, v in resp.headers.items()}
            return resp.status, resp_headers, json.loads(body)
    except urllib.error.HTTPError as err:
        resp_headers = {k.lower(): v for k, v in err.headers.items()}
        body_bytes = err.read()
        try:
            parsed = json.loads(body_bytes.decode("utf-8")) if body_bytes else None
        except Exception:
            parsed = body_bytes.decode("utf-8", errors="replace")
        return err.code, resp_headers, parsed


def fetch_remote_manifest(
    ref: str, arch: str = "amd64", timeout: int = 30
) -> Dict[str, Any]:
    """Fetch an OCI/Docker image manifest for <registry>/<repo>:<tag> (resolving index to arch)."""
    if "/" not in ref:
        raise ValueError(f"invalid image ref (expected registry/repo:tag): {ref}")
    registry, rest = ref.split("/", 1)
    if "@" in rest:
        repo, tag = rest.split("@", 1)
    elif ":" in rest:
        repo, tag = rest.rsplit(":", 1)
    else:
        repo, tag = rest, "latest"

    scheme = (
        "http"
        if registry.startswith("127.0.0.1") or registry.startswith("localhost")
        else "https"
    )
    base_url = f"{scheme}://{registry}/v2/{repo}/manifests"
    token: Optional[str] = None

    def get_manifest(reference: str, accept: str) -> Dict[str, Any]:
        nonlocal token
        headers = {"Accept": accept}
        if token:
            headers["Authorization"] = f"Bearer {token}"
        status, resp_headers, data = _http_get_json(
            f"{base_url}/{reference}", headers, timeout=timeout
        )
        if status == 401 and "www-authenticate" in resp_headers:
            chal = parse_www_authenticate(resp_headers["www-authenticate"])
            realm = chal.get("realm")
            if not realm:
                raise RuntimeError(f"registry auth challenge missing realm for {ref}")
            query = {}
            if "service" in chal:
                query["service"] = chal["service"]
            if "scope" in chal:
                query["scope"] = chal["scope"]
            token_url = realm
            if query:
                sep = "&" if "?" in realm else "?"
                token_url = f"{realm}{sep}{urllib.parse.urlencode(query)}"
            auth_headers: Dict[str, str] = {}
            basic = _registry_basic_auth_header(registry)
            if basic:
                auth_headers["Authorization"] = basic
            t_status, _, t_data = _http_get_json(token_url, auth_headers, timeout=timeout)
            if t_status != 200 or not isinstance(t_data, dict):
                raise RuntimeError(f"token fetch failed ({t_status}) for {ref}")
            token = t_data.get("token") or t_data.get("access_token")
            if not token:
                raise RuntimeError(f"empty bearer token returned for {ref}")
            headers["Authorization"] = f"Bearer {token}"
            status, _, data = _http_get_json(
                f"{base_url}/{reference}", headers, timeout=timeout
            )
        if status != 200 or not isinstance(data, dict):
            raise RuntimeError(f"manifest fetch failed ({status}) for {ref} ({reference})")
        return data

    manifest = get_manifest(tag, MANIFEST_ACCEPT)
    if "manifests" in manifest and "layers" not in manifest:
        chosen_digest = None
        for desc in manifest.get("manifests", []):
            plat = desc.get("platform") or {}
            if plat.get("os") == "linux" and plat.get("architecture") == arch:
                chosen_digest = desc.get("digest")
                break
        if not chosen_digest:
            raise RuntimeError(
                f"no linux/{arch} manifest found in index for {ref}"
            )
        manifest = get_manifest(chosen_digest, IMAGE_MANIFEST_ACCEPT)
    return manifest


def load_local_manifest(path: Path, arch: str = "amd64") -> Dict[str, Any]:
    """Load an OCI manifest from a JSON file or an OCI Image Layout directory."""
    if path.is_dir():
        index_path = path / "index.json"
        if not index_path.is_file():
            raise ValueError(f"OCI layout directory missing index.json: {path}")
        index = json.loads(index_path.read_text(encoding="utf-8"))
        chosen_digest = None
        for desc in index.get("manifests", []):
            plat = desc.get("platform") or {}
            if not plat or plat.get("architecture") == arch:
                chosen_digest = desc.get("digest")
                break
        if not chosen_digest and index.get("manifests"):
            chosen_digest = index["manifests"][0].get("digest")
        if not chosen_digest or not chosen_digest.startswith("sha256:"):
            raise ValueError(f"cannot resolve manifest digest in {index_path}")
        blob_path = path / "blobs" / "sha256" / chosen_digest.split(":", 1)[1]
        data = json.loads(blob_path.read_text(encoding="utf-8"))
        if "manifests" in data and "layers" not in data:
            for sub in data.get("manifests", []):
                plat = sub.get("platform") or {}
                if plat.get("architecture") == arch and sub.get("digest", "").startswith(
                    "sha256:"
                ):
                    sub_blob = (
                        path / "blobs" / "sha256" / sub["digest"].split(":", 1)[1]
                    )
                    return json.loads(sub_blob.read_text(encoding="utf-8"))
        return data

    data = json.loads(path.read_text(encoding="utf-8"))
    if not isinstance(data, dict) or "layers" not in data:
        raise ValueError(f"manifest JSON missing 'layers' array: {path}")
    return data


def analyze_layer_reuse(
    target_manifest: Dict[str, Any], parent_manifests: Sequence[Dict[str, Any]]
) -> Dict[str, Any]:
    """Compare target OCI manifest layers against one or more parent manifests."""
    parent_digests: Set[str] = set()
    for pm in parent_manifests:
        for layer in pm.get("layers", []):
            d = layer.get("digest")
            if d:
                parent_digests.add(d)

    layers = target_manifest.get("layers", [])
    total_layers = len(layers)
    total_bytes = 0
    shared_layers = 0
    shared_bytes = 0
    added_bytes = 0
    shared_prefix = 0
    prefix_active = True
    layer_details: List[Dict[str, Any]] = []

    for layer in layers:
        digest = layer.get("digest", "")
        size = int(layer.get("size", 0))
        reused = digest in parent_digests
        total_bytes += size
        if reused:
            shared_layers += 1
            shared_bytes += size
            if prefix_active:
                shared_prefix += 1
        else:
            added_bytes += size
            prefix_active = False
        layer_details.append({"digest": digest, "size": size, "reused": reused})

    return {
        "total_layers": total_layers,
        "shared_layers": shared_layers,
        "shared_prefix_layers": shared_prefix,
        "total_bytes": total_bytes,
        "shared_bytes": shared_bytes,
        "added_bytes": added_bytes,
        "total_mib": round(total_bytes / (1024 * 1024), 2),
        "shared_mib": round(shared_bytes / (1024 * 1024), 2),
        "added_mib": round(added_bytes / (1024 * 1024), 2),
        "reuse_pct": round(100.0 * shared_bytes / total_bytes, 1)
        if total_bytes > 0
        else 0.0,
        "layers": layer_details,
    }


def check_parent_env_config(
    repo_root: Path,
    env_rel: str,
    registry: str = ci_dag.DEFAULT_REGISTRY,
    namespace: str = ci_dag.DEFAULT_NAMESPACE,
) -> Dict[str, Any]:
    """Static check: if a v2 env's Dockerfile FROMs an in-repo v2 env, V2_PARENT_ENV should be set."""
    norm = ci_dag.normalize_env_dir(env_rel)
    graph = build_full_dependency_graph(
        repo_root, registry=registry, namespace=namespace
    )
    records = graph["records"]
    if norm not in records:
        raise ValueError(f"environment not found: {norm}")

    rec = records[norm]
    issues: List[str] = []
    df_v2_parents: List[str] = []

    for upstream, reasons in graph["upstreams"].get(norm, {}).items():
        if any(r.startswith("Dockerfile(") for r in reasons):
            if records[upstream]["builder"] == "v2":
                df_v2_parents.append(upstream)

    if (
        rec["builder"] == "v2"
        and rec["mode"] != "kernel"
        and not rec["parent_env"]
        and not rec["standalone_rootfs_exemption"]
        and df_v2_parents
    ):
        issues.append(
            f"{norm} has BUILDER=v2 and Dockerfile references in-repo v2 env(s) "
            f"{', '.join(df_v2_parents)}, but V2_PARENT_ENV is not set in {norm}/.env "
            f"(add '# V2_STANDALONE_ROOTFS_OK: <reason>' if standalone rootfs is intentional)"
        )

    referenced_parents = [
        p
        for p in (rec["parent_env"], rec["shared_data_env"], rec["kernel_env"])
        if p
    ]
    for p in referenced_parents:
        if p not in records:
            issues.append(f"{norm} references missing env directory: {p}")

    return {
        "env": norm,
        "builder": rec["builder"],
        "parent_env": rec["parent_env"],
        "shared_data_env": rec["shared_data_env"],
        "kernel_env": rec["kernel_env"],
        "dockerfile_v2_parents": df_v2_parents,
        "issues": issues,
        "ok": len(issues) == 0,
    }


def run_check_reuse(
    repo_root: Path,
    env_rel: Optional[str],
    parent_envs: Sequence[str],
    registry: str,
    namespace: str,
    arch: str,
    manifest_file: Optional[str],
    parent_manifest_files: Sequence[str],
    min_shared_layers: int,
    check_config_only: bool,
) -> Dict[str, Any]:
    """Execute static parent-config verification and (unless config-only) OCI layer-reuse check."""
    config_report: Optional[Dict[str, Any]] = None
    resolved_parents: List[str] = [
        ci_dag.normalize_env_dir(p) for p in parent_envs if ci_dag.normalize_env_dir(p)
    ]
    target_ref: Optional[str] = None
    parent_refs: List[str] = []

    if env_rel:
        config_report = check_parent_env_config(
            repo_root, env_rel, registry=registry, namespace=namespace
        )
        norm_env = config_report["env"]
        env_data = ci_dag.parse_env_file(repo_root / norm_env / ".env")
        img = env_data.get("IMAGE", "").strip()
        ver = env_data.get("VERSION", "").strip()
        if img and ver:
            target_ref = f"{registry}/{namespace}/{img}:{ver}"

        if not resolved_parents:
            for key in ("parent_env", "shared_data_env", "kernel_env"):
                val = config_report[key]
                if val and val not in resolved_parents:
                    resolved_parents.append(val)

        for p_env in resolved_parents:
            p_data = ci_dag.parse_env_file(repo_root / p_env / ".env")
            p_img = p_data.get("IMAGE", "").strip()
            p_ver = p_data.get("VERSION", "").strip()
            if p_img and p_ver:
                parent_refs.append(f"{registry}/{namespace}/{p_img}:{p_ver}")

    if check_config_only:
        ok = bool(config_report["ok"]) if config_report is not None else True
        return {
            "ok": ok,
            "mode": "config-only",
            "config": config_report,
        }

    # Fail fast if static config already detected missing V2_PARENT_ENV when no explicit parent manifests were given.
    if (
        config_report is not None
        and not config_report["ok"]
        and not parent_manifest_files
        and not resolved_parents
    ):
        return {
            "ok": False,
            "mode": "manifest",
            "config": config_report,
            "error": "; ".join(config_report["issues"]),
        }

    if manifest_file:
        target_manifest = load_local_manifest(Path(manifest_file), arch=arch)
        target_source = manifest_file
    elif target_ref:
        target_manifest = fetch_remote_manifest(target_ref, arch=arch)
        target_source = target_ref
    else:
        raise ValueError("either --env or --manifest-file is required")

    p_manifests: List[Dict[str, Any]] = []
    p_sources: List[str] = []
    if parent_manifest_files:
        for pf in parent_manifest_files:
            p_manifests.append(load_local_manifest(Path(pf), arch=arch))
            p_sources.append(pf)
    else:
        for pref in parent_refs:
            p_manifests.append(fetch_remote_manifest(pref, arch=arch))
            p_sources.append(pref)

    if not p_manifests:
        return {
            "ok": False,
            "mode": "manifest",
            "target": target_source,
            "parents": [],
            "config": config_report,
            "error": "no parent environment or parent manifest specified to verify reuse against",
        }

    reuse = analyze_layer_reuse(target_manifest, p_manifests)
    errors: List[str] = []
    if config_report is not None and not config_report["ok"]:
        errors.extend(config_report["issues"])
    if reuse["shared_layers"] < min_shared_layers:
        errors.append(
            f"layer reuse regression: shared_layers={reuse['shared_layers']} < required min_shared_layers={min_shared_layers}"
        )

    return {
        "ok": len(errors) == 0,
        "mode": "manifest",
        "target": target_source,
        "parents": p_sources,
        "config": config_report,
        "reuse": reuse,
        "errors": errors,
    }


# ---------------------------------------------------------------------------
# Offline .v2-bundle & .v2-oci integrity verification (for CI smoke / fallback)
# ---------------------------------------------------------------------------


def _sha256_file(path: Path) -> str:
    h = hashlib.sha256()
    with path.open("rb") as fh:
        for chunk in iter(lambda: fh.read(1024 * 1024), b""):
            h.update(chunk)
    return h.hexdigest()


def _check_artifact_file(
    base_dir: Path,
    rel_path: str,
    expected_sha256: str,
    label: str,
    verify_hashes: bool,
    errors: List[str],
) -> None:
    if not rel_path:
        return
    fpath = base_dir / rel_path
    if not fpath.is_file():
        errors.append(f"{label}: missing file {fpath}")
        return
    if verify_hashes and expected_sha256:
        want = expected_sha256.removeprefix("sha256:")
        got = _sha256_file(fpath)
        if got != want:
            errors.append(
                f"{label}: sha256 mismatch for {rel_path}: got {got}, want {want}"
            )


def _validate_kernel_meta_dir(
    kernel_dir: Path, verify_hashes: bool, errors: List[str], prefix: str = "kernel"
) -> Optional[Dict[str, Any]]:
    meta_path = kernel_dir / "kernel-meta.json"
    if not meta_path.is_file():
        errors.append(f"{prefix}: missing {meta_path}")
        return None
    try:
        meta = json.loads(meta_path.read_text(encoding="utf-8"))
    except Exception as exc:
        errors.append(f"{prefix}: invalid JSON in {meta_path}: {exc}")
        return None

    for field in ("schema_version", "version", "arch"):
        if not meta.get(field):
            errors.append(f"{prefix}: kernel-meta.json missing '{field}'")

    arts = meta.get("artifacts") or {}
    if not arts.get("image"):
        errors.append(f"{prefix}: kernel-meta.json missing 'artifacts.image'")
    else:
        _check_artifact_file(
            kernel_dir,
            arts.get("image", ""),
            arts.get("image_sha256", ""),
            f"{prefix}.image",
            verify_hashes,
            errors,
        )
    if arts.get("boot_modules"):
        _check_artifact_file(
            kernel_dir,
            arts.get("boot_modules", ""),
            arts.get("boot_modules_sha256", ""),
            f"{prefix}.boot_modules",
            verify_hashes,
            errors,
        )
    if arts.get("modules_img"):
        _check_artifact_file(
            kernel_dir,
            arts.get("modules_img", ""),
            arts.get("modules_img_sha256", ""),
            f"{prefix}.modules_img",
            verify_hashes,
            errors,
        )
    dbg = meta.get("debug") or {}
    if isinstance(dbg, dict) and dbg:
        if dbg.get("vmlinux"):
            _check_artifact_file(
                kernel_dir,
                dbg.get("vmlinux", ""),
                dbg.get("vmlinux_sha256", ""),
                f"{prefix}.debug.vmlinux",
                verify_hashes,
                errors,
            )
        if dbg.get("config"):
            _check_artifact_file(
                kernel_dir,
                dbg.get("config", ""),
                "",
                f"{prefix}.debug.config",
                False,
                errors,
            )
    return meta


def _validate_oci_layout(
    oci_dir: Path, arch: str, verify_hashes: bool, errors: List[str], label: str = "oci"
) -> Optional[Dict[str, Any]]:
    if not (oci_dir / "oci-layout").is_file():
        errors.append(f"{label}: missing oci-layout in {oci_dir}")
        return None
    try:
        manifest = load_local_manifest(oci_dir, arch=arch)
    except Exception as exc:
        errors.append(f"{label}: failed to load OCI manifest from {oci_dir}: {exc}")
        return None

    cfg = manifest.get("config") or {}
    layers = manifest.get("layers") or []
    if not layers:
        errors.append(f"{label}: manifest has no layers")
        return manifest

    descriptors: List[Tuple[str, Dict[str, Any]]] = [("config", cfg)] + [
        (f"layer[{idx}]", layer) for idx, layer in enumerate(layers)
    ]
    for desc_label, desc in descriptors:
        digest = desc.get("digest", "")
        if not digest.startswith("sha256:"):
            errors.append(f"{label}.{desc_label}: missing/invalid digest {digest!r}")
            continue
        hex_digest = digest.split(":", 1)[1]
        blob_path = oci_dir / "blobs" / "sha256" / hex_digest
        if not blob_path.is_file():
            errors.append(f"{label}.{desc_label}: missing blob {blob_path}")
            continue
        expected_size = desc.get("size")
        if expected_size is not None:
            actual_size = blob_path.stat().st_size
            if actual_size != int(expected_size):
                errors.append(
                    f"{label}.{desc_label}: blob size mismatch: got {actual_size}, want {expected_size}"
                )
        if verify_hashes:
            got = _sha256_file(blob_path)
            if got != hex_digest:
                errors.append(
                    f"{label}.{desc_label}: blob sha256 mismatch: got {got}, want {hex_digest}"
                )
    return manifest


def validate_bundle(
    repo_root: Path,
    env_rel: str,
    verify_hashes: bool = True,
    check_oci: bool = True,
    arch: str = "amd64",
) -> Dict[str, Any]:
    """Validate local .v2-bundle (and optional .v2-oci) integrity for a v2 environment."""
    norm = ci_dag.normalize_env_dir(env_rel)
    env_dir = repo_root / norm
    env_file = env_dir / ".env"
    errors: List[str] = []
    if not env_file.is_file():
        return {"ok": False, "env": norm, "errors": [f"missing .env: {env_file}"]}

    kv = ci_dag.parse_env_file(env_file)
    v2_mode = kv.get("V2_MODE", "").strip()
    publish_dbg = kv.get("V2_KERNEL_PUBLISH_DBG", "").strip().lower() in ("1", "true")
    effective_arch = kv.get("V2_ARCH", "").strip() or arch
    bundle_dir = env_dir / ".v2-bundle"
    oci_dir = env_dir / ".v2-oci"
    oci_dbg_dir = env_dir / ".v2-oci-dbg"

    summary: Dict[str, Any] = {
        "env": norm,
        "mode": v2_mode or "vm",
        "arch": effective_arch,
        "verified_hashes": verify_hashes,
        "checked_oci": check_oci,
    }

    if not bundle_dir.is_dir():
        errors.append(f"missing .v2-bundle directory: {bundle_dir}")
        return {"ok": False, **summary, "errors": errors}

    if v2_mode == "kernel":
        kmeta = _validate_kernel_meta_dir(bundle_dir, verify_hashes, errors, prefix="kernel")
        if kmeta:
            summary["kernel_version"] = kmeta.get("version", "")
        if check_oci:
            std_mf = _validate_oci_layout(oci_dir, effective_arch, verify_hashes, errors, label="oci")
            if std_mf:
                summary["oci_layers"] = len(std_mf.get("layers", []))
            if publish_dbg or oci_dbg_dir.is_dir():
                dbg_mf = _validate_oci_layout(
                    oci_dbg_dir, effective_arch, verify_hashes, errors, label="oci-dbg"
                )
                if std_mf and dbg_mf:
                    std_layers = std_mf.get("layers", [])
                    dbg_layers = dbg_mf.get("layers", [])
                    if std_layers and dbg_layers:
                        if std_layers[0].get("digest") != dbg_layers[0].get("digest"):
                            errors.append(
                                "oci-dbg: layer[0] digest does not match standard oci layer[0]"
                            )
                        else:
                            summary["dbg_shared_layer0"] = std_layers[0].get("digest")
    else:
        mf_path = bundle_dir / "vm-manifest.json"
        if not mf_path.is_file():
            errors.append(f"missing vm-manifest.json: {mf_path}")
        else:
            try:
                vm = json.loads(mf_path.read_text(encoding="utf-8"))
            except Exception as exc:
                errors.append(f"invalid JSON in {mf_path}: {exc}")
                vm = None

            if isinstance(vm, dict):
                for field in ("schema_version", "arch"):
                    if not vm.get(field):
                        errors.append(f"vm-manifest.json missing '{field}'")
                kernel_cfg = vm.get("kernel") or {}
                kdir_rel = kernel_cfg.get("dir", "")
                if not kdir_rel:
                    errors.append("vm-manifest.json missing 'kernel.dir'")
                else:
                    kmeta = _validate_kernel_meta_dir(
                        bundle_dir / kdir_rel, verify_hashes, errors, prefix="kernel"
                    )
                    if kmeta:
                        summary["kernel_version"] = kmeta.get("version", "")

                rootfs_layers = vm.get("rootfs_layers") or []
                if not rootfs_layers:
                    errors.append("vm-manifest.json has no rootfs_layers")
                summary["rootfs_layers"] = len(rootfs_layers)
                for idx, rl in enumerate(rootfs_layers):
                    _check_artifact_file(
                        bundle_dir,
                        rl.get("path", ""),
                        rl.get("sha256", ""),
                        f"rootfs_layers[{idx}]",
                        verify_hashes,
                        errors,
                    )

                for idx, dm in enumerate(vm.get("data_mounts") or []):
                    if dm.get("mode") == "seeded" and dm.get("base_image"):
                        _check_artifact_file(
                            bundle_dir,
                            dm.get("base_image", ""),
                            dm.get("base_sha256", ""),
                            f"data_mounts[{idx}]",
                            verify_hashes,
                            errors,
                        )

                initramfs = vm.get("initramfs") or {}
                if isinstance(initramfs, dict) and initramfs.get("path"):
                    _check_artifact_file(
                        bundle_dir,
                        initramfs.get("path", ""),
                        initramfs.get("sha256", ""),
                        "initramfs",
                        verify_hashes,
                        errors,
                    )

        if check_oci:
            oci_mf = _validate_oci_layout(oci_dir, effective_arch, verify_hashes, errors, label="oci")
            if oci_mf:
                summary["oci_layers"] = len(oci_mf.get("layers", []))

    return {
        "ok": len(errors) == 0,
        **summary,
        "errors": errors,
    }


# ---------------------------------------------------------------------------
# CLI entrypoints & formatting
# ---------------------------------------------------------------------------


def print_stats_table(data: Dict[str, Any]) -> None:
    print(
        f"Total environments: {data['total']}  |  v2: {data['v2']} ({data['v2_pct']}%)  |  v1: {data['v1']}"
    )
    print()
    print(f"{'Component':<28} {'Total':>6} {'v2':>5} {'v1':>5} {'v2 %':>7}")
    print("-" * 55)
    for c in data["components"]:
        print(
            f"{c['component']:<28} {c['total']:>6} {c['v2']:>5} {c['v1']:>5} {c['v2_pct']:>6.1f}%"
        )


def print_impact_tree(data: Dict[str, Any]) -> None:
    print(
        f"Target: {data['target']} (builder={data['builder']})  |  "
        f"direct={data['direct_count']}  transitive={data['transitive_count']}"
    )
    if data["upstreams"]:
        ups = ", ".join(
            f"{p} ({'/'.join(rs)})" for p, rs in sorted(data["upstreams"].items())
        )
        print(f"Upstreams: {ups}")
    print()

    def _walk(node: Dict[str, Any], prefix: str = "") -> None:
        children = node.get("children", [])
        for idx, child in enumerate(children):
            is_last = idx == len(children) - 1
            branch = "└── " if is_last else "├── "
            reasons = ", ".join(child.get("reasons", []))
            print(
                f"{prefix}{branch}{child['path']} [{child['builder']}] ({reasons})"
            )
            _walk(child, prefix + ("    " if is_last else "│   "))

    _walk(data["tree"])


def main(argv: Optional[Sequence[str]] = None) -> int:
    parser = argparse.ArgumentParser(
        description="dqd v2 migration governance, dependency impact, and OCI reuse auditor"
    )
    parser.add_argument("--repo", default=".", help="Repository root directory")
    sub = parser.add_subparsers(dest="command", required=True)

    p_stats = sub.add_parser("stats", help="Report v1/v2 migration coverage")
    p_stats.add_argument("--component", help="Filter by top-level component directory")
    p_stats.add_argument("--json", action="store_true", help="Emit JSON output")

    p_impact = sub.add_parser(
        "impact", help="Show direct and transitive downstream impact of an env"
    )
    p_impact.add_argument("target", help="Upstream environment path (e.g. ubuntu/24.04)")
    p_impact.add_argument("--registry", default=ci_dag.DEFAULT_REGISTRY)
    p_impact.add_argument("--namespace", default=ci_dag.DEFAULT_NAMESPACE)
    p_impact.add_argument("--json", action="store_true", help="Emit JSON output")

    p_new = sub.add_parser(
        "check-new-v2",
        help="Gate newly added environments to require BUILDER=v2 (or # V1_LEGACY_OK: <reason>)",
    )
    p_new.add_argument(
        "--base-ref",
        default="origin/main",
        help="Git ref to diff against for added .env files (default: origin/main)",
    )
    p_new.add_argument(
        "--env",
        action="append",
        dest="envs",
        help="Explicit environment path(s) to check (skips git diff)",
    )
    p_new.add_argument("--json", action="store_true", help="Emit JSON output")

    p_reuse = sub.add_parser(
        "check-reuse",
        help="Verify V2_PARENT_ENV configuration and OCI layer reuse against parent(s)",
    )
    p_reuse.add_argument("--env", help="Target environment path (e.g. runc/v1.5.2)")
    p_reuse.add_argument(
        "--parent",
        action="append",
        default=[],
        help="Explicit parent environment path(s) (default: read from .env)",
    )
    p_reuse.add_argument("--registry", default=ci_dag.DEFAULT_REGISTRY)
    p_reuse.add_argument("--namespace", default=ci_dag.DEFAULT_NAMESPACE)
    p_reuse.add_argument("--arch", default="amd64")
    p_reuse.add_argument(
        "--manifest-file",
        help="Local OCI manifest JSON file or OCI Image Layout directory for target",
    )
    p_reuse.add_argument(
        "--parent-manifest-file",
        action="append",
        default=[],
        help="Local OCI manifest JSON file(s) or OCI layout dir(s) for parent(s)",
    )
    p_reuse.add_argument(
        "--min-shared-layers",
        type=int,
        default=1,
        help="Minimum required shared layers (default: 1)",
    )
    p_reuse.add_argument(
        "--check-config-only",
        action="store_true",
        help="Only check .env/Dockerfile parent config without reading OCI manifests",
    )
    p_reuse.add_argument("--json", action="store_true", help="Emit JSON output")

    p_val = sub.add_parser(
        "validate-bundle",
        help="Verify local .v2-bundle (manifest/kernel-meta + SHA256s) and .v2-oci blobs",
    )
    p_val.add_argument("--env", required=True, help="Target environment path")
    p_val.add_argument(
        "--no-verify-hashes",
        action="store_true",
        help="Skip SHA256 verification (file existence and schema only)",
    )
    p_val.add_argument(
        "--skip-oci",
        action="store_true",
        help="Skip .v2-oci OCI layout and blob verification",
    )
    p_val.add_argument("--arch", default="amd64")
    p_val.add_argument("--json", action="store_true", help="Emit JSON output")

    args = parser.parse_args(argv)
    repo_root = Path(args.repo).resolve()

    try:
        if args.command == "stats":
            data = compute_stats(repo_root, component_filter=args.component)
            if args.json:
                print(json.dumps(data, indent=2, sort_keys=True))
            else:
                print_stats_table(data)
            return 0

        if args.command == "impact":
            data = compute_impact(
                repo_root,
                args.target,
                registry=args.registry,
                namespace=args.namespace,
            )
            if args.json:
                print(json.dumps(data, indent=2, sort_keys=True))
            else:
                print_impact_tree(data)
            return 0

        if args.command == "check-new-v2":
            data = check_new_v2(
                repo_root, env_paths=args.envs, base_ref=args.base_ref
            )
            if args.json:
                print(json.dumps(data, indent=2, sort_keys=True))
            else:
                for item in data["results"]:
                    status = item["status"].upper()
                    extra = (
                        f" ({item.get('reason') or item.get('message')})"
                        if item.get("reason") or item.get("message")
                        else ""
                    )
                    print(f"[{status}] {item['path']}{extra}")
                if not data["results"]:
                    print("No newly added environments to check.")
            return 0 if data["ok"] else 1

        if args.command == "check-reuse":
            data = run_check_reuse(
                repo_root=repo_root,
                env_rel=args.env,
                parent_envs=args.parent,
                registry=args.registry,
                namespace=args.namespace,
                arch=args.arch,
                manifest_file=args.manifest_file,
                parent_manifest_files=args.parent_manifest_file,
                min_shared_layers=args.min_shared_layers,
                check_config_only=args.check_config_only,
            )
            if args.json:
                print(json.dumps(data, indent=2, sort_keys=True))
            else:
                if data.get("reuse"):
                    r = data["reuse"]
                    print(f"Target:  {data['target']}")
                    print(f"Parents: {', '.join(data['parents'])}")
                    print(
                        f"Layers:  {r['shared_layers']}/{r['total_layers']} shared "
                        f"(prefix={r['shared_prefix_layers']})"
                    )
                    print(
                        f"Size:    total={r['total_mib']:.2f} MiB  "
                        f"shared={r['shared_mib']:.2f} MiB ({r['reuse_pct']}%)  "
                        f"added={r['added_mib']:.2f} MiB"
                    )
                if data.get("error"):
                    print(f"ERROR: {data['error']}", file=sys.stderr)
                for err in data.get("errors", []):
                    print(f"ERROR: {err}", file=sys.stderr)
                if args.check_config_only and data.get("config"):
                    cfg = data["config"]
                    if data["ok"]:
                        print(
                            f"[OK] {cfg['env']} (builder={cfg['builder']}, parent={cfg['parent_env'] or '-'})"
                        )
                    else:
                        for issue in cfg.get("issues", []):
                            print(f"ERROR: {issue}", file=sys.stderr)
            return 0 if data["ok"] else 1

        if args.command == "validate-bundle":
            data = validate_bundle(
                repo_root=repo_root,
                env_rel=args.env,
                verify_hashes=not args.no_verify_hashes,
                check_oci=not args.skip_oci,
                arch=args.arch,
            )
            if args.json:
                print(json.dumps(data, indent=2, sort_keys=True))
            else:
                if data["ok"]:
                    print(
                        f"[OK] {data['env']} (mode={data['mode']}, arch={data['arch']}, "
                        f"kernel={data.get('kernel_version') or '-'}, oci_layers={data.get('oci_layers', '-')})"
                    )
                else:
                    for err in data.get("errors", []):
                        print(f"ERROR: {err}", file=sys.stderr)
            return 0 if data["ok"] else 1
    except Exception as exc:
        print(f"v2_audit.py: error: {exc}", file=sys.stderr)
        return 1

    return 0


if __name__ == "__main__":
    raise SystemExit(main())
