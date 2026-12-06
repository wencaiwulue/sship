#!/usr/bin/env python3
"""Run a command in its own process group with portable timeout handling."""

import os
import signal
import subprocess
import sys
import time


def signal_group(pgid, sig):
    try:
        os.killpg(pgid, sig)
    except (ProcessLookupError, PermissionError):
        pass


def group_alive(pgid):
    try:
        os.killpg(pgid, 0)
        return True
    except ProcessLookupError:
        return False
    except PermissionError:
        # macOS can report EPERM when only a reaped leader or zombie remains.
        return False


def wait_for_group(pgid, seconds):
    deadline = time.monotonic() + seconds
    while time.monotonic() < deadline:
        if not group_alive(pgid):
            return
        time.sleep(0.05)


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

    try:
        process = subprocess.Popen(sys.argv[2:], start_new_session=True)
    except OSError as error:
        print(f"timeout: could not start command: {error}", file=sys.stderr)
        return 127

    try:
        return process.wait(timeout=seconds)
    except subprocess.TimeoutExpired:
        pass

    pgid = process.pid
    signal_group(pgid, signal.SIGQUIT)
    wait_for_group(pgid, 2)
    signal_group(pgid, signal.SIGTERM)
    wait_for_group(pgid, 2)
    signal_group(pgid, signal.SIGKILL)
    try:
        process.wait(timeout=2)
    except subprocess.TimeoutExpired:
        pass
    return 124


if __name__ == "__main__":
    sys.exit(main())
