#!/usr/bin/env python3
"""Standalone RFC 3161 ASN.1 DER verification & negative test suite for verifiers/python and verifiers/js.

Tests OpenSSL RSA & EC tokens, stamped.tar.gz (--tsa-roots pinning), cut.tar.gz (chain_tail_missing),
head mismatches (timestamp_mismatch), and malformed/tampered DER & CMS/ESS cases (timestamp_invalid).
"""

from __future__ import annotations

import base64
import hashlib
import io
import json
import os
import subprocess
import sys
import tarfile
import tempfile
from typing import Any

REPO = os.path.abspath(os.path.join(os.path.dirname(__file__), ".."))
PY_ENV = dict(os.environ, PYTHONPATH=os.path.join(REPO, "verifiers", "python"))
JS_MOD = os.path.join(REPO, "verifiers", "js", "deedglass-verify.mjs")


def b64u(data: bytes) -> str:
    return base64.urlsafe_b64encode(data).rstrip(b"=").decode("ascii")


def b64u_dec(s: str) -> bytes:
    return base64.urlsafe_b64decode(s + "=" * (-len(s) % 4))


def jcs(obj: Any) -> bytes:
    return json.dumps(obj, sort_keys=True, separators=(",", ":"), ensure_ascii=False).encode("utf-8")


def der_len_end(buf: bytes, off: int) -> tuple[int, int]:
    """Minimal DER TLV reader for test-case extraction/mutation ONLY."""
    off += 1
    first = buf[off]
    off += 1
    if first < 0x80:
        return off, off + first
    n = first & 0x7F
    ln = int.from_bytes(buf[off : off + n], "big")
    off += n
    return off, off + ln


def extract_openssl_token(tsr: bytes) -> bytes:
    """Extracts the CMS ContentInfo token from a TimeStampResp (SEQUENCE { status, token })."""
    c_start, c_end = der_len_end(tsr, 0)
    _, st_end = der_len_end(tsr, c_start)
    return tsr[st_end:c_end]


def run_py(args: list[str]) -> tuple[int, dict[str, Any]]:
    p = subprocess.run([sys.executable, "-m", "deedglass_verify", *args, "--json"], capture_output=True, text=True, env=PY_ENV, timeout=60)
    try:
        return p.returncode, json.loads(p.stdout)
    except json.JSONDecodeError as e:
        raise AssertionError(f"python failed to emit JSON (rc={p.returncode}): stdout={p.stdout!r} stderr={p.stderr!r}") from e


def run_js(args: list[str]) -> tuple[int, dict[str, Any]]:
    p = subprocess.run(["node", JS_MOD, *args, "--json"], capture_output=True, text=True, timeout=60)
    try:
        return p.returncode, json.loads(p.stdout)
    except json.JSONDecodeError as e:
        raise AssertionError(f"js failed to emit JSON (rc={p.returncode}): stdout={p.stdout!r} stderr={p.stderr!r}") from e


def run_both(args: list[str], label: str) -> tuple[dict[str, Any], dict[str, Any]]:
    rc_py, rep_py = run_py(args)
    rc_js, rep_js = run_js(args)
    assert rc_py == rc_js, f"{label}: exit code mismatch py={rc_py} js={rc_js}\npy={rep_py}\njs={rep_js}"
    assert rep_py["result"] == rep_js["result"], f"{label}: result mismatch py={rep_py['result']} js={rep_js['result']}"
    f_py = rep_py["failures"][0]["code"] if rep_py.get("failures") else None
    f_js = rep_js["failures"][0]["code"] if rep_js.get("failures") else None
    assert f_py == f_js, f"{label}: failure code mismatch py={f_py} js={f_js}\npy={rep_py}\njs={rep_js}"
    return rep_py, rep_js


def read_stamped_tar(path: str) -> tuple[list[tuple[str, bytes]], dict[str, Any]]:
    entries: list[tuple[str, bytes]] = []
    with tarfile.open(path, "r:gz") as tf:
        for m in tf.getmembers():
            entries.append((m.name, tf.extractfile(m).read()))
    ts = json.loads(dict(entries)["timestamps.json"])
    return entries, ts


def write_tar_gz(path: str, entries: list[tuple[str, bytes]]) -> None:
    with tarfile.open(path, "w:gz") as tf:
        for name, data in entries:
            ti = tarfile.TarInfo(name)
            ti.size = len(data)
            tf.addfile(ti, io.BytesIO(data))


def mutate_first_token(entries: list[tuple[str, bytes]], fn) -> list[tuple[str, bytes]]:
    ts = json.loads(dict(entries)["timestamps.json"])
    raw_tok = b64u_dec(ts["heads"][0]["rfc3161"][0]["token"])
    ts["heads"][0]["rfc3161"][0]["token"] = b64u(fn(raw_tok))
    new_ts = jcs(ts)
    # Remove manifest.seal.json + update manifest.json hashes so manifest checks still pass, isolating RFC 3161 check.
    out = []
    mf = json.loads(dict(entries)["manifest.json"])
    mf["files"]["timestamps.json"] = {"bytes": len(new_ts), "sha256": hashlib.sha256(new_ts).hexdigest()}
    new_mf = jcs(mf)
    for name, data in entries:
        if name == "timestamps.json":
            out.append((name, new_ts))
        elif name == "manifest.json":
            out.append((name, new_mf))
        elif name == "manifest.seal.json":
            continue
        else:
            out.append((name, data))
    return out


def make_chain_from_head(head_obj: dict[str, Any]) -> tuple[bytes, bytes]:
    """Extracts deeds.jsonl + keys.json up to head.seq from testdata/timestamps/stamped.tar.gz matching openssl head.json (seq=3)."""
    entries, _ = read_stamped_tar(os.path.join(REPO, "testdata", "timestamps", "stamped.tar.gz"))
    m = dict(entries)
    lines = m["deeds.jsonl"].splitlines(keepends=True)
    # Update line for seq=head.seq? No: openssl/head.json has body_hash 0000... (synthetic test head), so test both mismatch & matching.
    return b"".join(lines), m["keys.json"]


def main() -> int:
    with tempfile.TemporaryDirectory() as tmp:
        stamped = os.path.join(REPO, "testdata", "timestamps", "stamped.tar.gz")
        cut = os.path.join(REPO, "testdata", "timestamps", "cut.tar.gz")
        ts_path = os.path.join(REPO, "testdata", "timestamps", "timestamps.json")
        tsa_roots = os.path.join(REPO, "testdata", "timestamps", "tsa-roots.pem")

        # 1. Valid stamped bundle without roots -> valid + tsa_not_pinned warning.
        rp, rj = run_both([stamped], "stamped unpinned")
        assert rp["result"] == "valid"
        assert any(w["code"] == "tsa_not_pinned" for w in rp["warnings"]), f"py missing tsa_not_pinned: {rp['warnings']}"
        assert any(w["code"] == "tsa_not_pinned" for w in rj["warnings"]), f"js missing tsa_not_pinned: {rj['warnings']}"

        # 2. Valid stamped bundle WITH --tsa-roots -> valid + pinned RFC 3161 (no tsa_not_pinned warning).
        rp, rj = run_both([stamped, "--tsa-roots", tsa_roots], "stamped pinned")
        assert rp["result"] == "valid"
        assert not any(w["code"] == "tsa_not_pinned" for w in rp["warnings"]), f"py unexpected tsa_not_pinned: {rp['warnings']}"
        assert not any(w["code"] == "tsa_not_pinned" for w in rj["warnings"]), f"js unexpected tsa_not_pinned: {rj['warnings']}"

        # 3. Cut bundle with --timestamps + --tsa-roots -> chain_tail_missing at seq 20.
        rp, rj = run_both([cut, "--timestamps", ts_path, "--tsa-roots", tsa_roots], "cut tail")
        assert rp["result"] == "invalid"
        assert rp["failures"][0]["code"] == "chain_tail_missing"
        assert rp["failures"][0]["seq"] == 20

        # 4. OpenSSL RSA and EC tokens verified against deeds.jsonl + keys.json via --timestamps + --tsa-roots:
        # Since openssl head has seq 3 and body_hash 000..., verifying the OpenSSL RSA/EC token
        # cryptographically must pass first, then catch timestamp_mismatch against real deed 3!
        deeds_bytes, keys_bytes = make_chain_from_head({})
        deeds_p = os.path.join(tmp, "deeds.jsonl")
        keys_p = os.path.join(tmp, "keys.json")
        with open(deeds_p, "wb") as fh:
            fh.write(deeds_bytes)
        with open(keys_p, "wb") as fh:
            fh.write(keys_bytes)
        for alg in ("rsa", "ec"):
            d = os.path.join(REPO, "internal", "deed", "stamp", "testdata", "openssl", alg)
            with open(os.path.join(d, "head.json"), "rb") as fh:
                head = json.load(fh)
            with open(os.path.join(d, "reply.tsr"), "rb") as fh:
                tok = extract_openssl_token(fh.read())
            ts_obj = {
                "object": "head_timestamps",
                "v": 1,
                "org": head["org"],
                "heads": [{"head": head, "rfc3161": [{"tsa": f"https://tsa.example/{alg}", "token": b64u(tok)}], "scitt": []}],
            }
            tsp = os.path.join(tmp, f"openssl-{alg}.json")
            with open(tsp, "wb") as fh:
                fh.write(jcs(ts_obj))
            # Verified against openssl/root.pem: signature+DER+imprint+ESS+EKU+chain ALL pass, leaving only timestamp_mismatch at seq 3!
            rp, _ = run_both([deeds_p, "--keys", keys_p, "--timestamps", tsp, "--tsa-roots", os.path.join(d, "root.pem")], f"openssl-{alg} trusted")
            assert rp["failures"][0]["code"] == "timestamp_mismatch", f"openssl-{alg} failed token verify instead of passing to compare: {rp['failures']}"
            # Untrusted root -> timestamp_invalid!
            rp_bad, _ = run_both([deeds_p, "--keys", keys_p, "--timestamps", tsp, "--tsa-roots", tsa_roots], f"openssl-{alg} wrong root")
            assert rp_bad["failures"][0]["code"] == "timestamp_invalid"

        # 5. Tampered RFC 3161 DER/CMS tokens inside timestamps.json -> timestamp_invalid in both Python & JS.
        entries, ts_orig = read_stamped_tar(stamped)
        raw_tok = b64u_dec(ts_orig["heads"][0]["rfc3161"][0]["token"])

        mutations: dict[str, Any] = {
            "sig-bitflip": lambda b: b[:-5] + bytes([b[-5] ^ 0x01]) + b[-4:],
            "trailing-byte": lambda b: b + b"\x00",
            "indefinite-length-ci": lambda b: b[:1] + b"\x80" + b[4:],
            "non-minimal-length": lambda b: b"\x30\x83\x00" + b[2:4] + b[4:],
            "truncated-token": lambda b: b[:-10],
            "imprint-mismatch": lambda b: b.replace(b"\x3f\x95\xb2", b"\x3f\x95\xb3") if b"\x3f\x95\xb2" in b else b[:-20] + bytes([b[-20] ^ 0x01]) + b[-19:],
        }
        # Also replace imprint SHA-256 bytes directly from computed imprint of stamped head[0] so imprint-mismatch always mutates imprint!
        imp = hashlib.sha256(jcs(ts_orig["heads"][0]["head"])).digest()
        assert imp in raw_tok, "expected SHA-256 imprint inside DER TSTInfo"
        mutations["imprint-mismatch"] = lambda b: b.replace(imp, bytes([imp[0] ^ 0xFF]) + imp[1:], 1)
        # Replace sha256 OID (2.16.840.1.101.3.4.2.1 = 60 86 48 01 65 03 04 02 01) with sha1 OID (2b 0e 03 02 1a + 4-byte padded invalid/sha1)
        sha256_tlv = bytes.fromhex("0609608648016503040201")
        sha1_oid = bytes.fromhex("06052b0e03021a")
        assert sha256_tlv in raw_tok
        # Mutate the TSA signer cert TimeStamping EKU OID (1.3.6.1.5.5.7.3.8 = 2b 06 01 05 05 07 03 08) -> codeSigning (..03 03)
        ts_eku = bytes.fromhex("2b06010505070308")
        assert ts_eku in raw_tok
        mutations["eku-not-timestamping"] = lambda b: b.replace(ts_eku, bytes.fromhex("2b06010505070303"), 1)
        # Mutate generalizedTime in TSTInfo -> out of cert validity (e.g. 20991020093000Z)
        gen_time = b"20261020093000Z"
        assert gen_time in raw_tok
        mutations["gentime-expired-cert"] = lambda b: b.replace(gen_time, b"20991020093000Z", 1)
        # Replace ESS signing-cert-v2 attribute OID (1.2.840.113549.1.9.16.2.47 = 2a 86 48 86 f7 0d 01 09 10 02 2f) -> unknown OID (..2e)
        ess_v2_oid = bytes.fromhex("2a864886f70d010910022f")
        assert ess_v2_oid in raw_tok
        mutations["missing-ess-signing-cert"] = lambda b: b.replace(ess_v2_oid, bytes.fromhex("2a864886f70d010910022e"), 1)

        # Also test non-canonical SHA-1 digest OID inside standalone timestamps.json using RSA token with flipped digest OID
        mutations["digest-sha1-in-signerinfo"] = lambda b: (
            b[: b.rfind(sha256_tlv)] + sha1_oid + b[b.rfind(sha256_tlv) + len(sha256_tlv) :]
        )

        for name, fn in mutations.items():
            p = os.path.join(tmp, f"bad-{name}.tar.gz")
            write_tar_gz(p, mutate_first_token(entries, fn))
            rp, _ = run_both([p], f"mutation {name}")
            assert rp["result"] == "invalid", f"{name}: unexpectedly passed"
            assert rp["failures"][0]["code"] == "timestamp_invalid", f"{name}: got {rp['failures']}"

        print(f"✓ all standalone RFC 3161 tests passed ({6 + len(mutations)} cases across Python & JS)")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
