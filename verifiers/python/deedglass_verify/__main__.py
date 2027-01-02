"""python -m deedglass_verify <bundle.tar.gz | deeds.jsonl | deed.json> [--keys keys.json] [--strict] [--json]

Exit 0 when everything verifies, 1 on a failure, 2 when it cannot decide (DEED_SPEC.md section 11.3).
"""

from __future__ import annotations

import argparse
import json
import sys

from .errors import VerifyError
from .keys import KeySet, parse_key_set
from .rfc3161 import Cert, parse_pem_roots, parse_timestamps_file
from .verifier import Report, split_lines, verify_bundle, verify_lines, verify_one, verify_timestamps

MAX_TIMESTAMPS_FILE = 256 << 20


def run(
    path: str,
    keys_path: str | None,
    strict: bool,
    timestamps_paths: list[str] | None = None,
    tsa_roots_path: str | None = None,
) -> Report:
    rep = Report(needs_pinned=strict)
    keys: KeySet | None = None
    if keys_path is not None:
        with open(keys_path, "rb") as kf:
            try:
                keys = parse_key_set(kf.read())
            except VerifyError as e:
                rep.failure = e
                return rep
        rep.keys_pinned = True
    tsa_roots: list[Cert] | None = None
    if tsa_roots_path is not None:
        with open(tsa_roots_path, "rb") as rf:
            tsa_roots = parse_pem_roots(rf.read())
    ts_docs = []
    for tp in timestamps_paths or []:
        with open(tp, "rb") as tf:
            ts_docs.append(parse_timestamps_file(tf.read(), MAX_TIMESTAMPS_FILE, in_bundle=False))
    with open(path, "rb") as f:
        head = f.read(2)
        f.seek(0)
        if head == b"\x1f\x8b":
            keys = verify_bundle(rep, f, keys, strict, tsa_roots=tsa_roots, extra_timestamps=ts_docs)
        elif path.endswith(".jsonl"):
            verify_lines(rep, split_lines(f.read()), keys, strict)
            verify_timestamps(rep, ts_docs, tsa_roots)
        else:
            data = f.read()
            lines = split_lines(data.strip())
            if len(lines) > 1 and all(ln.strip().startswith(b"{") and ln.strip().endswith(b"}") for ln in lines[:2]):
                verify_lines(rep, lines, keys, strict)
            else:
                verify_one(rep, data, keys, strict)
            verify_timestamps(rep, ts_docs, tsa_roots)
    if keys is not None and keys.has_test_keys:
        rep.warnings.append({"code": "test_keys", "message": "These deeds were sealed by Deedglass's published test keys. They mean nothing outside tests."})
    return rep


def human(rep: Report, path: str) -> str:
    out = []
    if rep.failure is None and rep.result == "cannot_determine":
        out.append(f"○ {rep.intact} deeds verified against keys from the bundle itself; --strict needs the issuer's keys (--keys).")
    elif rep.failure is None:
        span = f" · {rep.frm[:10]} → {rep.to[:10]}" if rep.frm and rep.to else ""
        chain = " · chain intact" if rep.chain == "intact" else ""
        out.append(f"✓ {rep.intact} deed{'s' if rep.intact != 1 else ''}{chain} · {len(rep.keys_used)} seal key{'s' if len(rep.keys_used) != 1 else ''}{span}")
    else:
        msg, nxt = rep.failure.message()
        out.append(f"✕ {msg}")
        out.append(f"  next       {nxt}")
    b = rep.bundle
    if b and b["manifest"] == "ok":
        out.append("✓ Bundle manifest matches" + (f" · sealed by {b['sealed_by']}" if b.get("sealed_by") else ""))
    for w in rep.warnings:
        out.append(f"○ {w['message']}")
    return "\n".join(out)


def main(argv: list[str] | None = None) -> int:
    ap = argparse.ArgumentParser(prog="deedglass_verify", description="Check Deedglass deeds and export bundles offline, from the spec alone.")
    ap.add_argument("path", help="an export bundle (.tar.gz), a .jsonl chain, or one deed (.json)")
    ap.add_argument("--keys", help="the issuer's keys.json (a bundle's own keys are used when omitted)")
    ap.add_argument("--timestamps", action="append", default=[], help="a timestamps.json to compare with the chain (repeatable)")
    ap.add_argument("--tsa-roots", help="PEM roots of the TSAs you trust")
    ap.add_argument("--strict", action="store_true", help="also require canonical bytes (non_canonical)")
    ap.add_argument("--json", action="store_true", help="print the verification report as JSON")
    a = ap.parse_args(argv)
    try:
        rep = run(a.path, a.keys, a.strict, timestamps_paths=a.timestamps, tsa_roots_path=a.tsa_roots)
    except (OSError, ValueError) as e:
        name = getattr(e, "filename", None) or a.tsa_roots or a.path
        msg = getattr(e, "strerror", None) or str(e)
        print(f"✕ Can't read {name}: {msg}", file=sys.stderr)
        return 2
    except VerifyError as e:
        msg, nxt = e.message()
        if a.json:
            print(json.dumps({"error": {"code": e.code, "message": msg, "next": nxt}}))
        else:
            print(f"✕ {msg}\n  next       {nxt}", file=sys.stderr)
        return 1
    print(json.dumps(rep.to_json(), indent=2, ensure_ascii=False) if a.json else human(rep, a.path))
    return rep.exit_code


if __name__ == "__main__":
    sys.exit(main())
