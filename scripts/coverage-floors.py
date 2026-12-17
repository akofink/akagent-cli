"""Report merged Go coverage from a profile and enforce the coverage floors.

Usage: python3 -I scripts/coverage-floors.py <coverprofile>
"""

import os
import sys
from collections import defaultdict
from pathlib import Path

# Floors are tenths of a percent, measured after the durability tests.
TOTAL_FLOOR = 738
STORE_FLOOR = 722

blocks = {}
with Path(sys.argv[1]).open() as profile:
    next(profile)
    for line in profile:
        location, count, hits = line.rstrip().rsplit(" ", 2)
        filename = location.split(":", 1)[0]
        if filename.endswith("/cmd/akagent/main.go"):
            continue
        blocks[location] = (int(count), blocks.get(location, (0, False))[1] or int(hits) > 0)

covered = defaultdict(int)
statements = defaultdict(int)
for location, (count, hit) in blocks.items():
    package = location.split(":", 1)[0].rsplit("/", 1)[0]
    statements[package] += count
    if hit:
        covered[package] += count

total_covered = sum(covered.values())
total_statements = sum(statements.values())
summary = ["## Merged Go coverage", "", "| Package | Coverage |", "| --- | ---: |"]
for package in sorted(statements):
    percent = 100 * covered[package] / statements[package]
    summary.append(f"| `{package}` | {percent:.1f}% |")
total_percent = 100 * total_covered / total_statements if total_statements else 0
summary.append(f"| **Total** | **{total_percent:.1f}% ({total_covered}/{total_statements})** |")

floors = {"Total": (total_covered, total_statements, TOTAL_FLOOR)}
store_package = next((name for name in statements if name.endswith("/internal/store")), None)
if store_package is not None:
    floors["internal/store"] = (covered[store_package], statements[store_package], STORE_FLOOR)
failures = []
for name in ("Total", "internal/store"):
    if name not in floors:
        failures.append(f"{name}: coverage data missing")
        continue
    hit, count, floor = floors[name]
    if not count or hit * 1000 < floor * count:
        failures.append(f"{name}: {hit}/{count} is below {floor / 10:.1f}%")
summary.extend(["", f"Coverage floors: total {TOTAL_FLOOR / 10:.1f}%, internal/store {STORE_FLOOR / 10:.1f}%."])
if failures:
    summary.extend(["", "Coverage ratchet failed: " + "; ".join(failures)])

report = "\n".join(summary) + "\n"
print(report, end="")
if os.environ.get("GITHUB_STEP_SUMMARY"):
    with Path(os.environ["GITHUB_STEP_SUMMARY"]).open("a") as output:
        output.write(report)
if failures:
    print("\n".join(failures), file=sys.stderr)
    sys.exit(1)
