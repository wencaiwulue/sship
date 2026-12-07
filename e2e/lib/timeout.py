#!/usr/bin/env python3
"""Run commands with portable timeouts and owned nested process groups."""

import json
import os
import pathlib
import shutil
import signal
import subprocess
import sys
import tempfile
import time

REGISTRY_ENV = "E2E_TIMEOUT_REGISTRY"
GROUP_EXPIRED_ENV = "E2E_TIMEOUT_GROUP_EXPIRED"
CLEANUP_GRACE_ENV = "E2E_TIMEOUT_CLEANUP_GRACE"


def signal_group(pgid, sig):
    try:
        pgid = int(pgid)
    except (TypeError, ValueError):
        return
    if pgid <= 0:
        return
    try:
        os.killpg(pgid, sig)
    except (ProcessLookupError, PermissionError):
        pass


def group_alive(pgid):
    if pgid <= 0:
        return False
    try:
        os.killpg(pgid, 0)
        return True
    except ProcessLookupError:
        return False
    except PermissionError:
        # Unknown or inaccessible is alive for escalation purposes, never proof
        # that a process group has already disappeared.
        return True


def wait_for_groups(groups, seconds):
    deadline = time.monotonic() + seconds
    while time.monotonic() < deadline:
        if not any(group_alive(pgid) for pgid in groups):
            return
        time.sleep(0.05)


def terminate_groups(groups):
    groups = {int(pgid) for pgid in groups if int(pgid) > 0}
    for sig, grace in ((signal.SIGQUIT, 2), (signal.SIGTERM, 2), (signal.SIGKILL, 0)):
        for pgid in groups:
            signal_group(pgid, sig)
        if grace:
            wait_for_groups(groups, grace)


def descendant_groups(root_pid, registry, own_pgid):
    """Return only groups led by a current descendant of root_pid.

    Nested timeout wrappers register their child group, while the process-table
    walk also covers a descendant that called setsid without using the wrapper.
    A failed process query falls back to live wrappers in the caller's own group;
    it never guesses a group from an unvalidated stale registry entry.
    """
    try:
        query = subprocess.run(
            ["ps", "-axo", "pid=,ppid=,pgid="],
            capture_output=True,
            text=True,
            check=False,
        )
    except OSError:
        query = None

    descendants = set()
    groups = set()
    if query is not None and query.returncode == 0:
        rows = []
        children = {}
        for line in query.stdout.splitlines():
            fields = line.split()
            if len(fields) != 3:
                continue
            try:
                pid, ppid, pgid = (int(value) for value in fields)
            except ValueError:
                continue
            rows.append((pid, pgid))
            children.setdefault(ppid, []).append(pid)
        pending = [root_pid]
        while pending:
            parent = pending.pop()
            for child in children.get(parent, []):
                if child not in descendants:
                    descendants.add(child)
                    pending.append(child)
        for pid, pgid in rows:
            if pid == pgid and pid in descendants and pgid > 0 and pgid != own_pgid:
                groups.add(pgid)

    for record in pathlib.Path(registry).glob("*.json"):
        try:
            value = json.loads(record.read_text())
            wrapper = int(value["wrapper"])
            pgid = int(value["pgid"])
        except (OSError, ValueError, KeyError, TypeError):
            continue
        if pgid <= 0 or pgid == own_pgid:
            continue
        if descendants:
            if wrapper in descendants or pgid in descendants:
                groups.add(pgid)
        else:
            try:
                if os.getpgid(wrapper) == own_pgid:
                    groups.add(pgid)
            except (OSError, ProcessLookupError):
                pass
    return groups


def cleanup_grace():
    try:
        return max(0.1, float(os.environ.get(CLEANUP_GRACE_ENV, "20")))
    except ValueError:
        return 20.0


def expire(process, registry, is_root, group_expired):
    own_pgid = process.pid
    if is_root:
        try:
            pathlib.Path(group_expired).write_text("expired\n")
        except OSError as error:
            print(f"timeout: could not publish group expiry: {error}", file=sys.stderr)

    nested = descendant_groups(own_pgid, registry, own_pgid)
    if is_root and nested:
        # Let the inner wrapper return 124 so run-scenarios can collect stacks,
        # clean Compose and publish a sanitized TIMEOUT for the active scenario.
        terminate_groups(nested)
        try:
            process.wait(timeout=cleanup_grace())
            return 124
        except subprocess.TimeoutExpired:
            # A wedged diagnostic/cleanup must not extend the job indefinitely.
            nested |= descendant_groups(own_pgid, registry, own_pgid)
            terminate_groups(nested | {own_pgid})
    else:
        terminate_groups({own_pgid} | nested)

    try:
        process.wait(timeout=2)
    except subprocess.TimeoutExpired:
        signal_group(own_pgid, signal.SIGKILL)
        try:
            process.wait(timeout=2)
        except subprocess.TimeoutExpired:
            pass
    return 124


def main():
    if len(sys.argv) < 3:
        print(f"usage: {sys.argv[0]} <seconds> <command> [argument ...]", file=sys.stderr)
        return 2
    try:
        seconds = float(sys.argv[1])
        if seconds < 0:
            raise ValueError
    except ValueError:
        print("timeout: seconds must be a non-negative number", file=sys.stderr)
        return 2

    environment = os.environ.copy()
    is_root = not environment.get(REGISTRY_ENV)
    if is_root:
        registry = tempfile.mkdtemp(prefix="sship-timeout-")
        group_expired = os.path.join(registry, "group-expired")
        environment[REGISTRY_ENV] = registry
        environment[GROUP_EXPIRED_ENV] = group_expired
    else:
        registry = environment[REGISTRY_ENV]
        group_expired = environment[GROUP_EXPIRED_ENV]
    record = pathlib.Path(registry) / f"{os.getpid()}.json"

    try:
        process = subprocess.Popen(sys.argv[2:], start_new_session=True, env=environment)
    except OSError as error:
        print(f"timeout: could not start command: {error}", file=sys.stderr)
        if is_root:
            shutil.rmtree(registry, ignore_errors=True)
        return 127

    try:
        temporary = record.with_suffix(".tmp")
        temporary.write_text(json.dumps({"wrapper": os.getpid(), "pgid": process.pid}))
        os.replace(temporary, record)
    except OSError as error:
        print(f"timeout: could not register process group: {error}", file=sys.stderr)
        terminate_groups({process.pid})
        try:
            process.wait(timeout=2)
        except subprocess.TimeoutExpired:
            pass
        if is_root:
            shutil.rmtree(registry, ignore_errors=True)
        return 125

    try:
        try:
            result = process.wait(timeout=seconds)
        except subprocess.TimeoutExpired:
            return expire(process, registry, is_root, group_expired)
        if not is_root and os.path.exists(group_expired):
            return 124
        return result
    finally:
        try:
            record.unlink()
        except OSError:
            pass
        if is_root:
            shutil.rmtree(registry, ignore_errors=True)


if __name__ == "__main__":
    sys.exit(main())
