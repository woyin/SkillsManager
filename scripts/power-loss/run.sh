#!/usr/bin/env bash
# Reproduce the power-loss recovery checks on this worktree.
#
# Usage:
#   scripts/power-loss/run.sh                # all scenarios, temp workspace
#   scripts/power-loss/run.sh -keep           # keep the temp workspace
#   scripts/power-loss/run.sh -only s5,s8     # single scenarios
#   scripts/power-loss/run.sh -json           # machine readable summary
#
# Exit code 0 means every assertion passed; 1 means at least one failed and the
# workspace path is printed for inspection. Requires go and sqlite3 on PATH.
set -euo pipefail
root="$(git rev-parse --show-toplevel)"
cd "$root"
exec go run ./scripts/power-loss "$@"
