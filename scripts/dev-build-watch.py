#!/usr/bin/env python3
"""Keep the development CLI and global symlink current after source changes."""

import argparse
import fcntl
import hashlib
import json
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import time


def fingerprint(repo):
    digest = hashlib.sha256()
    excluded = {".git", ".codedb", ".agents", ".codex", "node_modules", "build", "downloads", "docs", ".playwright-mcp"}
    for directory, dirs, files in os.walk(repo):
        dirs[:] = sorted(d for d in dirs if d not in excluded)
        for name in sorted(files):
            path = Path(directory) / name
            relative = path.relative_to(repo)
            if not (path.suffix in {".go", ".c", ".h", ".s"} or name in {"go.mod", "go.sum", "Makefile", ".tool-versions"} or str(relative).startswith("internal/web/")):
                continue
            digest.update(str(relative).encode())
            digest.update(b"\0")
            digest.update(path.read_bytes())
    return digest.hexdigest()


def binary_stamp(path):
    try:
        stat = path.stat()
        return [stat.st_ino, stat.st_size, stat.st_mtime_ns]
    except FileNotFoundError:
        return None


def write_state(path, state):
    temporary = path.with_suffix(".tmp")
    temporary.write_text(json.dumps(state, indent=2) + "\n")
    os.replace(temporary, path)


def link_binary(binary, target, state_dir):
    if target.is_symlink() and target.resolve() == binary:
        return
    if target.is_dir():
        raise RuntimeError("Global executable path is a directory: " + str(target))
    target.parent.mkdir(parents=True, exist_ok=True)
    if target.exists() and not target.is_symlink():
        shutil.copy2(target, state_dir / ("previous-global-" + str(time.time_ns())))
    staging = target.with_name(".gofi-link-" + str(os.getpid()))
    try:
        staging.symlink_to(binary)
        os.replace(staging, target)
    finally:
        if staging.is_symlink():
            staging.unlink()
    if not target.is_symlink() or target.resolve() != binary or not os.access(target, os.X_OK):
        raise RuntimeError("Global executable verification failed")


def ensure_current(repo, target, state_dir, go, force=False):
    repo, target, state_dir = Path(repo).resolve(), Path(target), Path(state_dir)
    state_dir.mkdir(parents=True, exist_ok=True)
    state_file = state_dir / "build.json"
    binary = repo / "gofi"
    with (state_dir / "build.lock").open("a") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX)
        try:
            state = json.loads(state_file.read_text())
        except (FileNotFoundError, ValueError):
            state = {}
        for _ in range(3):
            before = fingerprint(repo)
            if not force and state.get("source") == before and state.get("go") == go:
                if state.get("status") == "failed":
                    return 1
                if state.get("binary") == binary_stamp(binary) and os.access(binary, os.X_OK):
                    link_binary(binary, target, state_dir)
                    return 0
            fd, staging_name = tempfile.mkstemp(prefix=".gofi-build-", dir=repo)
            os.close(fd)
            staging = Path(staging_name)
            log_file = state_dir / "last-build.log"
            print(time.strftime("%Y-%m-%d %H:%M:%S"), "Building updated GoFi", flush=True)
            try:
                env = os.environ.copy()
                env["GOTOOLCHAIN"] = "local"
                try:
                    with log_file.open("w") as log:
                        result = subprocess.run(
                            ["/usr/bin/make", "build-cli", "GOCMD=" + go, "NEW_BINARY_NAME=" + str(staging)],
                            cwd=repo, env=env, stdout=log, stderr=subprocess.STDOUT, timeout=600,
                        )
                        if result.returncode == 0:
                            subprocess.run([str(staging), "--version"], cwd=repo, env=env, check=True, timeout=15, stdout=log, stderr=log)
                except (OSError, subprocess.SubprocessError) as error:
                    with log_file.open("a") as log:
                        log.write("\nBuild verification failed: " + str(error) + "\n")
                    write_state(state_file, {"source": before, "go": go, "status": "failed", "log": str(log_file)})
                    return 1
                if result.returncode:
                    write_state(state_file, {"source": before, "go": go, "status": "failed", "log": str(log_file)})
                    print("Build failed; previous executable retained. See " + str(log_file), flush=True)
                    return result.returncode
                if fingerprint(repo) != before:
                    print("Source changed during build; rebuilding before installation", flush=True)
                    continue
                os.replace(staging, binary)
                link_binary(binary, target, state_dir)
                write_state(state_file, {
                    "source": before, "go": go, "status": "ready", "binary": binary_stamp(binary),
                    "sha256": hashlib.sha256(binary.read_bytes()).hexdigest(),
                    "built_at": time.strftime("%Y-%m-%dT%H:%M:%S%z"), "target": str(target),
                })
                print("Build verified; global executable -> " + str(binary), flush=True)
                return 0
            finally:
                if staging.exists():
                    staging.unlink()
        raise RuntimeError("Source kept changing during three builds; waiting for a stable version")


def main():
    config_path = Path.home() / ".local/state/gofi-build-watch/config.json"
    config = json.loads(config_path.read_text()) if config_path.exists() else {}
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--repo", type=Path, default=Path(__file__).resolve().parent.parent)
    parser.add_argument("--target", type=Path, default=Path("/usr/local/bin/gofi"))
    parser.add_argument("--state-dir", type=Path, default=Path.home() / ".local/state/gofi-build-watch")
    parser.add_argument("--go", default=os.environ.get("GOFI_GO_BIN") or config.get("go") or shutil.which("go"))
    parser.add_argument("--module-cache", default=config.get("module_cache"))
    parser.add_argument("--watch", action="store_true")
    parser.add_argument("--force", action="store_true")
    parser.add_argument("--interval", type=float, default=2)
    args = parser.parse_args()
    if not args.go:
        parser.error("Go executable unavailable; supply --go")
    if args.module_cache:
        os.environ["GOMODCACHE"] = args.module_cache
    while True:
        try:
            status = ensure_current(args.repo, args.target, args.state_dir, args.go, args.force)
        except (OSError, RuntimeError, subprocess.SubprocessError) as error:
            print("GoFi build watcher: " + str(error), flush=True)
            status = 1
        if not args.watch:
            return status
        args.force = False
        time.sleep(max(1, args.interval))


if __name__ == "__main__":
    raise SystemExit(main())
