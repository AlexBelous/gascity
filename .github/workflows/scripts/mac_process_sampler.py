#!/usr/bin/env python3
"""Sample only fixed-category descendant counts; process identities stay local."""
import os
import signal
import subprocess
import sys
import time
from datetime import datetime, timezone


def count_processes(snapshot, root, exclude):
    rows = {}
    for line in snapshot.splitlines():
        fields = line.strip().split(None, 2)
        if len(fields) != 3 or not fields[0].isdigit() or not fields[1].isdigit():
            raise ValueError("invalid process snapshot")
        rows[int(fields[0])] = (int(fields[1]), fields[2])
    if root not in rows:
        raise ValueError("root absent")
    descendants = {root}
    while True:
        added = {pid for pid, (parent, _) in rows.items() if parent in descendants} - descendants
        if not added:
            break
        descendants.update(added)
    omitted = {exclude}
    while True:
        added = {pid for pid, (parent, _) in rows.items() if parent in omitted} - omitted
        if not added:
            break
        omitted.update(added)
    counts = {key: 0 for key in ("go", "compile", "link", "test", "linter", "unknown")}
    names = {"go": "go", "compile": "compile", "link": "link", "gc.test": "test", "golangci-lint": "linter"}
    for pid in descendants - omitted - {root}:
        name = os.path.basename(rows[pid][1])
        counts[names.get(name, "unknown")] += 1
    return counts


def main():
    root = int(sys.argv[1])
    stop = False

    def terminate(_sig, _frame):
        nonlocal stop
        stop = True

    signal.signal(signal.SIGTERM, terminate)
    signal.signal(signal.SIGINT, terminate)
    start = time.monotonic()
    while not stop:
        stamp = datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")
        prefix = "mac-process utc={} elapsed={}s".format(stamp, int(time.monotonic() - start))
        try:
            result = subprocess.run(["ps", "-axo", "pid=,ppid=,comm="], capture_output=True, text=True, timeout=3, check=True)
            counts = count_processes(result.stdout, root, os.getpid())
            print(prefix, " ".join("{}={}".format(k, v) for k, v in counts.items()), flush=True)
        except (OSError, subprocess.SubprocessError, ValueError):
            print(prefix, "unavailable", flush=True)
        for _ in range(30):
            if stop:
                break
            time.sleep(1)


if __name__ == "__main__":
    main()
