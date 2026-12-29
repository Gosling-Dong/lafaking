#!/usr/bin/env bash
# coverage-check.sh <profile> <threshold>
set -euo pipefail
f="${1:-coverage.out}"
th="${2:-70}"
go tool cover -func="$f" | tail -1 | awk -v th="$th" '{
  pct = substr($3, 1, length($3)-1) + 0
  if (pct + 0.0001 >= th) { printf "coverage: %.1f%% (threshold %.0f%%) PASS\n", pct, th; exit 0 }
  printf "coverage: %.1f%% (threshold %.0f%%) FAIL\n", pct, th; exit 1
}'
