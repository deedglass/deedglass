#!/usr/bin/env bash
# scripts/cover_check.sh (S07): measure deduplicated Go statement coverage (across -coverpkg
# profiles so cross-package callers count without double counting) and TypeScript/Python coverage.
#
# Usage:
#   scripts/cover_check.sh [--unit]                    # offline -short check + pure package >=80% floors + web/verify V8 check
#   scripts/cover_check.sh --merge [--threshold N] f...# deduplicate and enforce >= N% (default 80.0) across combined profiles
set -euo pipefail
cd "$(dirname "$0")/.."

THRESHOLD="${DEEDGLASS_COVER_THRESHOLD:-80.0}"
SHORT_FLOOR="${DEEDGLASS_SHORT_COVER_FLOOR:-64.0}"
MODE="unit"
FILES=()

while [ "$#" -gt 0 ]; do
  case "$1" in
    --unit)
      MODE="unit"
      shift
      ;;
    --merge)
      MODE="merge"
      shift
      ;;
    --threshold)
      THRESHOLD="${2:?missing threshold after --threshold}"
      shift 2
      ;;
    *)
      FILES+=("$1")
      shift
      ;;
  esac
done

summarize_profiles() {
  local min_pct="$1"
  local check_pure="$2"
  shift 2
  python3 - "$min_pct" "$check_pure" "$@" <<'PY'
import sys
from collections import defaultdict

min_pct = float(sys.argv[1])
check_pure = sys.argv[2] == "1"
paths = sys.argv[3:]
if not paths:
    print("cover-check: no coverage profile files supplied", file=sys.stderr)
    sys.exit(2)

blocks = {}
for path in paths:
    with open(path, "r", encoding="utf-8") as fh:
        for line in fh:
            if line.startswith("mode:") or not line.strip():
                continue
            loc, n_s, cnt_s = line.strip().rsplit(" ", 2)
            n, cnt = int(n_s), int(cnt_s)
            prev = blocks.get(loc)
            if prev is None:
                blocks[loc] = [n, cnt]
            elif cnt > prev[1]:
                prev[1] = cnt

pkg = defaultdict(lambda: [0, 0])
prod = [0, 0]
helper_suffixes = ("test", "/gen", "/orbgen", "/fetch", "/catalogdocs", "/slackstore")
helper_substrings = ("/cmd/gen", "/cmd/corpus", "/cmd/embedgz", "/cmd/playgen", "/cmd/attack-report")

for loc, (n, cnt) in blocks.items():
    f = loc.split(":")[0]
    p = "/".join(f.split("/")[:-1]).replace("github.com/deedglass/deedglass/", "")
    pkg[p][0] += n
    if cnt > 0:
        pkg[p][1] += n
    is_helper = any(p.endswith(s) for s in helper_suffixes) or any(s in p for s in helper_substrings)
    if not is_helper:
        prod[0] += n
        if cnt > 0:
            prod[1] += n

tot_s = sum(v[0] for v in pkg.values())
tot_c = sum(v[1] for v in pkg.values())
pct_all = (100.0 * tot_c / tot_s) if tot_s else 0.0
pct_prod = (100.0 * prod[1] / prod[0]) if prod[0] else 0.0

print(f"Go statements (all):  {tot_c}/{tot_s} ({pct_all:.2f}%) · threshold >= {min_pct:.1f}%")
print(f"Go statements (prod): {prod[1]}/{prod[0]} ({pct_prod:.2f}%)")

failed = False
if check_pure:
    pure_targets = {
        "internal/ids": 80.0,
        "internal/config": 80.0,
        "internal/deed": 80.0,
        "internal/deed/archive": 80.0,
        "internal/policy": 80.0,
        "internal/sqlguard": 80.0,
        "internal/orderedjson": 80.0,
        "internal/connector/fhir/pas": 80.0,
        "internal/scan": 80.0,
        "internal/learn": 80.0,
        "internal/httpx": 80.0,
    }
    for p, floor in pure_targets.items():
        s, c = pkg.get(p, (0, 0))
        got = (100.0 * c / s) if s else 0.0
        status = "ok" if got >= floor else "FAIL"
        print(f"  {status:4s} {got:5.1f}% ({c:4d}/{s:4d}) {p} (floor >= {floor:.1f}%)")
        if got < floor:
            failed = True

if pct_all < min_pct:
    print(f"✕ Go aggregate statement coverage {pct_all:.2f}% is below {min_pct:.1f}%", file=sys.stderr)
    failed = True

if failed:
    sys.exit(1)
print(f"✓ Go coverage gate passed ({pct_all:.2f}% >= {min_pct:.1f}%)")
PY
}

if [ "$MODE" = "merge" ]; then
  summarize_profiles "$THRESHOLD" 0 "${FILES[@]}"
  exit 0
fi

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
echo "== Go -short statement coverage"
go test -short -count=1 -coverpkg=./internal/...,./pkg/...,./ee/...,./cmd/deedglass/... -coverprofile="$tmp/short.out" ./internal/... ./cmd/deedglass/... ./pkg/... ./ee/... >/dev/null
summarize_profiles "$SHORT_FLOOR" 1 "$tmp/short.out"

if [ -d sdk/typescript/node_modules/@vitest/coverage-v8 ] && [ -d web/verify/node_modules ]; then
  echo "== web/verify V8 coverage"
  (cd sdk/typescript && npx vitest run --root ../../web/verify --coverage.enabled --coverage.provider=v8 --coverage.include='src/*.ts' --coverage.exclude='src/*.gen.ts' --coverage.reporter=text-summary --coverage.thresholds.statements=85 --coverage.thresholds.lines=90 >/dev/null)
  rm -rf web/verify/coverage
  echo "✓ web/verify coverage passed (>= 85% statements, >= 90% lines)"
fi
