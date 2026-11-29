#!/usr/bin/env python3
"""Sample fixed-category descendant counts and resource sums; identities stay local."""
import math
import os
import signal
import subprocess
import sys
import time
from datetime import datetime, timezone

CATEGORIES = ("go", "compile", "link", "test", "linter", "unknown")
NAMES = {"go": "go", "compile": "compile", "link": "link", "gc.test": "test", "golangci-lint": "linter"}


def selected_processes(rows, root, exclude):
    if root not in rows or exclude not in rows or root == exclude:
        raise ValueError("root or sampler absent")
    descendants = {root}
    omitted = {exclude}
    for group in (descendants, omitted):
        while True:
            added = {pid for pid, row in rows.items() if row[0] in group} - group
            if not added:
                break
            group.update(added)
    return descendants - omitted - {root}


def count_processes(snapshot, root, exclude):
    """Keep the original count-only input contract for existing consumers."""
    rows = {}
    for line in snapshot.splitlines():
        fields = line.strip().split(None, 2)
        if len(fields) != 3 or not fields[0].isdigit() or not fields[1].isdigit():
            raise ValueError("invalid process snapshot")
        pid = int(fields[0])
        if pid in rows:
            raise ValueError("duplicate PID")
        rows[pid] = (int(fields[1]), fields[2])
    counts = dict.fromkeys(CATEGORIES, 0)
    for pid in selected_processes(rows, root, exclude):
        category = NAMES.get(os.path.basename(rows[pid][1]), "unknown")
        counts[category] += 1
    return counts


def sample_processes(snapshot, root, exclude):
    rows = {}
    for line in snapshot.splitlines():
        fields = line.strip().split(None, 4)
        if len(fields) != 5 or not fields[0].isdigit() or not fields[1].isdigit() or not fields[2].isdigit():
            raise ValueError("invalid process snapshot")
        pid = int(fields[0])
        if pid in rows:
            raise ValueError("duplicate PID")
        try:
            cpu = float(fields[3])
        except ValueError as exc:
            raise ValueError("invalid CPU") from exc
        if not math.isfinite(cpu) or cpu < 0:
            raise ValueError("invalid CPU")
        rows[pid] = (int(fields[1]), fields[4], int(fields[2]), cpu)
    totals = {key: [0, 0, 0.0] for key in CATEGORIES}
    for pid in selected_processes(rows, root, exclude):
        _, command, rss, cpu = rows[pid]
        item = totals[NAMES.get(os.path.basename(command), "unknown")]
        item[0] += 1
        item[1] += rss
        item[2] += cpu
        if not math.isfinite(item[2]):
            raise ValueError("invalid aggregate CPU")
    return totals


def format_sample(totals):
    return " ".join("{}={} {}_rss_kib={} {}_cpu_pct={:.1f}".format(
        key, totals[key][0], key, totals[key][1], key, totals[key][2]) for key in CATEGORIES)


def format_snapshot(snapshot, root, exclude):
    try:
        return format_sample(sample_processes(snapshot, root, exclude))
    except ValueError:
        return "unavailable"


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
            result = subprocess.run(["ps", "-axo", "pid=,ppid=,rss=,pcpu=,comm="], capture_output=True, text=True, timeout=3, check=True)
            print(prefix, format_snapshot(result.stdout, root, os.getpid()), flush=True)
        except (OSError, subprocess.SubprocessError, ValueError):
            print(prefix, "unavailable", flush=True)
        for _ in range(30):
            if stop:
                break
            time.sleep(1)


if __name__ == "__main__":
    main()
